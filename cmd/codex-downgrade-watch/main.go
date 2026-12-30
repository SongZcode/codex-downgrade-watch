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
	"sort"
	"strings"
	"sync"
	"time"

	"codex-downgrade-watch/internal/mcp"
	"codex-downgrade-watch/internal/observer"
)

const (
	appVersion        = mcp.ServerVersion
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
		home := defaultCodexHome()
		if _, err := os.Stat(filepath.Join(watchDir(home), "config.json")); err == nil && !needsUpgrade(home) {
			if uiErr := runUI(nil); uiErr != nil {
				fmt.Fprintf(os.Stderr, "无法打开检测结果: %v\n", uiErr)
				pauseIfStandaloneConsole()
				os.Exit(1)
			}
			return
		}
		if err := runInteractiveWizard(); err != nil {
			os.Exit(1)
		}
		return
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "wizard":
		err = runInteractiveWizard()
	case "autostart-launch":
		hideOwnConsoleIfStandalone()
		err = runAutostartLaunch(args)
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
	case "alerts":
		err = runAlerts(args)
	case "doctor":
		err = runDoctor(args)
	case "update":
		err = runUpdate(args)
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
	fmt.Fprintf(os.Stderr, `codex-downgrade-watch v%s — Codex 降智检测 · 异常时在对话中提醒

用法:
  codex-downgrade-watch wizard    # 交互式一键安装向导（双击 exe 自动进入）
  codex-downgrade-watch ui        [--codex-home ~/.codex]  # 查看检测结果
  codex-downgrade-watch status    [--codex-home ~/.codex] [--verbose] [--json] [--limit 10]
  codex-downgrade-watch alerts    <on|all|changes|off|status> [--codex-home ~/.codex]  # 开关对话内自动提醒
  codex-downgrade-watch doctor    [--codex-home ~/.codex]  # 一键自检与排障
  codex-downgrade-watch update    [--check] [--force]      # 一键校验并升级到最新版
  codex-downgrade-watch retest    [--codex-home ~/.codex]
  codex-downgrade-watch simulate  <downgraded|still|recovered|off> [--codex-home ~/.codex]
  codex-downgrade-watch clear     [--codex-home ~/.codex]
  codex-downgrade-watch daemon    <start|stop|status> [--codex-home ~/.codex]
  codex-downgrade-watch proxy     [--codex-home ~/.codex] [--listen 127.0.0.1:18765] [--upstream official|https://...] [--state path] [--allow-remote]
  codex-downgrade-watch mcp       [--codex-home ~/.codex] [--no-auto-proxy]
  codex-downgrade-watch install   [--codex-home ~/.codex] [--upstream auto|official|openai-api|URL] [--listen 127.0.0.1:18765] [--no-route] [--daemon] [--autostart]
  codex-downgrade-watch uninstall [--codex-home ~/.codex] [--purge]
  codex-downgrade-watch version
`, appVersion)
}

func runAutostartLaunch(args []string) error {
	fs := flag.NewFlagSet("autostart-launch", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	return startDaemon(*codexHome)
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

func localServer(handler http.Handler) *http.Server {
	// Bound slow headers and unused keep-alives, never the duration of a turn.
	return &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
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
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	defer ln.Close()
	store, err := observer.NewStateStore(statePath, listenAddr, upURL)
	if err != nil {
		return err
	}
	defer store.Close()
	store.SetAppVersion(appVersion)
	proxy, err := observer.NewProxy(upURL, store)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] v%s listening on http://%s -> %s (0 extra tokens)\n", appVersion, ln.Addr().String(), upURL)
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] status page: http://%s%sstatus\n", ln.Addr().String(), observer.ControlPrefix)
	srv := localServer(proxy)
	return srv.Serve(ln)
}

type proxyHealth struct {
	OK       bool   `json:"ok"`
	Version  string `json:"app_version"`
	PID      int    `json:"pid"`
	Upstream string `json:"upstream"`
	Verdict  string `json:"overall_verdict"`
}

