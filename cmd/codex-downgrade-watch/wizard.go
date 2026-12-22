package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// runInteractiveWizard provides a friendly double-click onboarding experience
// so non-CLI users (especially Windows users who double-click the downloaded
// .exe) never see a black console window flash and vanish.
func runInteractiveWizard() error {
	home := defaultCodexHome()
	cfgPath := filepath.Join(home, "config.toml")
	rawBytes, _ := os.ReadFile(cfgPath)
	rawToml := string(rawBytes)

	activeProvider := detectTopLevelString(rawToml, "model_provider")
	detectedUpstream := "官方 ChatGPT OAuth（chatgpt.com）"
	if activeProvider != "" && !strings.EqualFold(activeProvider, "openai") {
		if base := detectProviderBaseURL(rawToml, activeProvider); base != "" {
			detectedUpstream = fmt.Sprintf("自定义中转 [%s] (%s)", activeProvider, base)
		} else {
			detectedUpstream = fmt.Sprintf("自定义中转 [%s]", activeProvider)
		}
	} else if top := detectTopLevelString(rawToml, "openai_base_url"); top != "" && !isLocalhostURL(top) {
		detectedUpstream = top
	}

	if cfg := loadWatchConfig(home); cfg.ProviderName != "" {
		if cur := localProxyURLForUpstream(cfg.ListenAddr, cfg.UpstreamURL); detectProviderBaseURL(rawToml, activeProvider) == cur || detectTopLevelString(rawToml, "openai_base_url") == cur {
			detectedUpstream = cfg.UpstreamURL
		}
		fmt.Printf("检测到已有安装。请先退出 Codex，再选择安装以更新插件。\n")
	}
	fmt.Printf("==================================================\n")
	fmt.Printf("  Codex 降智检测 v%s — 一键安装向导\n", appVersion)
	fmt.Printf("==================================================\n\n")
	fmt.Printf("  纯代码本地旁路监听，0 额外 Token 开销，绝不触碰 auth.json。\n")
	fmt.Printf("  观察安全缓冲和模型名称变化，不凭缺少字段认定模型切换。\n\n")
	fmt.Printf("  检测到的 Codex 目录: %s\n", home)
	fmt.Printf("  检测到的当前上游:   %s\n\n", detectedUpstream)
	fmt.Printf("请选择安装或升级方式（直接按回车默认选 1）:\n")
	fmt.Printf("  [1] 一键安装并启动（推荐：随 Codex 插件运行，不写开机注册表）\n")
	fmt.Printf("  [2] 一键安装 + 注册开机后台静默自启（无黑框常驻）\n")
	fmt.Printf("  [3] 暂不安装，直接退出\n\n")
	fmt.Printf("请输入选项 [1/2/3]: ")

	reader := bufio.NewReader(os.Stdin)
	line, readErr := reader.ReadString('\n')
	if readErr != nil && line == "" {
		return fmt.Errorf("未收到安装选项")
	}
	choice := strings.TrimSpace(line)
	if choice == "" {
		choice = "1"
	}

	var installArgs []string
	switch choice {
	case "1":
		installArgs = []string{"--codex-home", home, "--daemon"}
	case "2":
		installArgs = []string{"--codex-home", home, "--daemon", "--autostart"}
	case "3", "q", "Q", "exit":
		fmt.Println("已取消安装。")
		return nil
	default:
		return fmt.Errorf("未知选项 %q，未安装", choice)
	}

	fmt.Println()
	if err := runInstall(installArgs); err != nil {
		fmt.Fprintf(os.Stderr, "\n安装失败: %v\n", err)
		pauseIfStandaloneConsole()
		return err
	}

	fmt.Println()
	fmt.Println("正在打开状态看板窗口...")
	_ = runUI([]string{"--codex-home", home})
	fmt.Println("\n✅ 全部就绪！重启 Codex 后可在看板查看新对话的信号。")
	pauseIfStandaloneConsole()
	return nil
}

func pauseIfStandaloneConsole() {
	if !isStandaloneConsole() {
		return
	}
	fmt.Print("\n按回车键关闭此窗口...")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
