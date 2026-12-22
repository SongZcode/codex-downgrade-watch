package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"codex-downgrade-watch/internal/mcp"
	"codex-downgrade-watch/internal/observer"
)

const (
	appVersion        = "1.4.1"
	defaultListenAddr = "127.0.0.1:18765"
	officialUpstream  = "https://chatgpt.com/backend-api/codex"
	openAIAPIUpstream = "https://api.openai.com/v1"
)

type watchConfig struct {
	ListenAddr            string `json:"listen_addr"`
	UpstreamURL           string `json:"upstream_url"`
	StatePath             string `json:"state_path"`
	ProviderName          string `json:"provider_name,omitempty"`
	OriginalBaseURL       string `json:"original_base_url,omitempty"`
	OriginalOpenAIBaseURL string `json:"original_openai_base_url,omitempty"`
	ModifiedOfficial      bool   `json:"modified_official,omitempty"`
	AllowRemote           bool   `json:"allow_remote,omitempty"`
	AutostartEnabled      bool   `json:"autostart_enabled,omitempty"`
}

func defaultCodexHome() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return v
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".codex"
	}
	return filepath.Join(h, ".codex")
}

func watchDir(codexHome string) string {
	return filepath.Join(codexHome, "downgrade-watch")
}

func installedBinPath(codexHome string) string {
	exeName := "codex-downgrade-watch"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	return filepath.Join(watchDir(codexHome), "bin", exeName)
}

func loadWatchConfig(codexHome string) watchConfig {
	dir := watchDir(codexHome)
	cfg := watchConfig{
		ListenAddr:  defaultListenAddr,
		UpstreamURL: officialUpstream,
		StatePath:   filepath.Join(dir, "state.json"),
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err == nil {
		var loaded watchConfig
		if json.Unmarshal(raw, &loaded) == nil {
			if loaded.ListenAddr != "" {
				cfg.ListenAddr = loaded.ListenAddr
			}
			if loaded.UpstreamURL != "" {
				cfg.UpstreamURL = loaded.UpstreamURL
			}
			if loaded.StatePath != "" {
				cfg.StatePath = loaded.StatePath
			}
			cfg.ProviderName = loaded.ProviderName
			cfg.OriginalBaseURL = loaded.OriginalBaseURL
			cfg.OriginalOpenAIBaseURL = loaded.OriginalOpenAIBaseURL
			cfg.ModifiedOfficial = loaded.ModifiedOfficial
			cfg.AllowRemote = loaded.AllowRemote
			cfg.AutostartEnabled = loaded.AutostartEnabled
		}
	}
	return cfg
}

func saveWatchConfig(codexHome string, cfg watchConfig) error {
	dir := watchDir(codexHome)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600)
}

