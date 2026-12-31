package observer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func loweredModel(t *testing.T, s *StateStore, normal TurnRecord) {
	t.Helper()
	normal.ResponseModel = "gpt-5.4-mini"
	n := s.finishReply(normal, true)
	if n == nil || n.kind != AlertModelMismatch || n.text != downgradeFooter {
		t.Fatalf("expected downgrade, got %+v", n)
	}
}

// A v1.7.3 checkpoint can still say "waiting for the route" even
// though completed turns for that route are already in the journal.
func TestRecoveryUpgradeUsesReplayedRoute(t *testing.T) {
	for _, ended := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "state.json")
		s := newTestDisk(t, path)
		s.SetAlertPolicy(true)
		s.SelectRoute("relay", "new", "https://relay.example", false)
		r := benchmarkRecord(1)
		r.routeID = "new"
		r.Upstream = "relay.example"
		loweredModel(t, s, r)
		if ended {
			s.finishReply(r, false)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		var disk checkpointFile
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, &disk); err != nil || !disk.RoutePending {
			t.Fatalf("expected a pending route in the old checkpoint: %v", err)
		}
		disk.ReplyPolicyVersion = 1
		raw, err = json.Marshal(disk)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		s, err = NewStateStore(path, "127.0.0.1:18765", "https://relay.example")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if s.Snapshot().RoutePending {
			t.Fatal("completed route did not survive replay")
		}
		s.SelectRoute("relay", "new", "https://relay.example", false)
		if !s.Snapshot().ChangesOnly {
			t.Fatal("explicit policy lost on upgrade")
		}
		n := s.finishReply(r, true)
		if !ended {
			requireRecovery(t, n)
		} else if n != nil {
			t.Fatalf("old resolved incident replayed: %+v", n)
		}
		if s.finishReply(r, true) != nil {
			t.Fatal("duplicate recovery after upgrade")
		}
	}
}

func TestRecoveryOnlyOnceAcrossConcurrentReplies(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	defer s.Close()
	normal := benchmarkRecord(1)
	for range 2 {
		loweredModel(t, s, normal)
		start := make(chan struct{})
		const workers = 32
		notices := make(chan *turnAlertInjector, workers)
		for range workers {
			go func() {
				<-start
				if s.recordIfSilent(normal) {
					notices <- nil
					return
				}
				notices <- s.finishReply(normal, true)
			}()
		}
		close(start)
		count := 0
		for range workers {
			if n := <-notices; n != nil {
				requireRecovery(t, n)
				count++
			}
		}
		if count != 1 {
			t.Fatalf("recovery delivered %d times", count)
		}
	}
}

func TestRecoverySurvivesDeferredReplyAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := newTestDisk(t, path)
	a, b := benchmarkRecord(1), benchmarkRecord(2)
	loweredModel(t, s, a)
	if s.finishReply(b, true) != nil || s.finishReply(a, false) != nil {
		t.Fatal("cross-account or unsafe recovery")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = newTestDisk(t, path)
	if s.finishReply(b, true) != nil {
		t.Fatal("pending recovery leaked to second account")
	}
	if k, _ := s.peekAlert(a); k != AlertRecovered {
		t.Fatal("missing pending recovery")
	}
	requireRecovery(t, s.finishReply(a, true))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = newTestDisk(t, path)
	if s.finishReply(a, true) != nil || s.finishReply(b, true) != nil {
		t.Fatal("restart repeated recovery")
	}
}

func TestRecoveryRespectsDetectionWindow(t *testing.T) {
	for _, tc := range []string{"mute", "retest", "expired", "different-model", "different-path", "different-transport", "route", "clear"} {
		t.Run(tc, func(t *testing.T) {
			s, _ := NewStateStore("", "", "")
			defer s.Close()
			advance := useTestClock(s, time.Now().UTC())
			r := benchmarkRecord(1)
			loweredModel(t, s, r)
			switch tc {
			case "mute":
				s.SetInlineAlertsEnabled(false)
				s.SetInlineAlertsEnabled(true)
			case "retest":
				s.StartRetest()
			case "expired":
				advance(23 * time.Hour)
				s.finishReply(r, false)
				advance(2 * time.Hour)
			case "different-model":
				r.RequestedModel = "gpt-5.4"
				r.ResponseModel = r.RequestedModel
			case "different-path":
				r.Path = "/other/responses"
			case "different-transport":
				r.Transport = "http_sse"
			case "route":
				s.SelectRoute("another", "new", "https://relay.example", true)
				r.routeID = "new"
			case "clear":
				s.Clear()
			}
			if n := s.finishReply(r, true); n != nil {
				t.Fatalf("unexpected notice %+v", n)
			}
			if n := s.finishReply(benchmarkRecord(1), true); n != nil {
				t.Fatalf("old recovery resurrected %+v", n)
			}
		})
	}
}

func TestJSONRecoveryKeepsStructuredTextAndAvoidsExistingFooter(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	defer s.Close()
	p, err := NewProxy("https://relay.example", s)
	if err != nil {
		t.Fatal(err)
	}
	defer p.CloseIdleConnections()
	r := benchmarkRecord(1)
	r.RequestedModel = "gpt-5.4"
	r.Upstream, r.Transport = "relay.example", "http_json"
	reply := func(model, answer, footer string) {
		t.Helper()
		txt, _ := json.Marshal(answer)
		raw := []byte(fmt.Sprintf(`{"status":"completed","model":%q,"output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":%s}]}]}`, model, txt))
		got := p.appendJSONNotice(raw, r)
		if footer == "" {
			if got != nil {
				t.Fatalf("unexpected edit %s", got)
			}
		} else if val := gjson.GetBytes(got, "output.0.content.0.text").String(); val != answer+footer {
			t.Fatalf("got %q, expected %q", val, answer+footer)
		}
	}
	reply("gpt-5.4", "先正常", "")
	reply("gpt-5.4-mini", "第一轮", downgradeFooter)
	reply("gpt-5.4-mini", "第二轮", downgradeFooter)
	reply("gpt-5.4", `{"ok":true}`, "")
	reply("gpt-5.4", "第三轮", recoveredFooter)
	reply("gpt-5.4", "第四轮", "")
	reply("gpt-5.4-mini", "第五轮", downgradeFooter)
	reply("gpt-5.4", "第六轮"+recoveredFooter, "")
	reply("gpt-5.4", "第七轮", "")
}
