package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	if _, err := observer.ParseUpstream(cfg.UpstreamURL, cfg.ListenAddr); err != nil {
		return err
	}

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
		rawToml := normalizeConfigText(string(rawBytes))
		doc, decodeErr := parseUserConfig(rawToml)
		route := watchRoute{Provider: selectedProvider(doc)}
		active := route.current(rawToml)
		enabled, _ := table(table(doc, "plugins"), pluginFullID)["enabled"].(bool)
		switch {
		case decodeErr != nil:
			fmt.Println("[FAIL] 无法读取 Codex 配置。")
			issues++
		case !enabled:
			fmt.Println("[FAIL] 当前未启用检测插件。请在 Codex 中开启后重试。")
			issues++
		case cfg.RouteMode == manualRouteMode:
			fmt.Println("[INFO] 手动连接模式，未改动 Codex 的服务地址。")
		case cfg.ProviderName != "" && cfg.ProviderName != route.Provider:
			fmt.Println("[FAIL] 登录方式刚刚变更，正在等待重新接入。")
			issues++
		case active != cfg.localRoute():
			fmt.Println("[FAIL] 当前连接没有接入检测。请运行 codex-downgrade-watch install --daemon。")
			issues++
		default:
			fmt.Println("[OK]   当前连接已接入本机检测。")
		}
	}

	// Check the actual listener identity. A generic HTTP 200 from another
	// process does not mean Codex is routed through the observer. No upstream
	// connection is necessary for diagnosis.
	t0 := time.Now()
	h, alive := readProxyHealth(cfg.ListenAddr)
	switch {
	case !alive:
		fmt.Printf("[FAIL] 无法确认 %s 上的本地代理。请检查端口占用或运行 codex-downgrade-watch daemon start。\n", cfg.ListenAddr)
		issues++
	case !h.matches(cfg):
		fmt.Printf("[FAIL] 正在运行的代理版本或上游与配置不一致。当前代理版本为 %s，请退出 Codex 后重新安装。\n", h.Version)
		issues++
	default:
		fmt.Printf("[OK]   本地代理 v%s，响应耗时 %d ms。\n", h.Version, time.Since(t0).Milliseconds())
	}

	snap, online, err := loadLocalStatus(cfg)
	switch {
	case os.IsNotExist(err):
		fmt.Println("[INFO] 暂无记录。重启 Codex 后照常对话即可。")
	case err != nil:
		fmt.Println("[WARN] 本地历史记录无法读取，原文件已保留。")
		issues++
	default:
		if !online {
			fmt.Println("[INFO] 下方为本机历史记录。")
		}
		printPolicy(snap)
		if snap.StorageIssue != "" {
			fmt.Println("[WARN] " + snap.StorageIssue)
			issues++
		}
		if snap.EffortIssue != "" {
			fmt.Println("[WARN] " + snap.EffortIssue)
		}
		if issues == 0 && snap.OverallSummary != "" {
			fmt.Println("[INFO] " + snap.OverallSummary)
		}
	}
	if issues > 0 {
		return fmt.Errorf("本机自检发现 %d 项问题，请按上方提示处理", issues)
	}
	fmt.Println("本机自检通过。没有向上游发出请求。")
	return nil
}