func main() {
	if len(os.Args) < 2 {
		// Double-clicking the binary after install opens the standalone visual dashboard directly.
		home := defaultCodexHome()
		if _, err := os.Stat(filepath.Join(watchDir(home), "config.json")); err == nil {
			if uiErr := runUI(nil); uiErr == nil {
				return
			}
		}
		printUsage()
		os.Exit(1)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "ui", "open", "dashboard":
		err = runUI(args)
	case "proxy":
		err = runProxy(args)
	case "daemon":
		err = runDaemon(args)
	case "mcp":
		err = runMCP(args)
	case "status":
		err = runStatus(args)
	case "retest":
		err = runRetest(args)
	case "simulate":
		err = runSimulate(args)
	case "clear":
		err = runClear(args)
	case "install":
		err = runInstall(args)
	case "uninstall":
		err = runUninstall(args)
	case "version", "-v", "--version":
		fmt.Printf("codex-downgrade-watch v%s (%s/%s)\n", appVersion, runtime.GOOS, runtime.GOARCH)
		return
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", sub)
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `codex-downgrade-watch v%s — 零额外消耗 Codex 降智被动检测插件

用法:
  codex-downgrade-watch ui        [--codex-home ~/.codex]  # 打开独立可视化检测小窗
  codex-downgrade-watch proxy     [--codex-home ~/.codex] [--listen 127.0.0.1:18765] [--upstream official|https://...] [--state path] [--allow-remote]
  codex-downgrade-watch daemon    <start|stop|status> [--codex-home ~/.codex]
  codex-downgrade-watch mcp       [--codex-home ~/.codex] [--no-auto-proxy]
  codex-downgrade-watch status    [--codex-home ~/.codex] [--verbose] [--json] [--limit 10]
  codex-downgrade-watch retest    [--codex-home ~/.codex]
  codex-downgrade-watch simulate  <downgraded|still|recovered|off> [--codex-home ~/.codex]
  codex-downgrade-watch clear     [--codex-home ~/.codex]
  codex-downgrade-watch install   [--codex-home ~/.codex] [--upstream auto|official|openai-api|URL] [--listen 127.0.0.1:18765] [--no-route] [--daemon] [--autostart]
  codex-downgrade-watch uninstall [--codex-home ~/.codex]
  codex-downgrade-watch version
`, appVersion)
}

func resolveUpstreamPreset(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "official", "openai", "chatgpt":
		return officialUpstream
	case "openai-api", "api", "apikey":
		return openAIAPIUpstream
	default:
		return strings.TrimSpace(v)
	}
}

func isLocalhostURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "127.0.0.1" || h == "localhost" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func localProxyURLForUpstream(listenAddr, upstreamRaw string) string {
	u, err := url.Parse(strings.TrimSpace(upstreamRaw))
	if err != nil {
		return "http://" + listenAddr
	}
	p := strings.TrimRight(u.Path, "/")
	return "http://" + listenAddr + p
}

func validateListenAddr(listenAddr string, allowRemote bool) error {
	if !observer.IsLoopbackListenAddr(listenAddr) && !allowRemote {
		return fmt.Errorf("拒绝监听非回环地址 %q（避免暴露无鉴权代理）；如确需局域网监听请显式添加 --allow-remote", listenAddr)
	}
	return nil
}

func runProxy(args []string) error {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	listenFlag := fs.String("listen", "", "Local listen address")
	upstreamFlag := fs.String("upstream", "", "Upstream base URL (official|openai-api|https://...)")
	stateFlag := fs.String("state", "", "State JSON file path")
	allowRemoteFlag := fs.Bool("allow-remote", false, "Allow binding to non-loopback interface")
	_ = fs.Parse(args)

	// Load config AFTER fs.Parse so --codex-home actually takes effect!
	cfg := loadWatchConfig(*codexHome)
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	listenAddr := cfg.ListenAddr
	if explicit["listen"] {
		listenAddr = *listenFlag
	}
	upstreamRaw := cfg.UpstreamURL
	if explicit["upstream"] {
		upstreamRaw = *upstreamFlag
	}
	statePath := cfg.StatePath
	if explicit["state"] {
		statePath = *stateFlag
	}
	allowRemote := cfg.AllowRemote
	if explicit["allow-remote"] {
		allowRemote = *allowRemoteFlag
	}

	if err := validateListenAddr(listenAddr, allowRemote); err != nil {
		return err
	}
	if !observer.IsLoopbackListenAddr(listenAddr) {
		fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] WARNING: listening on non-loopback address %s\n", listenAddr)
	}

	upURL := resolveUpstreamPreset(upstreamRaw)
	store, err := observer.NewStateStore(statePath, listenAddr, upURL)
	if err != nil {
		return err
	}
	proxy, err := observer.NewProxy(upURL, store)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] v%s listening on http://%s -> %s (0 extra tokens)\n", appVersion, ln.Addr().String(), upURL)
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] status page: http://%s%sstatus\n", ln.Addr().String(), observer.ControlPrefix)
	srv := &http.Server{Handler: proxy}
	return srv.Serve(ln)
}

