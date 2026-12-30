package observer

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/tidwall/gjson"
)

func TestQuietInstallMigrationAndPolicies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	// A v1.6.1 installation may be waiting to greet the user after upgrade.
	if err := os.WriteFile(path, []byte(`{"version":6,"welcome_pending":true,"app_version":"1.6.1","recent_turns":[],"accounts":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := newTestDisk(t, path)
	if !s.Snapshot().ChangesOnly {
		t.Fatal("old default not migrated")
	}
	r := benchmarkRecord(1)
	for _, sig := range []Signal{SignalOn, SignalOn, SignalOff, SignalOff, SignalConflict, SignalConflict, SignalInvalid, SignalInvalid} {
		r.Signal = sig
		if s.finishReply(r, true) != nil {
			t.Fatal("noisy signal", sig)
		}
	}
	r.Signal = SignalMissing
	r.SignalValues = 0
	if s.finishReply(r, true) != nil || s.finishReply(r, false) != nil {
		t.Fatal("premature or unsafe injection")
	}
	if notice := s.finishReply(r, true); notice == nil || notice.text != missingFooter {
		t.Fatal("deferred alert lost")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = newTestDisk(t, path)
	if s.finishReply(r, true) != nil {
		t.Fatal("restart repeated the same incident")
	}
	r.Signal = SignalOn
	if s.finishReply(r, false) != nil || s.finishReply(r, true) != nil || s.Snapshot().PendingRecoveryNotice {
		t.Fatal("quiet recovery leaked")
	}
	s.SetAlertPolicy(false)
	s.SetInlineAlertsEnabled(false)
	s = newTestDisk(t, path)
	if got := s.Snapshot(); !got.InlineAlertsDisabled || got.ChangesOnly {
		t.Fatal("explicit mute and frequency lost")
	}
	s.SetInlineAlertsEnabled(true)
	s = newTestDisk(t, path)
	if got := s.Snapshot(); got.InlineAlertsDisabled || got.ChangesOnly {
		t.Fatal("explicit opt-in lost")
	}
	r.Signal = SignalMissing
	s.finishReply(r, true)
	s.finishReply(r, true)
	if n := s.finishReply(r, true); n == nil || n.kind != AlertStillMissing {
		t.Fatal("ongoing notice lost")
	}
	r.Signal = SignalOn
	s.finishReply(r, false)
	if !s.Snapshot().PendingRecoveryNotice {
		t.Fatal("opt-in recovery not deferred")
	}
	s.SetAlertPolicy(true)
	s.SetAlertPolicy(false)
	if s.finishReply(r, true) != nil {
		t.Fatal("stale recovery resurrected")
	}
}

func TestReportOnlyLowerComparableModelNamesInChat(t *testing.T) {
	for _, tc := range []struct {
		requested, reported string
		notify              bool
	}{
		{"gpt-6.3-astra", "gpt-6.3", false},
		{"gpt-6.3-astra", "gpt-6.3-sol", false},
		{"gpt-6.3", "gpt-6.3-2026-12-01", false},
		{"gpt-6.3", "provider/model-id", false},
		{"gpt-6.3", "gpt-6.10", false},
		{"gpt-6.3", "gpt-6", false},
		{"gpt-6.3", "gpt-6.3-mini", true},
		{"GPT-6.3-ASTRA", "gpt-6-luna", true},
		{"gpt-6.10", "gpt-6.3", true},
		{"gpt-6.3", "gpt-5.6", true},
		{"gpt-6.3-mini", "gpt-5.6", false},
	} {
		s, _ := NewStateStore("", "", "")
		r := benchmarkRecord(1)
		r.RequestedModel, r.ResponseModel = tc.requested, tc.reported
		n := s.finishReply(r, true)
		if (n != nil) != tc.notify || (n != nil && n.text != mismatchFooter) {
			t.Errorf("%s -> %s: %v", tc.requested, tc.reported, n)
		}
		if s.finishReply(r, true) != nil {
			t.Error("repeated name notice", tc)
		}
	}
}

func abbreviatedTurn(raw, form string) string {
	var out strings.Builder
	for _, block := range strings.Split(raw, "\n\n") {
		if block == "" || (form != "full" && strings.HasPrefix(block, "event: response.output_text.done")) ||
			((form == "item" || form == "terminal") && strings.HasPrefix(block, "event: response.content_part.done")) ||
			(form == "terminal" && strings.HasPrefix(block, "event: response.output_item.done")) {
			continue
		}
		out.WriteString(block + "\n\n")
	}
	return out.String()
}

func inlineFixture(t *testing.T, s *StateStore, raw string) string {
	t.Helper()
	rec := benchmarkRecord(1)
	rec.RequestedModel = "gpt-6.3-astra"
	rec.ResponseModel = ""
	rec.Transport = "http_sse"
	rec.Signal, rec.SignalValues = SignalMissing, 0
	sn := &sseLineSniffer{res: sseMetadataResult{Record: rec, LooksLikeSSE: true}}
	w := httptest.NewRecorder()
	if err := streamHTTPAlertSSE(w, iotest.OneByteReader(strings.NewReader(raw)), sn, s); err != nil {
		t.Fatal(err)
	}
	return w.Body.String()
}

func TestConversationNoticeInAbbreviatedStreams(t *testing.T) {
	const answer = "已完成。"
	for _, form := range []string{"full", "part", "item", "terminal"} {
		t.Run(form, func(t *testing.T) {
			s, _ := NewStateStore("", "", "")
			raw := abbreviatedTurn(buildSampleSSETurn(answer, false), form)
			raw = strings.ReplaceAll(raw, `"model":`, `"custom":9876543210987654321.00,"model":`)
			if first := inlineFixture(t, s, raw); first != raw {
				t.Fatal("changed first missing response")
			}
			got := inlineFixture(t, s, raw)
			if joined := strings.Join(assertMonotonicSSE(t, got), ""); joined != answer+missingFooter {
				t.Fatal(joined)
			}
			if strings.Count(got, "9876543210987654321.00") != 2 {
				t.Fatal("unrelated number was reformatted")
			}
			var itemCount, completionCount int
			for _, line := range strings.Split(got, "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				if !gjson.Valid(data) {
					t.Fatal("invalid closing frame", data)
				}
				var path string
				switch gjson.Get(data, "type").String() {
				case "response.output_item.done":
					itemCount++
					path = "item.content.0.text"
				case "response.completed":
					completionCount++
					path = "response.output.0.content.0.text"
				case "response.output_text.done":
					path = "text"
				case "response.content_part.done":
					path = "part.text"
				default:
					continue
				}
				if gjson.Get(data, path).String() != answer+missingFooter {
					t.Fatal("lost notice", data)
				}
			}
			if itemCount != 1 || completionCount != 1 {
				t.Fatal("missing or duplicate final message", itemCount, completionCount)
			}
			if third := inlineFixture(t, s, raw); third != raw {
				t.Fatal("changed repeated missing response")
			}
		})
	}
}

func TestIneligibleFinalNeverConsumesNotice(t *testing.T) {
	plain := buildSampleSSETurn("hello", false)
	for _, tc := range []struct{ name, body string }{
		{"pure_json", buildSampleSSETurn(`{\"ok\":true}`, false)},
		{"code", buildSampleSSETurn("~~~go", false)},
		{"open_fence", buildSampleSSETurn("说明\\n\x60\x60\x60go\\nfoo", false)},
		{"different_text", strings.Replace(plain, `"text":"hello"`, `"text":"not the final answer"`, 1)},
		{"different_item", strings.Replace(plain, `"item_id":"msg_1","output_index":0,"content_index":0,"text"`, `"item_id":"other","output_index":0,"content_index":0,"text"`, 1)},
		{"assistant_role", strings.ReplaceAll(plain, `"type":"message"`, `"type":"message","role":"user"`)},
		{"commentary", strings.ReplaceAll(plain, `"type":"message"`, `"type":"message","phase":"commentary"`)},
		{"later_commentary", strings.Replace(plain, `"type":"message","content":[{`, `"type":"message","phase":"commentary","content":[{`, 1)},
		{"partial", strings.ReplaceAll(plain, "response.completed", "response.incomplete")},
		{"tool", buildSampleSSETurn("", true)},
		{"no_text", "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := NewStateStore("", "", "")
			s.SetSimulation("downgraded")
			if out := inlineFixture(t, s, tc.body); out != tc.body || s.Snapshot().PendingSimulation == "" {
				t.Fatal("modified unsuitable reply or lost notice", out)
			}
			if out := inlineFixture(t, s, plain); !strings.Contains(out, "演练") || s.Snapshot().PendingSimulation != "" {
				t.Fatal("next reply did not receive the notice")
			}
		})
	}
}

