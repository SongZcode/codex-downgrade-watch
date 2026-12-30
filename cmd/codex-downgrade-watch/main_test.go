package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTOML_QuotedHeadersSingleQuotesCommentsAndProfiles(t *testing.T) {
	input := strings.TrimSpace(`
# User comment must survive
model_provider = 'my-relay' # inline comment

[profiles.work]
model_provider = "corp-gw"

[model_providers."my-relay"] # prod section
name = "My Relay"
base_url = 'https://relay.example.com/api/v1' # keep untouched outside base_url
wire_api = "responses"
`) + "\n"

	if got := detectTopLevelString(input, "model_provider"); got != "my-relay" {
		t.Fatalf("detectTopLevelString single-quoted failed: got %q", got)
	}
	if got := detectProviderBaseURL(input, "my-relay"); got != "https://relay.example.com/api/v1" {
		t.Fatalf("detectProviderBaseURL quoted table + single quotes failed: got %q", got)
	}
	profs := detectProfileProviders(input)
	if len(profs) != 1 || profs[0] != "work -> corp-gw" {
		t.Fatalf("detectProfileProviders unexpected: %+v", profs)
	}

	rewritten := rewriteProviderBaseURL(input, "my-relay", "http://127.0.0.1:18765/api/v1")
	if strings.Count(rewritten, "model_providers.") != 1 {
		t.Fatalf("must NOT duplicate [model_providers] section!\n%s", rewritten)
	}
	if got := detectProviderBaseURL(rewritten, "my-relay"); got != "http://127.0.0.1:18765/api/v1" {
		t.Fatalf("rewritten base_url mismatch: got %q\n%s", got, rewritten)
	}
	if !strings.Contains(rewritten, "# User comment must survive") {
		t.Fatalf("comments must be preserved:\n%s", rewritten)
	}
}