func proxyAlreadyAlive(listenAddr string) bool {
	if strings.TrimSpace(listenAddr) == "" {
		return false
	}
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get("http://" + listenAddr + observer.ControlPrefix + "health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func runMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	noAutoProxy := fs.Bool("no-auto-proxy", false, "Do not start embedded local observer proxy")
	_ = fs.Parse(args)

	cfg := loadWatchConfig(*codexHome)
	statusURL := "http://" + cfg.ListenAddr + strings.TrimRight(observer.ControlPrefix, "/")

	mcpSrv := mcp.NewServer(cfg.StatePath, statusURL, nil, os.Stdin, os.Stdout)

	var srvMu sync.Mutex
	var ownedSrv *http.Server

	tryStartEmbedded := func(logNonBusy bool) bool {
		if *noAutoProxy || cfg.ListenAddr == "" || cfg.UpstreamURL == "" {
			return false
		}
		if err := validateListenAddr(cfg.ListenAddr, cfg.AllowRemote); err != nil {
			if logNonBusy {
				fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] embedded proxy skipped: %v\n", err)
			}
			return false
		}
		if proxyAlreadyAlive(cfg.ListenAddr) {
			return false
		}
		ln, lErr := net.Listen("tcp", cfg.ListenAddr)
		if lErr != nil {
			if logNonBusy && !isAddrInUseErr(lErr) {
				fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] embedded proxy listen %s failed: %v\n", cfg.ListenAddr, lErr)
			}
			return false
		}
		st, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL)
		if err != nil {
			_ = ln.Close()
			fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] state store init failed: %v\n", err)
			return false
		}
		px, pErr := observer.NewProxy(cfg.UpstreamURL, st)
		if pErr != nil {
			_ = ln.Close()
			fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] proxy init failed: %v\n", pErr)
			return false
		}
		srv := &http.Server{Handler: px}
		srvMu.Lock()
		ownedSrv = srv
		srvMu.Unlock()
		mcpSrv.SetStore(st)

		go func() {
			if sErr := srv.Serve(ln); sErr != nil && sErr != http.ErrServerClosed {
				fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] embedded proxy exited: %v\n", sErr)
			}
			srvMu.Lock()
			if ownedSrv == srv {
				ownedSrv = nil
			}
			srvMu.Unlock()
			mcpSrv.SetStore(nil)
		}()
		return true
	}

	_ = tryStartEmbedded(true)

	// Automatic multi-window failover watchdog: if another Codex window owned
	// the local listener and closes, this MCP instance takes over within ~2s.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !*noAutoProxy && cfg.ListenAddr != "" && cfg.UpstreamURL != "" {
		go func() {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					srvMu.Lock()
					hasOwned := ownedSrv != nil
					srvMu.Unlock()
					if !hasOwned {
						_ = tryStartEmbedded(false)
					}
				}
			}
		}()
	}

	err := mcpSrv.Serve()
	cancel()
	srvMu.Lock()
	srv := ownedSrv
	srvMu.Unlock()
	if srv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		shutCancel()
	}
	return err
}

func isAddrInUseErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address")
}

