package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"codex-downgrade-watch/internal/mcp"
	"codex-downgrade-watch/internal/observer"
)

const (
	defaultListenAddr = "127.0.0.1:18765"
	officialUpstream  = "https://chatgpt.com/backend-api/codex"
)

type watchConfig struct {
	ListenAddr       string `json:"listen_addr"`
	UpstreamURL      string `json:"upstream_url"`
	StatePath        string `json:"state_path"`
	ProviderName     string `json:"provider_name,omitempty"`
	OriginalBaseURL  string `json:"original_base_url,omitempty"`
	ModifiedOfficial bool   `json:"modified_official,omitempty"`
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
			cfg.ModifiedOfficial = loaded.ModifiedOfficial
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
		printUsage()
		os.Exit(1)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "proxy":
		err = runProxy(args)
	case "mcp":
		err = runMCP(args)
	case "status":
		err = runStatus(args)
	case "clear":
		err = runClear(args)
	case "install":
		err = runInstall(args)
	case "uninstall":
		err = runUninstall(args)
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
	fmt.Fprintln(os.Stderr, `codex-downgrade-watch — 零消耗 Codex 降智被动检测插件

用法:
  codex-downgrade-watch proxy     [--listen 127.0.0.1:18765] [--upstream https://...] [--state path]
  codex-downgrade-watch mcp       [--codex-home ~/.codex] [--no-auto-proxy]
  codex-downgrade-watch status    [--codex-home ~/.codex] [--json] [--limit 10]
  codex-downgrade-watch clear     [--codex-home ~/.codex]
  codex-downgrade-watch install   [--codex-home ~/.codex] [--upstream auto|official|URL] [--listen 127.0.0.1:18765] [--no-route]
  codex-downgrade-watch uninstall [--codex-home ~/.codex]`)
}

func resolveUpstreamPreset(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "official", "openai", "chatgpt":
		return officialUpstream
	default:
		return strings.TrimSpace(v)
	}
}

func runProxy(args []string) error {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	cfg := loadWatchConfig(*codexHome)
	listen := fs.String("listen", cfg.ListenAddr, "Local listen address")
	upstream := fs.String("upstream", cfg.UpstreamURL, "Upstream base URL (official|https://...)")
	statePath := fs.String("state", cfg.StatePath, "State JSON file path")
	_ = fs.Parse(args)

	upURL := resolveUpstreamPreset(*upstream)
	store, err := observer.NewStateStore(*statePath, *listen, upURL)
	if err != nil {
		return err
	}
	proxy, err := observer.NewProxy(upURL, store)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", *listen, err)
	}
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] listening on http://%s -> %s (0 extra tokens)\n", ln.Addr().String(), upURL)
	fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] status page: http://%s%sstatus\n", ln.Addr().String(), observer.ControlPrefix)
	srv := &http.Server{Handler: proxy}
	return srv.Serve(ln)
}