func (h proxyHealth) matches(cfg watchConfig) bool {
	return h.Version == appVersion && strings.TrimRight(h.Upstream, "/") == strings.TrimRight(cfg.UpstreamURL, "/")
}

func readProxyHealth(listenAddr string) (proxyHealth, bool) {
	var h proxyHealth
	if !observer.IsLoopbackListenAddr(listenAddr) {
		return h, false
	}
	client := localClient(800 * time.Millisecond)
	resp, err := client.Get("http://" + listenAddr + observer.ControlPrefix + "health")
	if err != nil {
		return h, false
	}
	defer resp.Body.Close()
	ok := resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&h) == nil &&
		h.OK && h.Version != "" && h.Upstream != "" && h.Verdict != ""
	return h, ok
}

func proxyAlreadyAlive(listenAddr string) bool {
	_, ok := readProxyHealth(listenAddr)
	return ok
}

func needsUpgrade(home string) bool {
	file := filepath.Join(watchDir(home), "marketplace", "plugins", pluginName, ".codex-plugin", "plugin.json")
	b, err := os.ReadFile(file)
	var manifest struct {
		Version string `json:"version"`
	}
	return err != nil || json.Unmarshal(b, &manifest) != nil || compareSemver(manifest.Version, appVersion) < 0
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
		st.SetAppVersion(appVersion)
		px, pErr := observer.NewProxy(cfg.UpstreamURL, st)
		if pErr != nil {
			_ = ln.Close()
			fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] proxy init failed: %v\n", pErr)
			return false
		}
		srv := localServer(px)
		srvMu.Lock()
		ownedSrv = srv
		srvMu.Unlock()
		mcpSrv.SetStore(st)

		go func() {
			defer st.Close()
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

func verdictLabel(v observer.Verdict) string {
	switch v {
	case observer.VerdictNormal:
		return "已观察到安全缓冲开启"
	case observer.VerdictSuspect:
		return "单轮缺失，待观察"
	case observer.VerdictSignalMissing:
		return "连续缺少安全缓冲字段"
	case observer.VerdictDisabled:
		return "安全缓冲关闭（false）"
	case observer.VerdictModelMismatch:
		return "模型名称不一致"
	case observer.VerdictUnverifiedRelay:
		return "检测信息不足"
	case observer.VerdictUnsupportedEndpoint:
		return "官方 API 不适用"
	default:
		return "还没有检测记录"
	}
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	asJSON := fs.Bool("json", false, "Output raw JSON")
	verbose := fs.Bool("verbose", false, "Show technical headers, protocol, tokens, and skipped turns")
	limit := fs.Int("limit", 10, "Recent turns to display")
	_ = fs.Parse(args)

	cfg := loadWatchConfig(*codexHome)
	snap, proxyAlive, err := loadLocalStatus(cfg)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("读取历史记录失败，原文件未改动: %w", err)
		}
		snap = &observer.StateSnapshot{ListenAddr: cfg.ListenAddr, UpstreamURL: cfg.UpstreamURL,
			ChangesOnly: true, OverallVerdict: observer.VerdictNoData, OverallSummary: "等待下一次正常对话。", RecentTurns: []observer.TurnRecord{}}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}

	if !*verbose {
		if !proxyAlive {
			fmt.Println("检测已暂停。运行 codex-downgrade-watch daemon start 即可恢复。")
			return nil
		}
		outcome := snap.Accounts[snap.ActiveAccountKey].Outcome()
		fmt.Println(outcome.Title)
		if outcome.CheckedAt != "" {
			fmt.Println("上次检测 " + formatLocalTime(outcome.CheckedAt))
		}
		if snap.InlineAlertsDisabled {
			fmt.Println("对话提醒已关闭。")
		}
		return nil
	}

	headline := verdictLabel(snap.OverallVerdict)
	switch {
	case snap.Version > 0 && snap.Version < 6:
		headline = "旧版记录不参与新版判断，请更新并重启代理"
		snap.OverallSummary = ""
		snap.RecentTurns = nil
	case snap.EffortIssue != "":
		headline = "推理参数不兼容"
		snap.OverallSummary = snap.EffortIssue
	case snap.Retesting:
		headline = "等待复测"
	case snap.Stale || !proxyAlive:
		headline = "历史记录 · " + headline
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
	if snap.AccountCount > 1 && snap.ActiveAccountLabel != "" {
		fmt.Printf("  当前账号: %s（已自动隔离 %d 个账号）\n", snap.ActiveAccountLabel, snap.AccountCount)
	}
	if snap.PlanType != "" || snap.Quota5hPercent != "" || snap.Quota7dPercent != "" {
		var parts []string
		if snap.PlanType != "" {
			parts = append(parts, "套餐 "+snap.PlanType)
		}
		if snap.Quota5hPercent != "" {
			parts = append(parts, "5h "+snap.Quota5hPercent+"%")
		}
		if snap.Quota7dPercent != "" {
			parts = append(parts, "7d "+snap.Quota7dPercent+"%")
		}
		fmt.Printf("  配额参考: %s\n", strings.Join(parts, " · "))
	}
	if snap.StorageIssue != "" {
		fmt.Println("  注意：" + snap.StorageIssue)
	}
	if snap.InlineAlertsDisabled || !snap.ChangesOnly {
		printPolicy(snap)
	}
	if snap.RecoveredAt != "" && snap.OverallVerdict == observer.VerdictNormal {
		fmt.Printf("  信号恢复: %s\n", formatLocalTime(snap.RecoveredAt))
	}
	if !proxyAlive {
		fmt.Printf("  注意:     本地监听代理当前未运行（可运行 `codex-downgrade-watch daemon start`）。\n")
	}
	fmt.Printf("  网页看板: http://%s%sstatus\n", snap.ListenAddr, observer.ControlPrefix)

	fmt.Printf("\n[技术详情] 上游: %s · 可比较 %d 轮（开启 %d / 缺失 %d / 连续缺失 %d） · 其他 %d\n",
		snap.UpstreamURL, snap.FrontierTurns, snap.FrontierNormalTurns, snap.FrontierMissingTurns, snap.ConsecutiveMisses, snap.FrontierUnverifiedTurns)
	start := 0
	if *limit > 0 && len(snap.RecentTurns) > *limit {
		start = len(snap.RecentTurns) - *limit
	}
	for i := len(snap.RecentTurns) - 1; i >= start; i-- {
		t := snap.RecentTurns[i]
		fmt.Printf("  [%s] %s request=%s effort=%s response=%s server=%s safety_buf=%s frames=%d values=%d ignored=%d turn_state=%t faster=%s out=%d rsn=%d -> %s %s\n",
			formatLocalTime(t.Timestamp), t.Transport, t.RequestedModel, t.ReasoningEffort, t.ResponseModel, t.ServerModel, t.Signal, t.MetadataFrames, t.SignalValues, t.UnrelatedFrames, t.TurnStateObserved, t.FasterModel, t.OutputTokens, t.ReasoningTokens, t.Verdict, t.Note)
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
	fmt.Printf("已打开检测结果 %s\n", dashURL)
	return nil
}

func runAlerts(args []string) error {
	action := "status"
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = strings.ToLower(strings.TrimSpace(args[0]))
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("alerts", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(flagArgs)

	cfg := loadWatchConfig(*codexHome)
	if action == "status" {
		snap, _, err := loadLocalStatus(cfg)
		if os.IsNotExist(err) {
			fmt.Println("默认仅在发现异常时提醒一次，正常回复保持原样。")
			return nil
		}
		if err != nil {
			return err
		}
		printPolicy(snap)
		return nil
	}
	var endpoint string
	switch action {
	case "on", "enable", "true", "1":
		endpoint = "alerts?enabled=true"
	case "off", "disable", "mute", "false", "0":
		endpoint = "alerts?enabled=false"
	case "all", "changes":
		endpoint = "alerts?policy=" + action
	default:
		return fmt.Errorf("用法: codex-downgrade-watch alerts <on|all|changes|off|status> [--codex-home ~/.codex]")
	}
	snap, err := changeObserver(cfg, endpoint, func(s *observer.StateStore) observer.StateSnapshot {
		if action == "all" || action == "changes" {
			return s.SetAlertPolicy(action == "changes")
		}
		return s.SetInlineAlertsEnabled(endpoint == "alerts?enabled=true")
	})
	if err != nil {
		return err
	}
	printPolicy(&snap)
	return nil
}

func runRetest(args []string) error {
	fs := flag.NewFlagSet("retest", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	cfg := loadWatchConfig(*codexHome)
	if _, err := changeObserver(cfg, "retest", (*observer.StateStore).StartRetest); err != nil {
		return err
	}
	fmt.Println("已开始新一轮观测，原有记录保留。")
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
	switch mode {
	case "downgraded", "downgrade", "still", "still_downgraded", "recover", "recovered", "off":
	default:
		return fmt.Errorf("无法识别演练选项 %q，已有设置保持不变", mode)
	}
	snap, err := changeObserver(cfg, "simulate?mode="+url.QueryEscape(mode), func(s *observer.StateStore) observer.StateSnapshot { return s.SetSimulation(mode) })
	if err != nil {
		return err
	}
	switch {
	case mode == "off":
		fmt.Println("已关闭演练模式。")
	case snap.InlineAlertsDisabled:
		return fmt.Errorf("当前已静音，未安排演练")
	case snap.PendingSimulation == "":
		return fmt.Errorf("无法设置演练，请检查参数")
	default:
		fmt.Println("将在下一条合适的回复中预览提醒。")
	}
	return nil
}

func runClear(args []string) error {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	cfg := loadWatchConfig(*codexHome)
	if fs.NArg() != 0 {
		return fmt.Errorf("用法: codex-downgrade-watch clear [--codex-home ~/.codex]")
	}
	if _, err := changeObserver(cfg, "clear?scope=all", (*observer.StateStore).Clear); err != nil {
		return err
	}
	fmt.Println("已清空本地观测记录。")
	return nil
}

func pickListenAddr(preferred string) (string, bool) {
	if ln, err := net.Listen("tcp", preferred); err == nil {
		_ = ln.Close()
		return preferred, false
	}
	host, _, err := net.SplitHostPort(preferred)
	if err != nil || host == "" {
		host = "127.0.0.1"
	}
	for port := 18766; port <= 18795; port++ {
		cand := fmt.Sprintf("%s:%d", host, port)
		if ln, lErr := net.Listen("tcp", cand); lErr == nil {
			_ = ln.Close()
			return cand, true
		}
	}
	return preferred, false
}

func rotateConfigBackups(codexHome string, keep int) {
	matches, err := filepath.Glob(filepath.Join(codexHome, "config.toml.bak-downgrade-watch-*"))
	if err != nil || len(matches) <= keep {
		return
	}
	sort.Strings(matches)
	for _, old := range matches[:len(matches)-keep] {
		_ = os.Remove(old)
	}
}

func isUnderTempDir(dir string) bool {
	absDir, err1 := filepath.Abs(dir)
	absTmp, err2 := filepath.Abs(os.TempDir())
	if err1 != nil || err2 != nil {
		return false
	}
	a := strings.ToLower(filepath.Clean(absDir))
	t := strings.ToLower(filepath.Clean(absTmp))
	return a == t || strings.HasPrefix(a, t+string(filepath.Separator))
}

// Restore only a route still owned by this installation. A user may have
// edited base_url manually, changed providers or switched login type since.
func restoreManagedRoute(raw string, cfg watchConfig) string {
	local := localProxyURLForUpstream(cfg.ListenAddr, cfg.UpstreamURL)
	if cfg.ModifiedOfficial && detectTopLevelString(raw, "openai_base_url") == local {
		if cfg.OriginalOpenAIBaseURL == "" {
			return removeTopLevelKey(raw, "openai_base_url")
		}
		return setTopLevelString(raw, "openai_base_url", cfg.OriginalOpenAIBaseURL)
	}
	if cfg.ProviderName != "" && !strings.EqualFold(cfg.ProviderName, "openai") && detectProviderBaseURL(raw, cfg.ProviderName) == local {
		if cfg.OriginalBaseURL == "" {
			return removeProviderBaseURL(raw, cfg.ProviderName)
		}
		return rewriteProviderBaseURL(raw, cfg.ProviderName, cfg.OriginalBaseURL)
	}
	return raw
}

func runInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	listen := fs.String("listen", defaultListenAddr, "Local observer proxy listen address")
	upstream := fs.String("upstream", "auto", "Upstream URL: auto|official|openai-api|https://...")
	noRoute := fs.Bool("no-route", false, "Only install native plugin without rewriting Codex base_url")
	allowRemote := fs.Bool("allow-remote", false, "Allow binding to non-loopback address")
	startBg := fs.Bool("daemon", false, "Immediately start detached background proxy daemon")
	autostart := fs.Bool("autostart", false, "Register user-level OS login autostart for background proxy")
	legacyMCP := fs.Bool("legacy-mcp", false, "Also write top-level [mcp_servers] block for older Codex CLI builds")
	noPath := fs.Bool("no-path", false, "Do not add binary directory to user PATH")
	_ = fs.Bool("no-welcome", false, "Compatibility flag. Normal replies are always silent by default.")
	_ = fs.Parse(args)

	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	home := *codexHome
	wDir := watchDir(home)
	existingCfg := loadWatchConfig(home)
	configPath := filepath.Join(wDir, "config.json")
	oldConfig, readErr := os.ReadFile(configPath)
	existing := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	if existing && !json.Valid(oldConfig) {
		return fmt.Errorf("无法读取原代理配置，请检查 %s", configPath)
	}
	var oldHealth proxyHealth
	var running bool
	if existing {
		oldHealth, running = readProxyHealth(existingCfg.ListenAddr)
	}

	listenAddr := *listen
	portShifted := false
	if !explicit["listen"] {
		if existing {
			listenAddr = existingCfg.ListenAddr
		} else {
			listenAddr, portShifted = pickListenAddr(defaultListenAddr)
		}
	}

	if err := validateListenAddr(listenAddr, *allowRemote); err != nil {
		return err
	}

	if !running || listenAddr != existingCfg.ListenAddr {
		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			return fmt.Errorf("监听地址 %s 不可用，代理配置未修改: %w", listenAddr, err)
		}
		_ = ln.Close()
	}
	// Read existing config.toml cleanly without ever touching auth.json.
	cfgPath := filepath.Join(home, "config.toml")
	rawTomlBytes, err := os.ReadFile(cfgPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	rawToml := string(rawTomlBytes)
	if len(rawTomlBytes) > 0 {
		bakPath := cfgPath + ".bak-downgrade-watch-" + time.Now().Format("20060102-150405.000000000")
		if err := os.WriteFile(bakPath, rawTomlBytes, 0o600); err != nil {
			return err
		}
		rotateConfigBackups(home, 3)
	}

	activeProvider := detectTopLevelString(rawToml, "model_provider")
	provider := activeProvider
	if provider == "" || strings.EqualFold(provider, "openai") {
		provider = "openai"
	}
	if existing && existingCfg.ProviderName != provider && !*noRoute {
		rawToml = restoreManagedRoute(rawToml, existingCfg)
		existingCfg.OriginalBaseURL, existingCfg.OriginalOpenAIBaseURL = "", ""
	}
	local := localProxyURLForUpstream(existingCfg.ListenAddr, existingCfg.UpstreamURL)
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
			} else if existing && existingCfg.ProviderName == activeProvider && curBase == local {
				targetUpstream = existingCfg.UpstreamURL
				providerName = activeProvider
			} else {
				return fmt.Errorf("provider %q has no non-local upstream base_url in config.toml; pass --upstream https://...", activeProvider)
			}
		} else {
			providerName = "openai"
			if curTopOpenAIBase != "" && !isLocalhostURL(curTopOpenAIBase) {
				targetUpstream = curTopOpenAIBase
				origOpenAIBaseURL = curTopOpenAIBase
			} else if existing && existingCfg.ModifiedOfficial && curTopOpenAIBase == local {
				targetUpstream = existingCfg.UpstreamURL
			} else if curTopOpenAIBase != "" {
				return fmt.Errorf("已配置其他本地上游，请通过 --upstream 指定真实地址")
			} else {
				origOpenAIBaseURL = ""
				targetUpstream = officialUpstream
			}
		}
	} else {
		if isCustomProvider {
			providerName = activeProvider
			if curBase := detectProviderBaseURL(rawToml, activeProvider); !existing || curBase != local {
				origBaseURL = curBase
			}
		} else {
			providerName = "openai"
			if !existing || curTopOpenAIBase != local {
				origOpenAIBaseURL = curTopOpenAIBase
			}
		}
	}

	if _, err := observer.ParseUpstream(targetUpstream, listenAddr); err != nil {
		return err
	}
	// Preserve even a previous local relay when the user explicitly selects
	// another provider. Never copy embedded credentials into watch config.
	for _, original := range []string{origBaseURL, origOpenAIBaseURL} {
		if original != "" {
			if _, err := observer.ParseUpstream(original, ""); err != nil {
				return err
			}
		}
	}
	restart := running && (listenAddr != existingCfg.ListenAddr || !oldHealth.matches(watchConfig{UpstreamURL: targetUpstream}))
	if restart {
		if _, err := os.Stat(daemonPIDPath(home)); err != nil {
			return fmt.Errorf("旧版代理由 Codex 托管，请先完全退出 Codex，再运行此安装程序")
		}
	}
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

	// Clean up legacy standalone skill dirs so no stale skills linger.
	_ = os.RemoveAll(filepath.Join(home, "skills", "codex-downgrade-watch"))
	_ = os.RemoveAll(filepath.Join(home, "skills", "check-downgrade"))

	// Register native Codex Desktop/CLI plugin (local marketplace + plugin cache + icon + .mcp.json).
	marketplaceDir, err := installNativeCodexPlugin(home, dstBin)
	if err != nil {
		return fmt.Errorf("install native codex plugin: %w", err)
	}

	newToml := rawToml
	if !*noRoute {
		localURL := localProxyURLForUpstream(listenAddr, targetUpstream)
		if isCustomProvider {
			newToml = rewriteProviderBaseURL(newToml, providerName, localURL)
			modifiedOfficial = false
		} else {
			newToml = setTopLevelString(newToml, "openai_base_url", localURL)
			modifiedOfficial = true
		}
	}
	if *legacyMCP {
		newToml = upsertMCPBlock(newToml, dstBin, home)
	} else {
		// Native plugin .mcp.json owns the MCP lifecycle cleanly with zero duplicate entries.
		newToml = removeMCPBlock(newToml)
	}
	newToml = upsertPluginBlocks(newToml, marketplaceDir)

	statePath := filepath.Join(wDir, "state.json")
	newWatchCfg := watchConfig{
		ListenAddr:            listenAddr,
		UpstreamURL:           targetUpstream,
		StatePath:             statePath,
		ProviderName:          providerName,
		OriginalBaseURL:       origBaseURL,
		OriginalOpenAIBaseURL: origOpenAIBaseURL,
		ModifiedOfficial:      modifiedOfficial,
		AllowRemote:           *allowRemote,
		AutostartEnabled:      existingCfg.AutostartEnabled || *autostart,
	}
	if restart {
		if err := stopDaemon(home); err != nil {
			return err
		}
		*startBg = true
	}
	rollback := func() {
		if existing {
			_ = os.WriteFile(configPath, oldConfig, 0600)
		} else {
			_ = os.Remove(configPath)
		}
		if restart {
			_ = startDaemon(home)
		}
	}
	if err := saveWatchConfig(home, newWatchCfg); err != nil {
		rollback()
		return err
	}
	if err := os.WriteFile(cfgPath, []byte(newToml), 0o600); err != nil {
		_ = os.WriteFile(cfgPath, rawTomlBytes, 0600)
		rollback()
		return fmt.Errorf("write config.toml: %w", err)
	}

	var pathNote string
	if !*noPath && !isUnderTempDir(home) {
		_, pathNote = ensureUserPath(filepath.Dir(dstBin))
	}

	if *autostart {
		if err := installAutostart(home, dstBin); err != nil {
			fmt.Fprintf(os.Stderr, "[警告] 注册开机自启失败: %v\n", err)
		} else {
			fmt.Printf("  开机自启: 已注册（无黑框后台静默自启）\n")
		}
	}
	if *startBg {
		if err := startDaemon(home); err != nil {
			_ = os.WriteFile(cfgPath, rawTomlBytes, 0600)
			rollback()
			return fmt.Errorf("启动后台代理失败，已尝试还原路由: %w", err)
		}
	}

	fmt.Printf("Codex 降智检测 v%s 已安装。请重新打开 Codex。\n", appVersion)
	if pathNote != "" {
		fmt.Println(pathNote)
	}
	if portShifted {
		fmt.Printf("默认端口已占用，已自动改用 %s。\n", listenAddr)
	}
	if *noRoute {
		fmt.Println("保留了原有连接设置，请确认对话已接入本机插件。")
	} else {
		fmt.Println("疑似降智时默认在对话里提醒一次，正常时不打扰。")
	}

	if !isCustomProvider && strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" && strings.EqualFold(*upstream, "auto") && origOpenAIBaseURL == "" {
		fmt.Println("当前按 ChatGPT 登录方式安装。如使用官方按量 API，请运行 codex-downgrade-watch uninstall，暂不支持该方式。")
	}
	if profs := detectProfileProviders(rawToml); len(profs) > 0 {
		fmt.Printf("仅接入当前默认连接。使用其他配置（%s）时，请单独确认检测是否生效。\n", strings.Join(profs, ", "))
	}
	return nil
}

func runUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	purge := fs.Bool("purge", false, "Also delete local state/logs/binaries and remove user PATH entry")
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
	txt := restoreManagedRoute(string(rawBytes), cfg)
	txt = removeMCPBlock(txt)
	txt = removePluginBlocks(txt)
	if err := os.WriteFile(cfgPath, []byte(txt), 0o600); err != nil {
		return err
	}

	// Clean up native plugin cache/marketplace and legacy skills cleanly.
	removeNativeCodexPlugin(home)
	_ = os.RemoveAll(filepath.Join(home, "skills", "check-downgrade"))
	_ = os.RemoveAll(filepath.Join(home, "skills", "codex-downgrade-watch"))

	if *purge {
		if !isUnderTempDir(home) {
			removeUserPath(filepath.Dir(installedBinPath(home)))
		}
		wDir := watchDir(home)
		for _, f := range []string{"config.json", "state.json", "state.json.turns", "proxy.log", "proxy.pid"} {
			_ = os.Remove(filepath.Join(wDir, f))
		}
		_ = os.Remove(installedBinPath(home) + ".old")
		_ = os.RemoveAll(wDir)
		fmt.Printf("已彻底卸载：还原 %s、移除插件/PATH 并清理本地数据目录。\n", cfgPath)
		return nil
	}

	fmt.Printf("已还原 %s 并移除 codex-downgrade-watch 插件配置（如需同时删除本地日志与程序，可追加 --purge）。\n", cfgPath)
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