func formatLocalTime(iso string) string {
	if iso == "" {
		return "-"
	}
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	lt := t.In(time.Local)
	now := time.Now().In(time.Local)
	if lt.Year() == now.Year() && lt.YearDay() == now.YearDay() {
		return "今天 " + lt.Format("15:04")
	}
	return lt.Format("01-02 15:04")
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	asJSON := fs.Bool("json", false, "Output raw JSON")
	verbose := fs.Bool("verbose", false, "Show technical headers, protocol, tokens, and skipped turns")
	limit := fs.Int("limit", 10, "Recent turns to display")
	_ = fs.Parse(args)

	cfg := loadWatchConfig(*codexHome)
	var snap *observer.StateSnapshot
	proxyAlive := false
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Get("http://" + cfg.ListenAddr + observer.ControlPrefix + "status?format=json"); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var s observer.StateSnapshot
			if json.NewDecoder(resp.Body).Decode(&s) == nil {
				snap = &s
				proxyAlive = true
			}
		}
	}
	if snap == nil {
		s, err := observer.LoadSnapshot(cfg.StatePath)
		if err != nil {
			s = &observer.StateSnapshot{
				ListenAddr:     cfg.ListenAddr,
				UpstreamURL:    cfg.UpstreamURL,
				OverallVerdict: observer.VerdictNoData,
				OverallSummary: "还没有检测记录。正常跟 Codex 聊一句话，这里就会自动告诉你有没有降智。",
				RecentTurns:    []observer.TurnRecord{},
			}
		}
		snap = s
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}

	headline := "还没有检测记录"
	switch snap.OverallVerdict {
	case observer.VerdictNormal:
		if snap.RecoveredAt != "" {
			headline = "🎉 已恢复正常！"
		} else {
			headline = "✅ 没有降智，正常使用中"
		}
	case observer.VerdictSuspect:
		headline = "⚠️ 疑似降智，请再聊 1 句确认"
	case observer.VerdictDowngraded:
		headline = "🚨 已被降智（偷偷切到小模型了）"
	case observer.VerdictUnverifiedRelay:
		headline = "❓ 当前中转站不支持检测"
	case observer.VerdictUnsupportedEndpoint:
		headline = "ℹ️ API Key 模式无需检测"
	default:
		if snap.Retesting {
			headline = "🔍 等待复测中…"
		}
	}

	fmt.Printf("%s\n", headline)
	fmt.Printf("  %s\n", snap.OverallSummary)
	if snap.LastCheckedAt != "" {
		fmt.Printf("  最近检测: %s", formatLocalTime(snap.LastCheckedAt))
		if snap.LastModel != "" {
			fmt.Printf("（%s）", snap.LastModel)
		}
		fmt.Println()
	}
	if snap.DowngradeSince != "" && snap.OverallVerdict != observer.VerdictNormal {
		if ts, err := time.Parse(time.RFC3339, snap.DowngradeSince); err == nil {
			fmt.Printf("  已降智:   %s（自 %s 起）\n", observer.FormatHumanDuration(time.Since(ts)), formatLocalTime(snap.DowngradeSince))
		}
	}
	if snap.RecoveredAt != "" && snap.OverallVerdict == observer.VerdictNormal {
		fmt.Printf("  恢复时间: %s\n", formatLocalTime(snap.RecoveredAt))
	}
	if snap.MixedPoolWarning != "" {
		fmt.Printf("  提示:     %s\n", snap.MixedPoolWarning)
	}
	if snap.Stale && snap.OverallVerdict != observer.VerdictNoData {
		fmt.Printf("  提示:     上次检测已是 24 小时前，发一句对话即可看今天是否恢复。\n")
	}
	if !proxyAlive {
		fmt.Printf("  注意:     本地监听代理当前未运行（可运行 `codex-downgrade-watch daemon start`）。\n")
	}
	fmt.Printf("  网页看板: http://%s%sstatus\n", snap.ListenAddr, observer.ControlPrefix)

	if *verbose {
		fmt.Printf("\n[技术详情] 上游: %s · 前沿回合 %d（正常 %d / 缺失 %d / 连续缺失 %d / 未透传 %d）\n",
			snap.UpstreamURL, snap.FrontierTurns, snap.FrontierNormalTurns, snap.FrontierMissingTurns, snap.ConsecutiveMisses, snap.FrontierUnverifiedTurns)
		start := 0
		if *limit > 0 && len(snap.RecentTurns) > *limit {
			start = len(snap.RecentTurns) - *limit
		}
		for i := len(snap.RecentTurns) - 1; i >= start; i-- {
			t := snap.RecentTurns[i]
			sb := "缺失"
			if !t.MetadataObserved {
				sb = "无元数据"
			} else if t.SafetyBufferingEnabled {
				sb = "true"
			} else if t.Verdict == observer.VerdictUnverifiedRelay {
				sb = "未透传"
			}
			m := t.RequestedModel
			if m == "" {
				m = t.ResponseModel
			}
			fmt.Printf("  [%s] %-9s %-18s safety_buf=%-4s faster=%-10s out=%-4d rsn=%-4d -> %s\n",
				formatLocalTime(t.Timestamp), t.Transport, m, sb, t.FasterModel, t.OutputTokens, t.ReasoningTokens, t.Verdict)
		}
		return nil
	}

	// Default clean human list: filter out skipped system/small-model turns.
	var shown []observer.TurnRecord
	for _, t := range snap.RecentTurns {
		if t.Verdict != observer.VerdictSkipped {
			shown = append(shown, t)
		}
	}
	if len(shown) == 0 {
		return nil
	}
	start := 0
	if *limit > 0 && len(shown) > *limit {
		start = len(shown) - *limit
	}
	fmt.Printf("\n最近检测记录:\n")
	for i := len(shown) - 1; i >= start; i-- {
		t := shown[i]
		m := t.RequestedModel
		if m == "" {
			m = t.ResponseModel
		}
		badge := "未知"
		switch t.Verdict {
		case observer.VerdictNormal:
			badge = "✅ 正常"
		case observer.VerdictDowngraded:
			badge = "❌ 降智"
		case observer.VerdictUnverifiedRelay:
			badge = "❓ 中转不支持"
		case observer.VerdictUnsupportedEndpoint:
			badge = "ℹ️ API Key 不适用"
		}
		fmt.Printf("  %-12s  %-16s  %s\n", formatLocalTime(t.Timestamp), m, badge)
	}
	return nil
}

func runUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)

	cfg := loadWatchConfig(*codexHome)
	if !proxyAlreadyAlive(cfg.ListenAddr) {
		if err := startDaemon(*codexHome); err != nil {
			return fmt.Errorf("本地监听代理未启动且自动拉起失败: %w", err)
		}
	}
	dashURL := "http://" + cfg.ListenAddr + observer.ControlPrefix + "status"
	if err := mcp.OpenDashboardWindow(dashURL); err != nil {
		return fmt.Errorf("打开可视化窗口失败（可手动访问 %s）: %w", dashURL, err)
	}
	fmt.Printf("已打开可视化检测窗口: %s\n", dashURL)
	return nil
}

func runRetest(args []string) error {
	fs := flag.NewFlagSet("retest", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	cfg := loadWatchConfig(*codexHome)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Post("http://"+cfg.ListenAddr+observer.ControlPrefix+"retest", "application/json", nil); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			fmt.Println("已进入复测模式：现在去 Codex 正常发一句话，就会自动告诉你有没有恢复。")
			return nil
		}
	}
	st, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL)
	if err != nil {
		return err
	}
	st.StartRetest()
	fmt.Println("已进入复测模式：现在去 Codex 正常发一句话，就会自动告诉你有没有恢复。")
	return nil
}

func runSimulate(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: codex-downgrade-watch simulate <downgraded|still|recovered|off> [--codex-home ~/.codex]")
	}
	mode := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("simulate", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args[1:])

	cfg := loadWatchConfig(*codexHome)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Post("http://"+cfg.ListenAddr+observer.ControlPrefix+"simulate?mode="+url.QueryEscape(mode), "application/json", nil); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			printSimulateMsg(mode)
			return nil
		}
	}
	st, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL)
	if err != nil {
		return err
	}
	st.SetSimulation(mode)
	printSimulateMsg(mode)
	return nil
}