func proxyAlreadyAlive(listenAddr string) bool {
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
	var store *observer.StateStore

	// Start embedded transparent observer proxy if not already running in another window.
	if !*noAutoProxy && cfg.ListenAddr != "" && cfg.UpstreamURL != "" && !proxyAlreadyAlive(cfg.ListenAddr) {
		if st, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL); err == nil {
			if px, pErr := observer.NewProxy(cfg.UpstreamURL, st); pErr == nil {
				if ln, lErr := net.Listen("tcp", cfg.ListenAddr); lErr == nil {
					store = st
					srv := &http.Server{Handler: px}
					go func() {
						_ = srv.Serve(ln)
					}()
				}
			}
		}
	}

	mcpSrv := mcp.NewServer(cfg.StatePath, statusURL, store, os.Stdin, os.Stdout)
	return mcpSrv.Serve()
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	asJSON := fs.Bool("json", false, "Output raw JSON")
	limit := fs.Int("limit", 10, "Recent turns to display")
	_ = fs.Parse(args)

	cfg := loadWatchConfig(*codexHome)
	var snap *observer.StateSnapshot
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Get("http://" + cfg.ListenAddr + observer.ControlPrefix + "status?format=json"); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var s observer.StateSnapshot
			if json.NewDecoder(resp.Body).Decode(&s) == nil {
				snap = &s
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
				OverallSummary: "尚未观测到经旁路代理的前沿模型对话（0 额外 Token 消耗）。",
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

	fmt.Printf("Codex 零消耗降智检测状态\n")
	fmt.Printf("  总体判定: %s\n", snap.OverallVerdict)
	fmt.Printf("  说明:     %s\n", snap.OverallSummary)
	fmt.Printf("  监听地址: http://%s (上游: %s)\n", snap.ListenAddr, snap.UpstreamURL)
	fmt.Printf("  统计:     前沿回合 %d（正常 %d / 缺失 %d / 连续缺失 %d）\n",
		snap.FrontierTurns, snap.FrontierNormalTurns, snap.FrontierMissingTurns, snap.ConsecutiveMisses)
	if len(snap.RecentTurns) == 0 {
		return nil
	}
	start := 0
	if *limit > 0 && len(snap.RecentTurns) > *limit {
		start = len(snap.RecentTurns) - *limit
	}
	fmt.Printf("\n最近 %d 轮观测记录:\n", len(snap.RecentTurns)-start)
	for i := len(snap.RecentTurns) - 1; i >= start; i-- {
		t := snap.RecentTurns[i]
		sb := "缺失"
		if !t.MetadataObserved {
			sb = "无元数据"
		} else if t.SafetyBufferingEnabled {
			sb = "true"
		}
		m := t.RequestedModel
		if m == "" {
			m = t.ResponseModel
		}
		fmt.Printf("  [%s] %-9s %-15s safety_buf=%-4s faster=%-10s out=%-4d rsn=%-4d -> %s\n",
			t.Timestamp, t.Transport, m, sb, t.FasterModel, t.OutputTokens, t.ReasoningTokens, t.Verdict)
	}
	return nil
}