func TestCurrentNoticesRoundTrip(t *testing.T) {
	for _, footer := range []string{missingFooter, mismatchFooter, recoveredFooter, simMissingFooter, simStillFooter, simRecoveredFooter} {
		text := "示例文字" + footer
		body, _ := json.Marshal(map[string]any{"input": []any{
			map[string]string{"role": "assistant", "content": text},
			map[string]string{"role": "user", "content": text},
			map[string]string{"role": "assistant", "content": text + "（这是引用）"},
		}})
		stripped, ok := StripAlertsFromRequestJSON(body)
		if !ok || gjson.GetBytes(stripped, "input.0.content").String() != "示例文字" || gjson.GetBytes(stripped, "input.1.content").String() != text || gjson.GetBytes(stripped, "input.2.content").String() != text+"（这是引用）" {
			t.Fatal("assistant or user text corrupted", string(stripped))
		}
	}
}

func FuzzClosingText(f *testing.F) {
	for _, v := range []string{"正常回复", "hello\nworld", `hello\"🌙`, "😊\\\t\"}", "  abc<>&", "说明\n~~~go\nok\n~~~"} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 32<<10 {
			return
		}
		escaped, _ := json.Marshal(text)
		var original string
		if json.Unmarshal(escaped, &original) != nil || !canAppendNotice(original) {
			return
		}
		raw := []byte(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":` + string(escaped) + `}]}]},"sequence_number":99}`)
		tail := replyTail{openID: "m", pending: []replyEvent{{raw, raw}}}
		p, ok := tail.plan()
		if !ok {
			t.Fatal("eligible text not located")
		}
		got := p.render(tail.pending, missingFooter, false)
		if len(got) != 3 || !gjson.ValidBytes(got[1].data) || !gjson.ValidBytes(got[2].data) ||
			gjson.GetBytes(got[1].data, "item.content.0.text").String() != original+missingFooter ||
			gjson.GetBytes(got[2].data, "response.output.0.content.0.text").String() != original+missingFooter ||
			!bytes.Contains(got[2].data, []byte(`"sequence_number":101`)) {
			t.Fatal("inconsistent rendered message")
		}
	})
}