func printSimulateMsg(mode string) {
	switch mode {
	case "downgrade", "downgraded":
		fmt.Println("已武装一次【降智警报演练】：现在在 Codex 里发任意一句对话，回复末尾就会自动亮起降智警报（触发一次后自动解除，不污染真实记录）。")
	case "still", "still_downgraded":
		fmt.Println("已武装一次【3天未恢复演练】：现在在 Codex 里发任意一句对话，回复末尾就会自动显示仍未恢复提醒。")
	case "recover", "recovered":
		fmt.Println("已武装一次【恢复喜报演练】：现在在 Codex 里发任意一句对话，回复末尾就会自动显示恢复正常喜报。")
	default:
		fmt.Println("已关闭演练模式。")
	}
}

func runClear(args []string) error {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	cfg := loadWatchConfig(*codexHome)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Post("http://"+cfg.ListenAddr+observer.ControlPrefix+"clear", "application/json", nil); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			fmt.Println("已清空本地观测记录。")
			return nil
		}
	}
	st, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL)
	if err != nil {
		return err
	}
	st.Clear()
	fmt.Println("已清空本地观测记录。")
	return nil
}

func runInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	listen := fs.String("listen", defaultListenAddr, "Local observer proxy listen address")
	upstream := fs.String("upstream", "auto", "Upstream URL: auto|official|openai-api|https://...")
	noRoute := fs.Bool("no-route", false, "Only install MCP + skill without rewriting Codex base_url")
	allowRemote := fs.Bool("allow-remote", false, "Allow binding to non-loopback address")
	startBg := fs.Bool("daemon", false, "Immediately start detached background proxy daemon")
	autostart := fs.Bool("autostart", false, "Register user-level OS login autostart for background proxy")
	_ = fs.Parse(args)

	if err := validateListenAddr(*listen, *allowRemote); err != nil {
		return err
	}

	home := *codexHome
	wDir := watchDir(home)
	dstBin := installedBinPath(home)
	if err := os.MkdirAll(filepath.Dir(dstBin), 0o700); err != nil {
		return err
	}

	selfBin, err := os.Executable()
	if err != nil {
		return err
	}
	if !samePath(selfBin, dstBin) {
		if err := copyFile(selfBin, dstBin); err != nil {
			return fmt.Errorf("install binary: %w", err)
		}
		if runtime.GOOS != "windows" {
			_ = os.Chmod(dstBin, 0o755)
		}
	}

	// Clean up legacy standalone skill dirs so the native plugin skill isn't duplicated.
	_ = os.RemoveAll(filepath.Join(home, "skills", "codex-downgrade-watch"))
	_ = os.RemoveAll(filepath.Join(home, "skills", "check-downgrade"))

	// Register native Codex Desktop/CLI plugin (local marketplace + plugin cache + icon + skill + .mcp.json).
	marketplaceDir, err := installNativeCodexPlugin(home, dstBin)
	if err != nil {
		return fmt.Errorf("install native codex plugin: %w", err)
	}

	// Read existing config.toml cleanly without ever touching auth.json.
	cfgPath := filepath.Join(home, "config.toml")
	existingCfg := loadWatchConfig(home)
	rawTomlBytes, _ := os.ReadFile(cfgPath)
	rawToml := string(rawTomlBytes)
	if len(rawTomlBytes) > 0 {
		bakPath := cfgPath + ".bak-downgrade-watch-" + time.Now().Format("20060102-150405")
		_ = os.WriteFile(bakPath, rawTomlBytes, 0o600)
	}

	activeProvider := detectTopLevelString(rawToml, "model_provider")
	curTopOpenAIBase := detectTopLevelString(rawToml, "openai_base_url")
	targetUpstream := resolveUpstreamPreset(*upstream)
	origBaseURL := existingCfg.OriginalBaseURL
	origOpenAIBaseURL := existingCfg.OriginalOpenAIBaseURL
	providerName := existingCfg.ProviderName
	modifiedOfficial := existingCfg.ModifiedOfficial

	isCustomProvider := activeProvider != "" && !strings.EqualFold(activeProvider, "openai")

	if strings.EqualFold(*upstream, "auto") {
		if isCustomProvider {
			curBase := detectProviderBaseURL(rawToml, activeProvider)
			if curBase != "" && !isLocalhostURL(curBase) {
				targetUpstream = curBase
				origBaseURL = curBase
				providerName = activeProvider
			} else if existingCfg.OriginalBaseURL != "" && !isLocalhostURL(existingCfg.OriginalBaseURL) {
				targetUpstream = existingCfg.OriginalBaseURL
				providerName = activeProvider
			} else {
				return fmt.Errorf("provider %q has no non-local upstream base_url in config.toml; pass --upstream https://...", activeProvider)
			}
		} else {
			providerName = "openai"
			if curTopOpenAIBase != "" && !isLocalhostURL(curTopOpenAIBase) {
				targetUpstream = curTopOpenAIBase
				origOpenAIBaseURL = curTopOpenAIBase
			} else if existingCfg.OriginalOpenAIBaseURL != "" && !isLocalhostURL(existingCfg.OriginalOpenAIBaseURL) {
				targetUpstream = existingCfg.OriginalOpenAIBaseURL
			} else {
				targetUpstream = officialUpstream
			}
		}
	} else {
		if isCustomProvider {
			providerName = activeProvider
			if curBase := detectProviderBaseURL(rawToml, activeProvider); curBase != "" && !isLocalhostURL(curBase) {
				origBaseURL = curBase
			}
		} else {
			providerName = "openai"
			if curTopOpenAIBase != "" && !isLocalhostURL(curTopOpenAIBase) {
				origOpenAIBaseURL = curTopOpenAIBase
			}
		}
	}

	if isLocalhostURL(targetUpstream) {
		return fmt.Errorf("拒绝将上游设为本地回环地址 %q（避免代理自循环），请显式传 --upstream official 或真实上游 URL", targetUpstream)
	}

	newToml := rawToml
	if !*noRoute {
		localURL := localProxyURLForUpstream(*listen, targetUpstream)
		if isCustomProvider {
			newToml = rewriteProviderBaseURL(newToml, providerName, localURL)
			modifiedOfficial = false
		} else {
			newToml = setTopLevelString(newToml, "openai_base_url", localURL)
			modifiedOfficial = true
		}
	}
	newToml = upsertMCPBlock(newToml, dstBin, home)
	newToml = upsertPluginBlocks(newToml, marketplaceDir)

	if err := os.WriteFile(cfgPath, []byte(newToml), 0o600); err != nil {
		return fmt.Errorf("write config.toml: %w", err)
	}

	newWatchCfg := watchConfig{
		ListenAddr:            *listen,
		UpstreamURL:           targetUpstream,
		StatePath:             filepath.Join(wDir, "state.json"),
		ProviderName:          providerName,
		OriginalBaseURL:       origBaseURL,
		OriginalOpenAIBaseURL: origOpenAIBaseURL,
		ModifiedOfficial:      modifiedOfficial,
		AllowRemote:           *allowRemote,
		AutostartEnabled:      existingCfg.AutostartEnabled || *autostart,
	}
	if err := saveWatchConfig(home, newWatchCfg); err != nil {
		return err
	}

	if *autostart {
		if err := installAutostart(home, dstBin); err != nil {
			fmt.Fprintf(os.Stderr, "[警告] 注册开机自启失败: %v\n", err)
		} else {
			fmt.Printf("  开机自启: 已注册（用户级后台常驻）\n")
		}
	}
	if *startBg {
		if err := startDaemon(home); err != nil {
			fmt.Fprintf(os.Stderr, "[警告] 启动后台代理失败: %v\n", err)
		}
	}

	fmt.Printf("安装完成（codex-downgrade-watch v%s，零额外探测消耗）:\n", appVersion)
	fmt.Printf("  程序:     %s\n", dstBin)
	fmt.Printf("  原生插件: %s（已在 Codex「插件」页注册并启用）\n", pluginFullID)
	fmt.Printf("  上游转发: %s -> %s\n", localProxyURLForUpstream(*listen, targetUpstream), targetUpstream)
	fmt.Printf("  状态面板: http://%s%sstatus\n", *listen, observer.ControlPrefix)
	if !*startBg && !*autostart {
		fmt.Printf("  提示:     多窗口关闭时 MCP 会自动接管端口；若希望彻底脱离窗口生命周期，推荐运行 `codex-downgrade-watch daemon start` 或重装时加 `--autostart`。\n")
	}

	if !isCustomProvider && strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" && strings.EqualFold(*upstream, "auto") && origOpenAIBaseURL == "" {
		fmt.Printf("  [注意]    检测到环境变量 OPENAI_API_KEY：当前默认路由指向 ChatGPT OAuth (%s)。如果你使用官方 API Key 按量接口，请运行 `codex-downgrade-watch uninstall`（API Key 接口不走 ChatGPT 安全缓冲，不适用该检测）。\n", officialUpstream)
	}
	if profs := detectProfileProviders(rawToml); len(profs) > 0 {
		fmt.Printf("  [注意]    检测到 config.toml 的 [profiles.*] 覆盖了 model_provider（%s），当前仅自动接入默认激活 provider。\n", strings.Join(profs, ", "))
	}
	return nil
}

func runUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)

	home := *codexHome
	cfg := loadWatchConfig(home)

	_ = stopDaemon(home)
	if cfg.AutostartEnabled {
		_ = removeAutostart(home)
	}

	cfgPath := filepath.Join(home, "config.toml")
	rawBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	txt := string(rawBytes)
	if cfg.ProviderName != "" && !strings.EqualFold(cfg.ProviderName, "openai") && cfg.OriginalBaseURL != "" {
		txt = rewriteProviderBaseURL(txt, cfg.ProviderName, cfg.OriginalBaseURL)
	}
	if cfg.ModifiedOfficial {
		if cfg.OriginalOpenAIBaseURL != "" {
			txt = setTopLevelString(txt, "openai_base_url", cfg.OriginalOpenAIBaseURL)
		} else {
			txt = removeTopLevelKey(txt, "openai_base_url")
		}
	}
	txt = removeMCPBlock(txt)
	txt = removePluginBlocks(txt)
	if err := os.WriteFile(cfgPath, []byte(txt), 0o600); err != nil {
		return err
	}

	// Clean up native plugin cache/marketplace and legacy skills cleanly.
	removeNativeCodexPlugin(home)
	_ = os.RemoveAll(filepath.Join(home, "skills", "check-downgrade"))
	_ = os.RemoveAll(filepath.Join(home, "skills", "codex-downgrade-watch"))

	fmt.Printf("已还原 %s、移除 codex_downgrade_watch 插件与 MCP 配置。\n", cfgPath)
	return nil
}

func samePath(a, b string) bool {
	pa, err1 := filepath.Abs(a)
	pb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(pa, pb)
	}
	return pa == pb
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := fmt.Sprintf("%s.%d.tmp", dst, time.Now().UnixNano())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err == nil {
		return nil
	} else if runtime.GOOS == "windows" {
		// Windows allows renaming a running .exe even when direct overwrite fails.
		oldPath := dst + ".old"
		_ = os.Remove(oldPath)
		if rErr := os.Rename(dst, oldPath); rErr == nil {
			if err2 := os.Rename(tmp, dst); err2 == nil {
				return nil
			} else {
				_ = os.Rename(oldPath, dst)
				_ = os.Remove(tmp)
				return err2
			}
		}
		_ = os.Remove(tmp)
		return err
	} else {
		_ = os.Remove(tmp)
		return err
	}
}