func runClear(args []string) error {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)
	cfg := loadWatchConfig(*codexHome)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Post("http://"+cfg.ListenAddr+observer.ControlPrefix+"clear", "application/json", nil); err == nil {
		_ = resp.Body.Close()
		fmt.Println("已清空本地观测记录。")
		return nil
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
	upstream := fs.String("upstream", "auto", "Upstream URL: auto|official|https://...")
	noRoute := fs.Bool("no-route", false, "Only install MCP + skill without rewriting Codex base_url")
	_ = fs.Parse(args)

	home := *codexHome
	wDir := watchDir(home)
	binDir := filepath.Join(wDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return err
	}

	exeName := "codex-downgrade-watch"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	dstBin := filepath.Join(binDir, exeName)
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

	// Install Codex skill so Codex knows how to invoke the zero-cost check.
	skillDir := filepath.Join(home, "skills", "codex-downgrade-watch")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		return err
	}
	skillContent := strings.TrimSpace(`---
name: codex-downgrade-watch
description: 零消耗检查当前 Codex 是否被静默降智路由到小模型。当用户问“有没有降智”“是不是被切到小模型了”“检查降智状态”时启用。
---

# Codex 零消耗降智检测

通过 MCP 工具 ` + "`codex_downgrade_watch`" + ` 读取本地透明旁路监听器被动采集的真实响应头与 WebSocket ` + "`codex.response.metadata`" + `，**零额外 Token 消耗**。

## 步骤
1. 调用 ` + "`check_codex_downgrade_status`" + `（如需明细调用 ` + "`get_codex_recent_turns`" + `）。
2. 用简洁中文报告：总体判定（正常 / 疑似降智 / 已确认降智 / 暂无观测记录）、最近回合的 ` + "`x-codex-safety-buffering-enabled`" + `、模型、协议与推理 Token 数。
3. **不要**自行发起额外探测请求。
`) + "\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o600); err != nil {
		return err
	}

	// Read existing config.toml cleanly without touching auth.json.
	cfgPath := filepath.Join(home, "config.toml")
	existingCfg := loadWatchConfig(home)
	rawTomlBytes, _ := os.ReadFile(cfgPath)
	rawToml := string(rawTomlBytes)
	if len(rawTomlBytes) > 0 {
		bakPath := cfgPath + ".bak-downgrade-watch-" + time.Now().Format("20060102-150405")
		_ = os.WriteFile(bakPath, rawTomlBytes, 0o600)
	}

	activeProvider := detectTopLevelString(rawToml, "model_provider")
	targetUpstream := resolveUpstreamPreset(*upstream)
	origBaseURL := existingCfg.OriginalBaseURL
	providerName := existingCfg.ProviderName
	modifiedOfficial := existingCfg.ModifiedOfficial

	if strings.EqualFold(*upstream, "auto") {
		if activeProvider != "" && !strings.EqualFold(activeProvider, "openai") {
			curBase := detectProviderBaseURL(rawToml, activeProvider)
			if curBase != "" && !strings.Contains(curBase, *listen) {
				targetUpstream = curBase
				origBaseURL = curBase
				providerName = activeProvider
			} else if existingCfg.OriginalBaseURL != "" {
				targetUpstream = existingCfg.OriginalBaseURL
				providerName = activeProvider
			} else {
				return fmt.Errorf("provider %q has no upstream base_url in config.toml; pass --upstream https://...", activeProvider)
			}
		} else {
			targetUpstream = officialUpstream
			providerName = "openai"
		}
	} else {
		if activeProvider != "" && !strings.EqualFold(activeProvider, "openai") {
			providerName = activeProvider
			if curBase := detectProviderBaseURL(rawToml, activeProvider); curBase != "" && !strings.Contains(curBase, *listen) {
				origBaseURL = curBase
			}
		} else {
			providerName = "openai"
		}
	}

	newToml := rawToml
	if !*noRoute {
		if providerName != "" && !strings.EqualFold(providerName, "openai") {
			localURL := "http://" + *listen + "/v1"
			if strings.Contains(strings.ToLower(targetUpstream), "/backend-api/codex") {
				localURL = "http://" + *listen + "/backend-api/codex"
			}
			newToml = rewriteProviderBaseURL(newToml, providerName, localURL)
			modifiedOfficial = false
		} else {
			localURL := "http://" + *listen + "/backend-api/codex"
			newToml = setTopLevelString(newToml, "openai_base_url", localURL)
			modifiedOfficial = true
		}
	}
	newToml = upsertMCPBlock(newToml, dstBin, home)

	if err := os.WriteFile(cfgPath, []byte(newToml), 0o600); err != nil {
		return fmt.Errorf("write config.toml: %w", err)
	}

	newWatchCfg := watchConfig{
		ListenAddr:       *listen,
		UpstreamURL:      targetUpstream,
		StatePath:        filepath.Join(wDir, "state.json"),
		ProviderName:     providerName,
		OriginalBaseURL:  origBaseURL,
		ModifiedOfficial: modifiedOfficial,
	}
	if err := saveWatchConfig(home, newWatchCfg); err != nil {
		return err
	}

	fmt.Printf("安装完成（0 消耗 Codex 降智检测插件）:\n")
	fmt.Printf("  程序:     %s\n", dstBin)
	fmt.Printf("  技能:     %s\n", filepath.Join(skillDir, "SKILL.md"))
	fmt.Printf("  上游转发: http://%s -> %s\n", *listen, targetUpstream)
	fmt.Printf("  状态面板: http://%s%sstatus\n", *listen, observer.ControlPrefix)
	fmt.Printf("  重启 Codex 后会自动随 MCP 启动旁路监听；也可手动运行 `codex-downgrade-watch proxy`。\n")
	return nil
}

func runUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args)

	home := *codexHome
	cfg := loadWatchConfig(home)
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
		txt = removeTopLevelKey(txt, "openai_base_url")
	}
	txt = removeMCPBlock(txt)
	if err := os.WriteFile(cfgPath, []byte(txt), 0o600); err != nil {
		return err
	}
	fmt.Printf("已还原 %s 并移除 codex_downgrade_watch MCP 配置。\n", cfgPath)
	return nil
}

