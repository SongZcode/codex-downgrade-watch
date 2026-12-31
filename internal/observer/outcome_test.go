package observer

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Keep the small status window and inline warnings in agreement. Low evidence
// should never look like a confirmed normal turn or a downgrade.
func TestOutcomeAndConversationAgree(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	r := benchmarkRecord(1)
	assert := func(want string) {
		t.Helper()
		snap := s.Snapshot()
		v := snap.Accounts[snap.ActiveAccountKey].Outcome()
		if v.Title != want {
			t.Fatalf("got %s, want %s for %s", v.Title, want, snap.OverallVerdict)
		}
	}
	assert("暂无检测数据")
	s.finishReply(r, true)
	assert("状态正常")
	for _, sig := range []Signal{SignalOff, SignalInvalid, SignalConflict, SignalMissing} {
		r.Signal = sig
		r.SignalValues = 0
		if s.finishReply(r, true) != nil {
			t.Fatal("early notice")
		}
		if sig == SignalMissing {
			assert("等待下一轮检测")
		} else {
			assert("检测数据不足")
		}
	}
	n := s.finishReply(r, true)
	if n == nil || n.text != downgradeFooter {
		t.Fatal("missing notice")
	}
	assert("已检测到降智")
	r.Signal = SignalOn
	r.ResponseModel = "gpt-6.3-alias"
	if s.finishReply(r, true) != nil {
		t.Fatal("name alias warning")
	}
	assert("检测数据不足")
	r.ResponseModel = "gpt-5.6"
	if n := s.finishReply(r, true); n == nil || n.text != downgradeFooter {
		t.Fatal("lower model missing")
	}
	assert("已检测到降智")
	r.ResponseModel = r.RequestedModel
	requireRecovery(t, s.finishReply(r, true))
	if s.finishReply(r, true) != nil {
		t.Fatal("unexpected repeated recovery")
	}
	assert("状态正常")
	s.StartRetest()
	assert("暂无检测数据")
}

// Use the same public result that the dashboard reads. A lower reported
// model is actionable even on a relay that sends no other metadata.
func TestRelayLowerModelResultAndNotice(t *testing.T) {
	s, err := NewStateStore("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := TurnRecord{Transport: "http_sse", Upstream: "relay.example", RequestedModel: "gpt-5.4", ResponseModel: "gpt-5.4-mini"}
	check := func(state, title string) {
		t.Helper()
		payload, ok := s.statusJSON(true, "")
		var v dashboardView
		if !ok || json.Unmarshal(payload.data, &v) != nil || v.State != state || v.Title != title {
			t.Fatalf("dashboard %s, expected %s / %s", payload.data, state, title)
		}
	}
	check("waiting", "暂无检测数据")
	const notice = "\n\n⚠️ **已检测到降智**"
	if got := s.finishReply(r, true); got == nil || got.text != notice {
		t.Fatalf("unexpected notice: %+v", got)
	}
	check("downgraded", "已检测到降智")
	if got := s.finishReply(r, true); got == nil || got.text != notice {
		t.Fatal("missing exact footer on repeated lower model")
	}
	r.ResponseModel = r.RequestedModel
	r.Signal = SignalOn
	requireRecovery(t, s.finishReply(r, true))
	if s.finishReply(r, true) != nil {
		t.Fatal("unexpected repeated relay recovery")
	}
	check("normal", "状态正常")
	s.SetInlineAlertsEnabled(false)
	r.ResponseModel = "gpt-5.4-mini"
	if got := s.finishReply(r, true); got != nil {
		t.Fatal("muted warning was shown")
	}
	check("downgraded", "已检测到降智")
}

func TestDirectHTTPNoComparableInformationIsQuiet(t *testing.T) {
	for _, host := range []string{"chatgpt.com", "relay.example", "api.openai.com"} {
		s, _ := NewStateStore("", "", "")
		for range 6 {
			r := TurnRecord{Transport: "http_sse", Upstream: host, RequestedModel: "gpt-6.3"}
			r.absorbHTTP(http.Header{"Content-Type": {"text/event-stream"}, "X-Codex-Plan-Type": {"team"}})
			if s.finishReply(r, true) != nil || s.Snapshot().ConsecutiveMisses != 0 {
				t.Fatal(host, "unrelated headers counted")
			}
		}
	}
}

func TestSmallWindowContainsOnlyResultAndReminderToggle(t *testing.T) {
	for _, file := range []string{"dashboard/index.html", "dashboard/app.js"} {
		raw, err := dashboardFiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, term := range []string{"安全缓冲", "安全头", "配额", "元数据", "信号", "模型名称", "recent_turns", "<table", "<select"} {
			if strings.Contains(string(raw), term) {
				t.Errorf("technical data %q leaked into %s", term, file)
			}
		}
	}
	for _, footer := range []string{downgradeFooter, recoveredFooter, simMissingFooter, simStillFooter, simRecoveredFooter} {
		if strings.Count(footer, "\n") != 2 || strings.Contains(footer, "安全缓冲") || strings.Contains(footer, "信号") {
			t.Fatal("inline notice should be one plain sentence", footer)
		}
	}
}
