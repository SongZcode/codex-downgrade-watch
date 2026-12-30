package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-downgrade-watch/internal/observer"
)

// No real upstreams or credentials. Each fixture records the path it receives.
func TestAutomaticRoutingSwitchAndRestore(t *testing.T) {
	var a, b atomic.Int32
	upstream := func(counter *atomic.Int32, signal string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RequestURI() != "/bridge/v1/responses?mode=stream" {
				t.Errorf("unexpected route %q", r.URL.RequestURI())
			}
			counter.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Codex-Primary-Used-Percent", "15")
			if signal != "" {
				w.Header().Set("X-Codex-Safety-Buffering-Enabled", signal)
			}
			io.WriteString(w, `{"id":"fixture","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
		}))
	}
	one, two := upstream(&a, "true"), upstream(&b, "")
	defer one.Close()
	defer two.Close()
	home := t.TempDir()
	file := filepath.Join(home, "config.toml")
	original := fmt.Sprintf("model_provider = 'one'\r\n# untouched\r\n[model_providers.one]\r\nbase_url = '%s/bridge/v1' # one\r\n[model_providers.two]\r\nbase_url = '%s/bridge/v1'\r\nwire_api='responses'\r\n", one.URL, two.URL)
	write := func(s string) {
		t.Helper()
		if e := os.WriteFile(file, []byte(s), 0600); e != nil {
			t.Fatal(e)
		}
	}
	read := func() string {
		t.Helper()
		raw, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		return string(raw)
	}
	write("\ufeff" + original)
	addr := testListenAddress(t)
	if e := runInstall([]string{"--codex-home", home, "--listen", addr, "--no-path"}); e != nil {
		t.Fatal(e)
	}
	cfg := loadWatchConfig(home)
	store, e := observer.NewStateStore("", addr, cfg.UpstreamURL)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	f := &routeFollower{home: home, store: store}
	if e = f.swap(cfg, false, false); e != nil {
		t.Fatal(e)
	}
	defer func() { f.table.Load().closeIdle() }()
	f.refresh()
	from, to := detectProviderBaseURL(normalizeConfigText(read()), "one"), detectProviderBaseURL(normalizeConfigText(read()), "two")
	if from == to || !strings.HasPrefix(from, "http://"+addr+watchPrefix) || !strings.HasPrefix(to, "http://"+addr+watchPrefix) {
		t.Fatal("missing dedicated routes")
	}
	call := func(base string) int {
		t.Helper()
		req := httptest.NewRequest("POST", base+"/responses?mode=stream", strings.NewReader(`{"model":"gpt-6.3-astra","input":"ok"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.ServeHTTP(w, req)
		return w.Code
	}
	state := func() string { s := store.Snapshot(); return s.Outcome().State }
	if a.Load()+b.Load() != 0 || call(from) != 200 || state() != "normal" {
		t.Fatalf("first route: %s", state())
	}
	selectProvider := func(name string) {
		write(withUserFormat(read(), setTopLevelString(normalizeConfigText(read()), "model_provider", name)))
		f.mod = fileStamp{}
		f.refresh()
		if f.table.Load().paused || f.table.Load().cfg.ProviderName != name || state() != "waiting" {
			t.Fatalf("stale result on %s: %s", name, state())
		}
	}
	selectProvider("openai")
	if detectTopLevelString(normalizeConfigText(read()), "openai_base_url") != "http://"+addr+"/backend-api/codex" || f.table.Load().cfg.UpstreamURL != officialUpstream {
		t.Fatal("official route lost")
	}
	selectProvider("two")
	if call(from) != 200 || state() != "waiting" || a.Load() != 2 || b.Load() != 0 {
		t.Fatal("old connection misdirected or contaminated active state")
	}
	for i := 0; i < 3; i++ {
		if call(to) != 200 || state() != "unknown" {
			t.Fatalf("filtered headers: %s", state())
		}
	}
	if b.Load() != 3 || a.Load() != 2 {
		t.Fatal("unexpected extra requests")
	}
	if call("http://"+addr+watchPrefix+"000000000000000000000000") != 404 {
		t.Fatal("unknown route accepted")
	}
	write(strings.Replace(read(), "enabled = true", "enabled = false", 1))
	f.refresh()
	if !f.table.Load().paused || !strings.Contains(read(), one.URL) || strings.Contains(read(), addr) {
		t.Fatal("disable did not detach")
	}
	write(strings.Replace(read(), "enabled = false", "enabled = true", 1))
	f.mod = fileStamp{}
	f.refresh()
	if f.table.Load().paused || !strings.Contains(read(), addr) {
		t.Fatal("enable did not restore")
	}
	if e := runUninstall([]string{"--codex-home", home}); e != nil {
		t.Fatal(e)
	}
	restored := read()
	if !strings.HasPrefix(restored, "\ufeff") || strings.Contains(restored, addr) || !strings.Contains(restored, "# untouched\r\n") || !strings.Contains(restored, "# one") || !strings.Contains(restored, two.URL) {
		t.Fatal("format or endpoint not restored")
	}
}

func TestAutoSwitchPreservesIncompleteConfigAndPendingLogin(t *testing.T) {
	h := t.TempDir()
	file := filepath.Join(h, "config.toml")
	addr := testListenAddress(t)
	if err := runInstall([]string{"--codex-home", h, "--listen", addr, "--no-path"}); err != nil {
		t.Fatal(err)
	}
	cfg := loadWatchConfig(h)
	good, _ := os.ReadFile(file)
	s, _ := observer.NewStateStore("", addr, cfg.UpstreamURL)
	defer s.Close()
	handler, shutdown, e := managedHandler(h, cfg, s)
	if e != nil {
		t.Fatal(e)
	}
	defer shutdown()
	f := handler.(*routeFollower)
	id := f.table.Load().id
	if e = os.WriteFile(filepath.Join(h, "auth.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	f.refresh()
	if f.table.Load().id == id {
		t.Fatal("unchanged generation after login change")
	}
	partial := []byte("model_provider = 'unfinished")
	if e = os.WriteFile(file, partial, 0600); e != nil {
		t.Fatal(e)
	}
	f.refresh()
	b, _ := os.ReadFile(file)
	if string(b) != string(partial) || !f.table.Load().paused {
		t.Fatal("changed a partial save")
	}
	if e = os.WriteFile(file, good, 0600); e != nil {
		t.Fatal(e)
	}
	end := time.Now().Add(4 * time.Second)
	for f.table.Load().paused && time.Now().Before(end) {
		time.Sleep(20 * time.Millisecond)
	}
	if f.table.Load().paused {
		t.Fatal("did not resume")
	}
}
