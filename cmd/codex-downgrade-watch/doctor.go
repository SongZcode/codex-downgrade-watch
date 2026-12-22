package main

import (
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"codex-downgrade-watch/internal/observer"
)

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)

	home := *codexHome
	cfg := loadWatchConfig(home)
	issues := 0

	fmt.Printf("Codex 降智检测自检报告 (v%s)\n", appVersion)
	fmt.Printf("──────────────────────────────────────────────\n")

	// 1. Binary & PATH check
	dstBin := installedBinPath(home)
	if st, err := os.Stat(dstBin); err == nil && !st.IsDir() {
		fmt.Printf("[OK]   已安装程序: %s\n", dstBin)
	} else {
		fmt.Printf("[FAIL] 未找到已安装程序: %s\n", dstBin)
		fmt.Printf("       建议: 重新运行 `codex-downgrade-watch install --daemon`\n")
		issues++
	}
	if _, err := exec.LookPath("codex-downgrade-watch"); err == nil {
		fmt.Printf("[OK]   命令行 PATH: 已就绪（任意终端可直接敲 codex-downgrade-watch）\n")
	} else {
		fmt.Printf("[WARN] 命令行 PATH: 当前终端尚未识别 codex-downgrade-watch（重开终端或重新 install 即可）\n")
	}

	// 2. config.toml routing & plugin check
	cfgPath := filepath.Join(home, "config.toml")
	rawBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Printf("[FAIL] 读取 %s 失败: %v\n", cfgPath, err)
		issues++
	} else {
		rawToml := string(rawBytes)
		expectedLocal := localProxyURLForUpstream(cfg.ListenAddr, cfg.UpstreamURL)
		activeProvider := detectTopLevelString(rawToml, "model_provider")
		isCustom := activeProvider != "" && !strings.EqualFold(activeProvider, "openai")
		var actualURL string
		if isCustom {
			actualURL = detectProviderBaseURL(rawToml, activeProvider)
		} else {
			actualURL = detectTopLevelString(rawToml, "openai_base_url")
		}
		if strings.EqualFold(strings.TrimRight(actualURL, "/"), strings.TrimRight(expectedLocal, "/")) {
			fmt.Printf("[OK]   Codex 路由: %s -> %s\n", actualURL, cfg.UpstreamURL)
		} else if actualURL == "" {
			fmt.Printf("[FAIL] Codex 路由: config.toml 未指向本地监听代理（预期 %s）\n", expectedLocal)
			fmt.Printf("       建议: 运行 `codex-downgrade-watch install --daemon`\n")
			issues++
		} else {
			fmt.Printf("[WARN] Codex 路由: 当前 config.toml 指向 %s，与 config.json 记录的 %s 不一致\n", actualURL, expectedLocal)
			fmt.Printf("       建议: 如刚更换过中转站，请运行 `codex-downgrade-watch install --daemon` 重新接管\n")
			issues++
		}
		if strings.Contains(rawToml, `[plugins."`+pluginFullID+`"]`) {
			fmt.Printf("[OK]   原生插件:   已注册 (%s)\n", pluginFullID)
		} else {
			fmt.Printf("[WARN] 原生插件:   未在 config.toml 找到插件块，建议重新运行 install\n")
		}
	}

	// 3. Local proxy health & latency
	healthURL := "http://" + cfg.ListenAddr + observer.ControlPrefix + "health"
	t0 := time.Now()
	client := &http.Client{Timeout: 2 * time.Second}
	resp, hErr := client.Get(healthURL)
	if hErr != nil {
		fmt.Printf("[FAIL] 本地代理:   未运行或无法连接 (%s): %v\n", cfg.ListenAddr, hErr)
		fmt.Printf("       注意:       如果 config.toml 正指向本地代理且代理未启动，Codex 会无法联网！\n")
		fmt.Printf("       修复:       运行 `codex-downgrade-watch daemon start` 立即恢复，或 `codex-downgrade-watch uninstall` 还原直连\n")
		issues++
	} else {
		var h map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&h)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			runVer, _ := h["app_version"].(string)
			if runVer == "" {
				runVer = "旧版"
			}
			fmt.Printf("[OK]   本地代理:   运行正常 (%s, 耗时 %dms, 运行版本 %s)\n", cfg.ListenAddr, time.Since(t0).Milliseconds(), runVer)
			if runVer != appVersion {
				fmt.Printf("[WARN] 版本不一致: 后台正在跑 %s，已安装版本为 v%s；重启 Codex 或重启后台代理即可切换新版\n", runVer, appVersion)
			}
		} else {
			fmt.Printf("[FAIL] 本地代理:   返回异常 HTTP %d（可能端口 %s 被其它软件占用）\n", resp.StatusCode, cfg.ListenAddr)
			issues++
		}
	}

	// 4. Upstream TCP/TLS reachability check (zero tokens, respects proxy env/system proxy)
	if up, uErr := url.Parse(cfg.UpstreamURL); uErr == nil && up.Host != "" {
		hostPort := up.Host
		if _, _, splitErr := net.SplitHostPort(hostPort); splitErr != nil {
			if strings.EqualFold(up.Scheme, "http") {
				hostPort += ":80"
			} else {
				hostPort += ":443"
			}
		}
		probeClient := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				Proxy:               observer.ResolveProxyFunc(),
				TLSHandshakeTimeout: 4 * time.Second,
				TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			},
		}
		req, _ := http.NewRequest(http.MethodHead, up.Scheme+"://"+up.Host+"/", nil)
		tUp := time.Now()
		upResp, upErr := probeClient.Do(req)
		if upErr != nil {
			// Fallback note for Windows/macOS system proxy when env vars aren't set
			fmt.Printf("[WARN] 上游连通性: 直连/环境变量代理探测 %s 未通 (%dms): %v\n", hostPort, time.Since(tUp).Milliseconds(), upErr)
			fmt.Printf("       提示:       如果你使用系统代理/VPN，本地监听代理会自动读取系统代理，此项可忽略\n")
		} else {
			_ = upResp.Body.Close()
			fmt.Printf("[OK]   上游连通性: %s 可达 (HTTP %d, %dms)\n", up.Host, upResp.StatusCode, time.Since(tUp).Milliseconds())
		}
	}

	// 5. Observed state summary
	snap, sErr := observer.LoadSnapshot(cfg.StatePath)
	if sErr == nil && snap != nil {
		alertMode := "开启"
		if snap.InlineAlertsDisabled {
			alertMode = "已静音（仅后台检测）"
		}
		fmt.Printf("[INFO] 当前结论:   %s · 前沿检测 %d 轮 · 账号桶 %d 个 · 对话内提醒: %s\n",
			snap.OverallVerdict, snap.FrontierTurns, maxInt(snap.AccountCount, 1), alertMode)
		if len(snap.LearnedFrontierModels) > 0 {
			models := make([]string, 0, len(snap.LearnedFrontierModels))
			for m := range snap.LearnedFrontierModels {
				models = append(models, m)
			}
			fmt.Printf("[INFO] 已学习模型: %s\n", strings.Join(models, ", "))
		}
	}

	// 6. Tail recent daemon logs if present
	logPath := daemonLogPath(home)
	if logRaw, err := os.ReadFile(logPath); err == nil && len(strings.TrimSpace(string(logRaw))) > 0 {
		lines := strings.Split(strings.TrimSpace(string(logRaw)), "\n")
		start := 0
		if len(lines) > 6 {
			start = len(lines) - 6
		}
		fmt.Printf("\n最近日志 (%s):\n", logPath)
		for _, ln := range lines[start:] {
			fmt.Printf("  %s\n", strings.TrimRight(ln, "\r"))
		}
	}

	fmt.Printf("──────────────────────────────────────────────\n")
	if issues == 0 {
		fmt.Printf("✅ 自检全部通过，没有发现阻塞问题！\n")
	} else {
		fmt.Printf("⚠️ 发现 %d 项需要注意的问题，请按上方提示修复。\n", issues)
	}
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
