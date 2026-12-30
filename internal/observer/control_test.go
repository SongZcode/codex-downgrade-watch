package observer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func controlRequest(p *Proxy, method, path, etag string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:18765"+ControlPrefix+path, nil)
	if etag != "" {
		r.Header.Set("If-None-Match", etag)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

func TestStatusCachingExpiryAndAccountBoundaries(t *testing.T) {
	s, _ := NewStateStore("", "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	advance := useTestClock(s, time.Date(2026, 12, 20, 15, 40, 0, 0, time.UTC))
	p, _ := NewProxy("https://chatgpt.com/backend-api/codex", s)
	first, second := benchmarkRecord(1), benchmarkRecord(2)
	first.TurnKey = "do-not-send-to-browser"
	first.ServerModel = "gpt-6.3-2026-12-20"
	second.ServerModel = "internal-only-other-account"
	s.Record(first)
	s.Record(second)
	const dashboard = "status?format=json&view=dashboard"
	view := dashboard + "&account=" + first.AccountKey
	r := controlRequest(p, "GET", view, "")
	var v dashboardView
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != "normal" || v.Title != "暂未发现降智" || v.CheckedAt == "" || strings.Contains(r.Body.String(), "recent_turns") ||
		strings.Contains(r.Body.String(), first.ServerModel) || strings.Contains(r.Body.String(), second.ServerModel) ||
		strings.Contains(r.Body.String(), first.AccountKey) || strings.Contains(r.Body.String(), first.TurnKey) {
		t.Fatal("account isolation")
	}
	tag := r.Header().Get("ETag")
	if tag == "" || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing cache controls")
	}
	same := controlRequest(p, "GET", view, tag)
	if same.Code != 304 || same.Body.Len() != 0 {
		t.Fatal("idle polling re-sent history")
	}
	if other := controlRequest(p, "GET", dashboard, tag); other.Code != 200 || other.Header().Get("ETag") == tag {
		t.Fatal("cross account 304")
	}
	if full := controlRequest(p, "GET", "status", tag); full.Code != 200 || !strings.Contains(full.Body.String(), second.ServerModel) {
		t.Fatal("old full API must work")
	}
	advance(25 * time.Hour)
	expired := controlRequest(p, "GET", view, tag)
	if expired.Code != 200 || !strings.Contains(expired.Body.String(), `"state":"waiting"`) {
		t.Fatal("stale result cached")
	}
	tag = expired.Header().Get("ETag")
	muted := controlRequest(p, "POST", "alerts?policy=off&view=dashboard", "")
	if muted.Code != 200 || !s.Snapshot().InlineAlertsDisabled || controlRequest(p, "GET", view, tag).Code == 304 {
		t.Fatal("mutation not visible")
	}
	r = controlRequest(p, "POST", "clear?scope=account&account="+first.AccountKey, "")
	got := s.Snapshot()
	if r.Code != 200 || got.ActiveAccountKey != second.AccountKey || got.TotalObservedTurns != 1 || len(got.Accounts[first.AccountKey].RecentTurns) != 0 {
		t.Fatal("clear account scope")
	}
}

func TestInvalidControlRequestsAreSideEffectFree(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	s.Record(benchmarkRecord(0))
	s.SetSimulation("downgraded")
	p, _ := NewProxy("https://chatgpt.com", s)
	for _, path := range []string{"alerts", "alerts?enabled=maybe", "alerts?policy=yes", "simulate?mode=bogus", "clear?scope=bad", "clear?scope=account", "clear?account=missing", "clear?view=dashboard", "clear?scope=account&account=missing", "retest?account=missing"} {
		if r := controlRequest(p, "POST", path, ""); r.Code != 400 {
			t.Errorf("%s returned %d", path, r.Code)
		}
	}
	for _, origin := range []string{"http://localhost:5000", "http://127.0.0.1:8877", "https://127.0.0.1:18765", "null"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18765"+ControlPrefix+"clear", nil)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Error("unexpected origin accepted")
		}
	}
	snap := s.Snapshot()
	if snap.TotalObservedTurns != 1 || snap.InlineAlertsDisabled || snap.PendingSimulation != "downgraded" {
		t.Fatal("invalid input mutated state")
	}
}

func TestDashboardShellIsStatic(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	r := benchmarkRecord(1)
	r.RequestedModel = "gpt-6-private"
	s.Record(r)
	p, _ := NewProxy("https://example.org", s)
	req := httptest.NewRequest("GET", "http://localhost:18765"+ControlPrefix+"status", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "app.js") || strings.Contains(w.Body.String(), r.RequestedModel) || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("dashboard shell")
	}
	for _, path := range []string{"app.js", "style.css", "icon.svg"} {
		if asset := controlRequest(p, "GET", path, ""); asset.Code != 200 || asset.Body.Len() == 0 {
			t.Fatal("missing asset", path)
		}
	}
}

func TestConcurrentReadersAndTurns(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy("https://example.org", s)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 45; j++ {
				r := benchmarkRecord(i)
				r.TurnKey = fmt.Sprintf("%d-%d", i, j)
				s.finishReply(r, true)
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				for _, path := range []string{"status?view=dashboard", "status", "health"} {
					w := controlRequest(p, "GET", path, "")
					if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
						t.Errorf("concurrent read %s failed", path)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	snap := s.Snapshot()
	for i := range 4 {
		if a := snap.Accounts[benchmarkRecord(i).AccountKey]; a == nil || a.FrontierNormalTurns != 45 {
			t.Fatal("lost observations")
		}
	}
}
