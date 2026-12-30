package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codex-downgrade-watch/internal/observer"
)

func displayUpstream(raw string) string {
	if u, err := observer.ParseUpstream(raw, ""); err == nil {
		return u.Host
	}
	return "地址格式需要检查"
}

// runInteractiveWizard provides a friendly double-click onboarding experience
// so non-CLI users (especially Windows users who double-click the downloaded
// .exe) never see a black console window flash and vanish.
func runInteractiveWizard() error {
	home := defaultCodexHome()
	cfgPath := filepath.Join(home, "config.toml")
	rawBytes, _ := os.ReadFile(cfgPath)
	rawToml := string(rawBytes)

	activeProvider := detectTopLevelString(rawToml, "model_provider")
	detectedUpstream := "ChatGPT"
	if activeProvider != "" && !strings.EqualFold(activeProvider, "openai") {
		if base := detectProviderBaseURL(rawToml, activeProvider); base != "" {
			detectedUpstream = fmt.Sprintf("%s（%s）", activeProvider, displayUpstream(base))
		} else {
			detectedUpstream = activeProvider
		}
	} else if top := detectTopLevelString(rawToml, "openai_base_url"); top != "" && !isLocalhostURL(top) {
		detectedUpstream = displayUpstream(top)
	}

	if cfg := loadWatchConfig(home); cfg.ProviderName != "" {
		if cur := localProxyURLForUpstream(cfg.ListenAddr, cfg.UpstreamURL); detectProviderBaseURL(rawToml, activeProvider) == cur || detectTopLevelString(rawToml, "openai_base_url") == cur {
			detectedUpstream = displayUpstream(cfg.UpstreamURL)
		}
		fmt.Printf("已安装旧版。请先退出 Codex，再按回车升级。\n")
	}
	fmt.Printf("\n  Codex 降智检测 v%s\n\n", appVersion)
	fmt.Printf("  照常使用 Codex 即可，不会额外发送测试题。\n")
	fmt.Printf("  检测到异常时在回复末尾提醒一次，正常时不打扰。\n\n")
	fmt.Printf("  当前连接  %s\n\n", detectedUpstream)
	fmt.Printf("按回车安装或升级，或输入其他选项\n")
	fmt.Printf("  [1] 随 Codex 启动（推荐）\n")
	fmt.Printf("  [2] 开机时自动启动\n")
	fmt.Printf("  [3] 退出\n\n")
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
	fmt.Println("下次双击此程序即可查看检测结果。")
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