// --- Minimal safe TOML helpers (preserving comments & unrelated sections) ---

var (
	reSectionHeader = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*$`)
)

func detectTopLevelString(tomlText, key string) string {
	reKV := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=\s*"([^"]*)"`)
	for _, line := range strings.Split(tomlText, "\n") {
		if reSectionHeader.MatchString(line) {
			break
		}
		if m := reKV.FindStringSubmatch(line); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func setTopLevelString(tomlText, key, value string) string {
	reKV := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=`)
	lines := strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
	kvLine := fmt.Sprintf(`%s = %q`, key, value)
	firstSection := len(lines)
	for i, line := range lines {
		if reSectionHeader.MatchString(line) {
			firstSection = i
			break
		}
		if reKV.MatchString(line) {
			lines[i] = kvLine
			return strings.Join(lines, "\n")
		}
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:firstSection]...)
	out = append(out, kvLine)
	out = append(out, lines[firstSection:]...)
	return strings.Join(out, "\n")
}

func removeTopLevelKey(tomlText, key string) string {
	reKV := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=`)
	lines := strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	inSection := false
	for _, line := range lines {
		if reSectionHeader.MatchString(line) {
			inSection = true
		}
		if !inSection && reKV.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func detectProviderBaseURL(tomlText, provider string) string {
	targetHeader := "model_providers." + provider
	reBase := regexp.MustCompile(`^\s*base_url\s*=\s*"([^"]*)"`)
	inTarget := false
	for _, line := range strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n") {
		if m := reSectionHeader.FindStringSubmatch(line); len(m) == 2 {
			inTarget = strings.TrimSpace(m[1]) == targetHeader
			continue
		}
		if inTarget {
			if m := reBase.FindStringSubmatch(line); len(m) == 2 {
				return strings.TrimSpace(m[1])
			}
		}
	}
	return ""
}

func rewriteProviderBaseURL(tomlText, provider, newURL string) string {
	targetHeader := "model_providers." + provider
	reBase := regexp.MustCompile(`^\s*base_url\s*=`)
	lines := strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
	inTarget := false
	replaced := false
	for i, line := range lines {
		if m := reSectionHeader.FindStringSubmatch(line); len(m) == 2 {
			inTarget = strings.TrimSpace(m[1]) == targetHeader
			continue
		}
		if inTarget && reBase.MatchString(line) {
			lines[i] = fmt.Sprintf(`base_url = %q`, newURL)
			replaced = true
			break
		}
	}
	if !replaced {
		lines = append(lines, "", fmt.Sprintf("[%s]", targetHeader), fmt.Sprintf(`base_url = %q`, newURL))
	}
	return strings.Join(lines, "\n")
}

func upsertMCPBlock(tomlText, binPath, codexHome string) string {
	cleaned := strings.TrimRight(removeMCPBlock(tomlText), "\r\n")
	block := fmt.Sprintf(
		"\n\n[mcp_servers.codex_downgrade_watch]\ncommand = %q\nargs = [\"mcp\", \"--codex-home\", %q]\nenabled = true\nstartup_timeout_sec = 15\ntool_timeout_sec = 30\n",
		binPath, codexHome,
	)
	return cleaned + block
}

func removeMCPBlock(tomlText string) string {
	lines := strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	skip := false
	for _, line := range lines {
		if m := reSectionHeader.FindStringSubmatch(line); len(m) == 2 {
			hdr := strings.TrimSpace(m[1])
			if hdr == "mcp_servers.codex_downgrade_watch" || strings.HasPrefix(hdr, "mcp_servers.codex_downgrade_watch.") {
				skip = true
				continue
			}
			skip = false
		}
		if !skip {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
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
	tmp := dst + ".tmp"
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
		return err
	}
	return os.Rename(tmp, dst)
}
