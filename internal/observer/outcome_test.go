package observer

import (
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
	assert("暂时无法判断")
	s.finishReply(r, true)
	assert("暂未发现降智")
	for _, sig := range []Signal{SignalOff, SignalInvalid, SignalConflict, SignalMissing} {
		r.Signal = sig
		r.SignalValues = 0
		if s.finishReply(r, true) != nil {
			t.Fatal("early notice")
		}
		assert("暂时无法判断")
	}
	n := s.finishReply(r, true)
	if n == nil || n.text != missingFooter {
		t.Fatal("missing notice")
	}
	assert("疑似降智")
	r.Signal = SignalOn
	r.ResponseModel = "gpt-6.3-alias"
	if s.finishReply(r, true) != nil {
		t.Fatal("name alias warning")
	}
	assert("暂时无法判断")
	r.ResponseModel = "gpt-5.6"
	if n := s.finishReply(r, true); n == nil || n.text != mismatchFooter {
		t.Fatal("lower model missing")
	}
	assert("疑似降智")
	r.ResponseModel = r.RequestedModel
	if s.finishReply(r, true) != nil {
		t.Fatal("unexpected recovery")
	}
	assert("暂未发现降智")
	s.StartRetest()
	assert("暂时无法判断")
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
	for _, footer := range []string{missingFooter, mismatchFooter, recoveredFooter, simMissingFooter, simStillFooter, simRecoveredFooter} {
		if strings.Count(footer, "\n") != 2 || strings.Contains(footer, "安全缓冲") || strings.Contains(footer, "信号") {
			t.Fatal("inline notice should be one plain sentence", footer)
		}
	}
}