func TestInstallReinstallPortChangeAndUninstall_CustomPathNoLoop(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	origToml := strings.TrimSpace(`
model_provider = "my-relay"
model = "gpt-6.3-astra"

[model_providers."my-relay"]
name = "Custom Relay"
base_url = "https://relay.example.com/api/v1"
wire_api = "responses"
`) + "\n"
	if err := os.WriteFile(cfgPath, []byte(origToml), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. First install on default 18765 -> preserves /api/v1 path!
	if err := runInstall([]string{"--codex-home", home}); err != nil {
		t.Fatal(err)
	}
	cfg1 := loadWatchConfig(home)
	if cfg1.UpstreamURL != "https://relay.example.com/api/v1" || cfg1.OriginalBaseURL != "https://relay.example.com/api/v1" {
		t.Fatalf("unexpected cfg1: %+v", cfg1)
	}
	raw1, _ := os.ReadFile(cfgPath)
	if got := detectProviderBaseURL(string(raw1), "my-relay"); got != cfg1.localRoute() || !strings.HasSuffix(got, "/api/v1") || !strings.HasPrefix(got, "http://"+cfg1.ListenAddr+watchPrefix) {
		t.Fatalf("expected /api/v1 path preserved in local URL, got %q", got)
	}
	if !strings.Contains(string(raw1), "[marketplaces.codex-downgrade-watch]") ||
		!strings.Contains(string(raw1), `[plugins."codex-downgrade-watch@codex-downgrade-watch"]`) {
		t.Fatalf("expected native Codex marketplace + plugin blocks in config.toml:\n%s", string(raw1))
	}
	if _, err := os.Stat(filepath.Join(home, "plugins", "cache", pluginMarketplaceName, pluginName, appVersion, ".codex-plugin", "plugin.json")); err != nil {
		t.Fatalf("expected cached native plugin bundle: %v", err)
	}

	// Reinstall on a separate free port without chaining through the old proxy.
	port := testListenAddress(t)
	if err := runInstall([]string{"--codex-home", home, "--listen", port}); err != nil {
		t.Fatal(err)
	}
	cfg2 := loadWatchConfig(home)
	if cfg2.UpstreamURL != "https://relay.example.com/api/v1" || cfg2.OriginalBaseURL != "https://relay.example.com/api/v1" {
		t.Fatalf("re-install port change corrupted upstream/original URL (loop bug!): %+v", cfg2)
	}
	raw2, _ := os.ReadFile(cfgPath)
	if got := detectProviderBaseURL(string(raw2), "my-relay"); got != cfg2.localRoute() || !strings.HasSuffix(got, "/api/v1") || !strings.HasPrefix(got, "http://"+port+watchPrefix) {
		t.Fatalf("expected updated local port, got %q", got)
	}

	// 3. Uninstall restores exact original base_url and removes MCP & native plugin
	if err := runUninstall([]string{"--codex-home", home, "--purge"}); err != nil {
		t.Fatal(err)
	}
	raw3, _ := os.ReadFile(cfgPath)
	if got := detectProviderBaseURL(string(raw3), "my-relay"); got != "https://relay.example.com/api/v1" {
		t.Fatalf("uninstall did not restore original base_url: got %q", got)
	}
	if strings.Contains(string(raw3), "codex_downgrade_watch") || strings.Contains(string(raw3), "codex-downgrade-watch") {
		t.Fatalf("uninstall left MCP or plugin blocks behind:\n%s", string(raw3))
	}
	if _, err := os.Stat(filepath.Join(home, "plugins", "cache", pluginMarketplaceName)); !os.IsNotExist(err) {
		t.Fatalf("uninstall should remove native plugin cache dir")
	}
	if _, err := os.Stat(watchDir(home)); !os.IsNotExist(err) {
		t.Fatalf("uninstall --purge should remove downgrade-watch data dir")
	}
}

func TestInstallSingleSourcePluginAndBackupRotationAndSemver(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	// Include a legacy [mcp_servers.codex_downgrade_watch] block -> default install should clean it up!
	orig := "model = \"gpt-6.3-astra\"\n\n[mcp_servers.codex_downgrade_watch]\ncommand = \"old\"\n"
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed 5 old backup files to verify rotation keeps only latest 3.
	for i := 1; i <= 5; i++ {
		name := filepath.Join(home, "config.toml.bak-downgrade-watch-20260101-00000"+string(rune('0'+i)))
		_ = os.WriteFile(name, []byte("old"), 0o600)
	}

	if err := runInstall([]string{"--codex-home", home}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "[mcp_servers.codex_downgrade_watch]") {
		t.Fatalf("default install should remove duplicate top-level [mcp_servers.codex_downgrade_watch]:\n%s", string(raw))
	}
	baks, _ := filepath.Glob(filepath.Join(home, "config.toml.bak-downgrade-watch-*"))
	if len(baks) > 3 {
		t.Fatalf("expected backup rotation to keep at most 3 backups, got %d: %v", len(baks), baks)
	}

	if compareSemver("1.4.1", "v1.5.0") >= 0 {
		t.Fatal("expected 1.4.1 < v1.5.0")
	}
	if compareSemver("1.5.0", "v1.5.0") != 0 {
		t.Fatal("expected 1.5.0 == v1.5.0")
	}
	if compareSemver("1.10.0", "v1.5.0") <= 0 {
		t.Fatal("expected 1.10.0 > v1.5.0")
	}
}

func TestInstallPreservesAndRestoresTopLevelOpenAIBaseURL(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	origToml := "openai_base_url = \"https://corp-gw.example.com/openai\"\nmodel = \"gpt-6.3-astra\"\n"
	if err := os.WriteFile(cfgPath, []byte(origToml), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runInstall([]string{"--codex-home", home}); err != nil {
		t.Fatal(err)
	}
	cfg := loadWatchConfig(home)
	if cfg.UpstreamURL != "https://corp-gw.example.com/openai" || cfg.OriginalOpenAIBaseURL != "https://corp-gw.example.com/openai" {
		t.Fatalf("failed to preserve custom top-level openai_base_url: %+v", cfg)
	}
	raw, _ := os.ReadFile(cfgPath)
	if got := detectTopLevelString(string(raw), "openai_base_url"); got != cfg.localRoute() || !strings.HasSuffix(got, "/openai") || !strings.HasPrefix(got, "http://"+cfg.ListenAddr+watchPrefix) {
		t.Fatalf("unexpected local openai_base_url: %q", got)
	}

	if err := runUninstall([]string{"--codex-home", home}); err != nil {
		t.Fatal(err)
	}
	rawAfter, _ := os.ReadFile(cfgPath)
	if got := detectTopLevelString(string(rawAfter), "openai_base_url"); got != "https://corp-gw.example.com/openai" {
		t.Fatalf("uninstall must restore original openai_base_url, got %q", got)
	}
}

func TestValidateListenAddr_RejectsRemoteByDefault(t *testing.T) {
	if err := validateListenAddr("127.0.0.1:18765", false); err != nil {
		t.Fatalf("loopback should be allowed: %v", err)
	}
	if err := validateListenAddr("0.0.0.0:18765", false); err == nil {
		t.Fatal("expected 0.0.0.0 to be rejected without --allow-remote")
	}
	if err := validateListenAddr("0.0.0.0:18765", true); err != nil {
		t.Fatalf("expected 0.0.0.0 to succeed with --allow-remote: %v", err)
	}
}

func TestLocalProxyURLForUpstream(t *testing.T) {
	cases := []struct {
		up   string
		want string
	}{
		{"https://chatgpt.com/backend-api/codex", "http://127.0.0.1:18765/backend-api/codex"},
		{"https://relay.example.com/v1", "http://127.0.0.1:18765/v1"},
		{"https://relay.example.com/api/v1/", "http://127.0.0.1:18765/api/v1"},
		{"https://relay.example.com/openai", "http://127.0.0.1:18765/openai"},
		{"https://relay.example.com", "http://127.0.0.1:18765"},
	}
	for _, tc := range cases {
		if got := localProxyURLForUpstream("127.0.0.1:18765", tc.up); got != tc.want {
			t.Errorf("localProxyURLForUpstream(%q) = %q, want %q", tc.up, got, tc.want)
		}
	}
}

func testListenAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func TestProviderChangeAndUserOverride(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	const custom = `model_provider = "relay"
[model_providers.relay]
base_url = "https://relay.example.com/v1"
`
	write := func(v string) {
		if err := os.WriteFile(path, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	install := func() {
		if err := runInstall([]string{"--codex-home", home, "--no-path"}); err != nil {
			t.Fatal(err)
		}
	}
	write(custom)
	install()
	if needsUpgrade(home) {
		t.Fatal("fresh install still needs upgrade")
	}
	write(strings.Replace(read(), `model_provider = "relay"`, `model_provider = "openai"`, 1))
	install()
	cfg := loadWatchConfig(home)
	if detectProviderBaseURL(unwrapRoutes(read(), cfg), "relay") != "https://relay.example.com/v1" || cfg.UpstreamURL != officialUpstream || detectTopLevelString(read(), "openai_base_url") != cfg.localRoute() || detectProviderBaseURL(read(), "relay") == cfg.localRoute() {
		t.Fatal("mixed login routes after switching to OAuth")
	}
	write(setTopLevelString(read(), "openai_base_url", "https://user.example.com/v1"))
	if err := runUninstall([]string{"--codex-home", home}); err != nil {
		t.Fatal(err)
	}
	if detectTopLevelString(read(), "openai_base_url") != "https://user.example.com/v1" {
		t.Fatal("uninstall clobbered manual override")
	}
}

func TestInstallDoesNotAdoptForeignHTTPServer(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) }))
	defer up.Close()
	addr := strings.TrimPrefix(up.URL, "http://")
	if proxyAlreadyAlive(addr) {
		t.Fatal("generic 200 is not the watcher")
	}
	home := t.TempDir()
	if err := runInstall([]string{"--codex-home", home, "--no-path", "--listen", addr}); err == nil {
		t.Fatal("occupied port adopted")
	}
	if _, err := os.Stat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Fatal("modified config before validation")
	}
}
