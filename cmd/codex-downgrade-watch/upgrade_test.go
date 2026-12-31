package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"codex-downgrade-watch/internal/observer"
)

func TestExplicitLocalRelayRoundTrip(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("install should not contact upstream") }))
	defer relay.Close()
	for _, tc := range []struct{ name, config string }{
		{"default", "openai_base_url = \"" + relay.URL + "/v1\"\n"},
		{"custom", "model_provider = \"local\"\n[model_providers.local]\nbase_url = \"" + relay.URL + "/v1\"\n"},
		{"absent", "model_provider = \"local\"\n[model_providers.local]\nname = \"local\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			f := filepath.Join(home, "config.toml")
			if err := os.WriteFile(f, []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			common := []string{"--codex-home", home, "--no-path"}
			args := append(common, "--upstream", relay.URL+"/v1", "--listen", testListenAddress(t))
			if err := runInstall(args); err != nil {
				t.Fatal(err)
			}
			if err := runInstall(common); err != nil {
				t.Fatal(err)
			}
			if err := runUninstall([]string{"--codex-home", home}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(f)
			if err != nil || strings.TrimSpace(string(got)) != strings.TrimSpace(tc.config) {
				t.Fatalf("lost original route: %q %v", got, err)
			}
		})
	}
}

func TestVersionOnlyUpgradePreservesUserConfig(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "config.toml")
	if err := os.WriteFile(file, []byte("\ufeffmodel = 'gpt-5.4'\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--codex-home", home, "--no-path", "--listen", testListenAddress(t), "--upstream", "auto"}
	if err := runInstall(args); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(base), "enabled = true", "enabled = true  # keep my comments", 1)
	want += "\r\n[profiles.test]\r\nmodel = 'gpt-5.4'\r\n"
	if err := os.WriteFile(file, []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := runInstall(args); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != want {
		t.Fatal("reformatted unchanged config", err)
	}
	after, err := os.Stat(file)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("replaced unchanged config", err)
	}
}

func TestUnsafeUpstreamRejectedBeforeChanges(t *testing.T) {
	addr := testListenAddress(t)
	_, port, _ := net.SplitHostPort(addr)
	for _, bad := range []string{"http://localhost:" + port + "/v1", "http://127.0.0.1:" + port + "/responses", "https://user:private@relay.example", "https://relay.example?key=private", "https://relay.example#private", "https://0.0.0.0", "ftp://example.org", "https://example.org:99999"} {
		home := t.TempDir()
		err := runInstall([]string{"--codex-home", home, "--listen", addr, "--upstream", bad, "--no-path"})
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("invalid URL accepted or disclosed")
		}
		if _, err = os.Stat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
			t.Fatal("modified user config")
		}
		state := filepath.Join(home, "state.json")
		if _, err := observer.NewStateStore(state, addr, bad); err == nil {
			t.Fatal("unsafe state accepted")
		}
		if _, err = os.Stat(state); !os.IsNotExist(err) {
			t.Fatal("persisted an invalid address")
		}
	}
}

func TestLocalDoctorAndOfflineControls(t *testing.T) {
	var upstreamCalls atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { upstreamCalls.Add(1) }))
	defer relay.Close()
	home := t.TempDir()
	addr := testListenAddress(t)
	if err := runInstall([]string{"--codex-home", home, "--upstream", relay.URL, "--listen", addr, "--no-path", "--no-welcome"}); err != nil {
		t.Fatal(err)
	}
	cfg := loadWatchConfig(home)
	cli := []string{"--codex-home", home}
	if err := runAlerts(append([]string{"off"}, cli...)); err != nil {
		t.Fatal(err)
	}
	s, err := observer.NewStateStore(cfg.StatePath, addr, relay.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetAppVersion(appVersion)
	if !s.InlineAlertsDisabled() {
		t.Fatal("offline change did not survive startup")
	}
	p, err := observer.NewProxy(relay.URL, s)
	if err != nil {
		t.Fatal(err)
	}
	local := httptest.NewUnstartedServer(p)
	_ = local.Listener.Close()
	local.Listener, err = net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	local.Start()
	defer local.Close()
	if err := runDoctor(cli); err != nil {
		t.Fatal(err)
	}
	if err := runAlerts(append([]string{"on"}, cli...)); err != nil {
		t.Fatal(err)
	}
	if s.InlineAlertsDisabled() || !s.Snapshot().ChangesOnly || upstreamCalls.Load() != 0 {
		t.Fatal("control operation touched upstream or lost preferences")
	}
}
