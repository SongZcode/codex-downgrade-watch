package observer

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

// Move the test clock under the same lock used for observation, including
// reads on the HTTP and WebSocket handler goroutines.
func useTestClock(s *StateStore, now time.Time) func(time.Duration) {
	s.nowFn = func() time.Time { return now }
	return func(d time.Duration) {
		s.mu.Lock()
		defer s.mu.Unlock()
		now = now.Add(d)
	}
}

func TestWebSocketSignalOrderAndMissingFrame(t *testing.T) {
	const yes = `{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true","x-codex-safety-buffering-faster-model":"gpt-6-luna"}}`
	const other = `{"type":"response.metadata","headers":{"x-codex-turn-state":"placeholder"}}`
	const noHeaders = `{"type":"response.metadata","metadata":{"type":"example"}}`
	const arr = `{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":["true"]}}`
	const no = `{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":false}}`
	const bad = `{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"invalid"}}`
	const create = `{"type":"response.create","model":"gpt-6.3-astra","input":[]}`
	for _, cse := range []struct {
		name     string
		count    int
		metadata []string
		want     Signal
		verdict  Verdict
	}{
		{"yes_then_unrelated_headers", 49, []string{yes, other}, SignalOn, VerdictNormal},
		{"unrelated_headers_then_yes", 49, []string{other, yes}, SignalOn, VerdictNormal},
		{"yes_then_no_headers_object", 3, []string{yes, noHeaders}, SignalOn, VerdictNormal},
		{"explicit_false", 3, []string{no}, SignalOff, VerdictDisabled},
		{"unsupported_value", 3, []string{bad}, SignalInvalid, VerdictUnverifiedRelay},
		{"array_true", 3, []string{arr}, SignalOn, VerdictNormal},
		{"single_frame_missing", 5, []string{other}, SignalMissing, VerdictSignalMissing},
		{"conflicting_fields", 3, []string{yes, no}, SignalConflict, VerdictUnverifiedRelay},
		{"missing_without_headers", 3, []string{noHeaders}, SignalMissing, VerdictUnverifiedRelay},
	} {
		t.Run(cse.name, func(t *testing.T) {
			frames := append([]string{}, cse.metadata...)
			for _, line := range strings.Split(buildSampleSSETurn("ok", false), "\n") {
				if strings.HasPrefix(line, "data: ") {
					frames = append(frames, strings.TrimPrefix(line, "data: "))
				}
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upgrade := websocket.Upgrader{}
				c, err := upgrade.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				for {
					if _, _, err := c.ReadMessage(); err != nil {
						return
					}
					for _, s := range frames {
						if err := c.WriteMessage(websocket.TextMessage, []byte(s)); err != nil {
							return
						}
					}
				}
			}))
			defer up.Close()
			s, _ := NewStateStore("", "", up.URL)
			advance := useTestClock(s, time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC))
			p, _ := NewProxy(up.URL, s)
			local := httptest.NewServer(p)
			defer local.Close()
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(local.URL, "http")+"/responses", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(8 * time.Second))
			last := ""
			notices := 0
			stillNotices := 0
			for i := 0; i < cse.count; i++ {
				advance(40 * time.Second)
				if err := c.WriteMessage(websocket.TextMessage, []byte(create)); err != nil {
					t.Fatal(err)
				}
				for {
					_, buf, err := c.ReadMessage()
					if err != nil {
						t.Fatal(err)
					}
					if gjson.GetBytes(buf, "type").String() == "response.completed" {
						last = gjson.GetBytes(buf, "response.output.0.content.0.text").String()
						if strings.Contains(last, "切到小模型") {
							t.Fatal(last)
						}
						if last != "ok" {
							if strings.Contains(last, "仍处于降智状态（已持续 ") {
								stillNotices++
								if cse.verdict != VerdictSignalMissing || i < 2 {
									t.Fatalf("unexpected ongoing footer on turn %d: %s", i+1, last)
								}
							} else {
								notices++
								if i != 1 {
									t.Fatalf("unexpected notice on turn %d: %s", i+1, last)
								}
							}
						}
						break
					}
				}
			}
			snap := s.Snapshot()
			if len(snap.RecentTurns) != cse.count {
				t.Fatalf("only recorded %d/%d", len(snap.RecentTurns), cse.count)
			}
			lastRec := snap.RecentTurns[cse.count-1]
			wantLastOK := cse.verdict != VerdictSignalMissing
			if snap.OverallVerdict != cse.verdict || (wantLastOK && last != "ok") || (!wantLastOK && !strings.Contains(last, "仍处于降智状态（已持续 ")) || lastRec.Signal != cse.want || lastRec.MetadataFrames != len(cse.metadata) {
				t.Fatalf("verdict=%s, last=%q, rec=%+v", snap.OverallVerdict, last, lastRec)
			}
			if cse.verdict == VerdictSignalMissing {
				if notices != 1 || stillNotices != cse.count-2 {
					t.Fatalf("expected 1 initial notice + %d ongoing footers, got notices=%d still=%d", cse.count-2, notices, stillNotices)
				}
			} else if cse.verdict == VerdictUnverifiedRelay {
				if notices != 1 || stillNotices != 0 {
					t.Fatalf("got %d notices, %d still", notices, stillNotices)
				}
			} else if notices != 0 || stillNotices != 0 {
				t.Fatalf("unexpected notice(s): %d / %d", notices, stillNotices)
			}
			if cse.want == SignalOn && snap.FrontierNormalTurns != cse.count {
				t.Fatalf("only %d recognized", snap.FrontierNormalTurns)
			}
			if cse.verdict == VerdictSignalMissing && (snap.ConsecutiveMisses != 5 || lastRec.UnrelatedFrames != 0) {
				t.Fatal(lastRec)
			}
			if cse.count == 49 {
				if lastRec.FasterModel != "gpt-6-luna" || lastRec.SignalValues != 1 || !lastRec.TurnStateObserved ||
					(lastRec.UnrelatedFrames == 1) != (cse.metadata[0] == yes) {
					t.Fatal(lastRec)
				}
			}
			t.Logf("%d turns, signal=%s, verdict=%s, missing=%d, notices=%d", cse.count, lastRec.Signal, snap.OverallVerdict, snap.ConsecutiveMisses, notices)
		})
	}
}

func TestSignalBoundariesAndRetest(t *testing.T) {
	r := TurnRecord{RequestedModel: "gpt-6.3-astra", Upstream: "chatgpt.com", Transport: "websocket", MetadataObserved: true}
	s, _ := NewStateStore("", "", "")
	r.TurnKey = "one"
	if got := s.Record(r); got.ConsecutiveMisses != 1 || got.OverallVerdict != VerdictSuspect {
		t.Fatal(got)
	}
	r.TurnKey = "two"
	if got := s.Record(r); got.ConsecutiveMisses != 2 || got.OverallVerdict != VerdictSignalMissing {
		t.Fatal(got)
	}
	r.TurnKey = "one"
	if got := s.Record(r); got.TotalObservedTurns != 2 || got.ConsecutiveMisses != 2 {
		t.Fatal(got)
	}
	if k, _ := s.peekAlert(r); k != AlertNone {
		t.Fatalf("duplicate alert %s", k)
	}
	r.TurnKey = ""
	r.RequestedModel = "gpt-6.4"
	if got := s.Record(r); got.ConsecutiveMisses != 1 {
		t.Fatal(got)
	}
	r.Transport = "http_sse"
	if got := s.Record(r); got.ConsecutiveMisses != 1 {
		t.Fatal(got)
	}
	r.AccountKey = "another"
	if got := s.Record(r); got.ConsecutiveMisses != 1 {
		t.Fatal(got)
	}
	s.StartRetest()
	if got := s.Record(r); got.ConsecutiveMisses != 1 || got.TotalObservedTurns != 2 {
		t.Fatal(got)
	}
	r.MetadataObserved = false
	if got := s.Record(r); got.OverallVerdict != VerdictUnverifiedRelay || got.ConsecutiveMisses != 0 {
		t.Fatal(got)
	}
	r.Upstream = "relay.test"
	r.Signal = SignalOn
	s.Record(r)
	r.Signal = SignalMissing
	r.MetadataObserved, r.CodexHeadersObserved = true, true
	for i := 0; i < 3; i++ {
		if got := s.Record(r); got.OverallVerdict != VerdictUnverifiedRelay || got.ConsecutiveMisses != 0 {
			t.Fatal("previous true or quota is not proof of forwarding")
		}
	}
	r.Signal = SignalOff
	if got := s.Record(r); got.OverallVerdict != VerdictDisabled || got.ConsecutiveMisses != 0 {
		t.Fatal(got)
	}
}

func TestTeamMembersAndTurnIdentity(t *testing.T) {
	member := func(u string) string {
		return AccountFingerprint("chatgpt.com", "team", "Bearer "+makeFakeJWT(`{"sub":"`+u+`","https://api.openai.com/auth":{"chatgpt_account_id":"team"}}`))
	}
	if member("A") == member("B") || member("A") != member("A") {
		t.Fatal("Team member isolation or refresh failed")
	}
	one := inspectRequest([]byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"sensitive\"}"}}`), "")
	two := inspectRequest([]byte("{}"), `{"turn_id":"sensitive"}`)
	if one.turnKey == "" || one.turnKey != two.turnKey || strings.Contains(one.turnKey, "sensitive") {
		t.Fatal("turn fingerprint mismatch")
	}
	if normalizeHost("::1") != "::1" || normalizeHost("[::1]:1234") != "::1" {
		t.Fatal("IPv6 host parsing")
	}
}

func TestV5MigrationAndMute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	old := `{"version":5,"overall_verdict":"downgraded","pending_simulation":"still","active_account_key":"old","accounts":{"old":{"account_key":"old","last_alert_kind":"downgraded","downgrade_since":"2026-12-22T07:51:00Z","recent_turns":[{"verdict":"downgraded","frontier_model":true,"safety_buffering_enabled":false}]}}}`
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, err := NewStateStore(path, "", "")
		if err != nil {
			t.Fatal(err)
		}
		snap := s.Snapshot()
		if snap.Version != 6 || snap.OverallVerdict != VerdictNoData || snap.PendingSimulation != "" || snap.SignalMissingSince != "" || len(snap.RecentTurns) != 1 || snap.RecentTurns[0].Verdict != VerdictSkipped {
			t.Fatalf("inherited legacy classification: %+v", snap)
		}
		s.SetSimulation("still")
		if s.SetInlineAlertsEnabled(false).PendingSimulation != "" || s.SetSimulation("still").PendingSimulation != "" || s.SetInlineAlertsEnabled(true).PendingSimulation != "" {
			t.Fatal("mute queued a delayed notice")
		}
	}
}

func TestConcurrentMissingNotices(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	rec := TurnRecord{Upstream: "chatgpt.com", RequestedModel: "gpt-6.3-astra", MetadataObserved: true}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.finishReply(rec, true) }()
	}
	wg.Wait()
	n := 0
	for _, r := range s.Snapshot().RecentTurns {
		if r.AlertKind == AlertMissing {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("got %d concurrent alerts", n)
	}
}

func TestLateHeadersFailuresAndStructuredSSE(t *testing.T) {
	const req = `{"model":"gpt-6.3-astra","stream":true}`
	ok := buildSampleSSETurn("Hello", false)
	late := func(headers string) string {
		return ok[:strings.LastIndex(ok, `"model"`)] + `"headers":` + headers + `,` + ok[strings.LastIndex(ok, `"model"`):]
	}
	for _, tc := range []struct {
		name, request, body string
		count               int
		verdict             Verdict
		notice              string
	}{
		{"late_on", req, late(`{"X-Codex-Safety-Buffering-Enabled":true}`), 2, VerdictNormal, ""},
		{"late_false", req, late(`{"X-Codex-Safety-Buffering-Enabled":false}`), 2, VerdictDisabled, ""},
		{"late_model", req, late(`{"OpenAI-Model":"gpt-5.6-luna"}`), 2, VerdictModelMismatch, "【模型名称不一致】"},
		{"snapshot", req, late(`{"X-OpenAI-Model":"gpt-6.3-astra-2026-12-20"}`), 2, VerdictSignalMissing, "【信号提醒】"},
		{"eof_after_text", req, ok[:strings.Index(ok, "event: response.completed")], 1, VerdictSuspect, ""},
		{"failed", req, strings.ReplaceAll(ok, "response.completed", "response.failed"), 1, VerdictSuspect, ""},
		{"cancelled", req, strings.ReplaceAll(ok, "response.completed", "response.cancelled"), 1, VerdictSuspect, ""},
		{"incomplete", req, strings.ReplaceAll(ok, `"usage":`, `"status":"incomplete","usage":`), 1, VerdictSuspect, ""},
		{"tool", req, buildSampleSSETurn("", true), 1, VerdictSuspect, ""},
		{"commentary", req, strings.ReplaceAll(ok, `"type":"message"`, `"type":"message","phase":"commentary"`), 1, VerdictSuspect, ""},
		{"warmup", `{"model":"gpt-6.3-astra","generate":false}`, ok, 1, VerdictSuspect, ""},
		{"schema", `{"model":"gpt-6.3-astra","text":{"format":{"type":"json_schema"}}}`, ok, 2, VerdictSignalMissing, ""},
		{"json", req, buildSampleSSETurn(`{\"ok\":true}`, false), 2, VerdictSignalMissing, ""},
		{"code", req, buildSampleSSETurn("~~~go", false), 2, VerdictSignalMissing, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Codex-Turn-State", "redacted")
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			s, _ := NewStateStore("", "", "")
			p, _ := NewProxy(up.URL, s)
			s.Record(TurnRecord{Upstream: p.upstream.Host, RequestedModel: "gpt-6.3-astra", Transport: "http_sse", MetadataObserved: true, TurnStateObserved: true})
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(tc.request)))
			got := s.Snapshot()
			if got.TotalObservedTurns != tc.count || got.OverallVerdict != tc.verdict {
				t.Fatalf("unexpected response %+v", got)
			}
			if tc.notice == "" && w.Body.String() != tc.body || tc.notice != "" && !strings.Contains(w.Body.String(), tc.notice) {
				t.Fatalf("incorrect rewrite: %s", w.Body.String())
			}
		})
	}
}

func TestCompactStripsNewFooterWithoutChangingUserOrNumbers(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	s.SetSimulation("downgraded")
	_, tail := s.peekAlert(TurnRecord{Upstream: "chatgpt.com", RequestedModel: "gpt-6.3-astra"})
	if tail == "" {
		t.Fatal("no footer")
	}
	raw, _ := json.Marshal(map[string]any{"id": int64(9007199254740993), "input": []any{map[string]string{"role": "assistant", "content": "assistant" + tail}, map[string]string{"role": "user", "content": "user" + tail}}})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(b, "input.0.content").String() != "assistant" || gjson.GetBytes(b, "input.1.content").String() != "user"+tail || gjson.GetBytes(b, "id").Raw != "9007199254740993" {
			t.Errorf("damaged history %s", b)
		}
		io.WriteString(w, `{"model":"gpt-6.3-astra"}`)
	}))
	defer up.Close()
	p, _ := NewProxy(up.URL, s)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses/compact", strings.NewReader(string(raw))))
	if w.Code != 200 || s.Snapshot().TotalObservedTurns != 0 {
		t.Fatal("compact affected the detector")
	}
}

// A Responses client can disconnect immediately after the terminal event,
// before the upstream sends its gzip trailer or closes the HTTP stream.
func TestCompressedSSECommitBeforeEOF(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set(HeaderSafetyBufferingEnabled, "true")
		z := gzip.NewWriter(w)
		io.WriteString(z, buildSampleSSETurn("OK", false))
		z.Flush()
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
		z.Close()
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	front := httptest.NewServer(p)
	defer front.Close()
	defer close(release)
	client := http.Client{Timeout: 4 * time.Second}
	resp, err := client.Post(front.URL+"/responses", "application/json", strings.NewReader(`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"}}`))
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") && strings.Contains(sc.Text(), "response.completed") {
			break
		}
	}
	if sc.Err() != nil {
		t.Fatal(sc.Err())
	}
	resp.Body.Close()
	for limit := time.Now().Add(800 * time.Millisecond); time.Now().Before(limit); {
		if got := s.Snapshot(); got.TotalObservedTurns == 1 && got.RecentTurns[0].ReasoningEffort == "disabled" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("dropped a complete response: %d records", s.Snapshot().TotalObservedTurns)
}

func TestWebSocketPersistentEffortErrorsAndWarmup(t *testing.T) {
	const meta = `{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true"}}`
	const rejected = `{"type":"error","error":{"type":"invalid_request_error","message":"reasoning.effort invalid_enum_value Invalid value: 'persistent'. never-store-this"}}`
	const completed = `{"type":"response.completed","response":{"status":"completed","model":"gpt-6.3-astra","usage":{"output_tokens":5}}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 3; i++ {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			want := "disabled"
			if i == 1 {
				want = "persistent"
			}
			if gjson.GetBytes(b, "reasoning.effort").String() != want {
				t.Error("effort changed")
			}
			c.WriteMessage(websocket.TextMessage, []byte(meta))
			last := completed
			if i == 1 {
				last = rejected
			}
			c.WriteMessage(websocket.TextMessage, []byte(last))
		}
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	front := httptest.NewServer(p)
	defer front.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(front.URL, "http")+"/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i, b := range []string{
		`{"type":"response.create","model":"gpt-6.3-astra","reasoning":{"effort":"disabled"},"generate":false}`,
		`{"type":"response.create","model":"gpt-6.3-astra","reasoning":{"effort":"persistent"}}`,
		`{"type":"response.create","model":"gpt-6.3-astra","reasoning":{"effort":"disabled"}}`,
	} {
		if err := c.WriteMessage(websocket.TextMessage, []byte(b)); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 2; j++ {
			_, raw, err := c.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 && j == 1 && string(raw) != rejected {
				t.Fatal("error modified")
			}
		}
		got := s.Snapshot()
		disk, _ := json.Marshal(got)
		if (i == 1) != (got.EffortIssue != "") || strings.Contains(string(disk), "never-store-this") {
			t.Fatal("invalid diagnostic", got.EffortIssue)
		}
		if i < 2 && (got.TotalObservedTurns != 0 || got.OverallVerdict != VerdictNoData) {
			t.Fatal("failed request counted")
		}
		if i == 2 && (got.TotalObservedTurns != 1 || got.OverallVerdict != VerdictNormal || got.RecentTurns[0].ReasoningEffort != "disabled") {
			t.Fatal(got)
		}
	}
}

func TestHTTPRejectionPreservesErrorAndPreviousObservation(t *testing.T) {
	const msg = `{"error":{"code":"invalid_value","type":"invalid_request_error","param":"reasoning.effort","message":"Invalid value: 'disabled'. never-store-this"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		io.WriteString(w, msg)
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	s.Record(TurnRecord{RequestedModel: "gpt-6.3-astra", Upstream: p.upstream.Host, Signal: SignalOn})
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"}}`)))
	got := s.Snapshot()
	if w.Code != 400 || w.Body.String() != msg || got.TotalObservedTurns != 1 || got.OverallVerdict != VerdictNormal || got.ConsecutiveMisses != 0 || !strings.Contains(got.EffortIssue, "disabled") || strings.Contains(got.EffortIssue, "never-store-this") {
		t.Fatalf("bad rejection %v", got)
	}
}

func TestDirectTextPlainStreamAndPlainJSON(t *testing.T) {
	const rawJSON = `{"model":"gpt-6.3-astra","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Codex-Turn-State", "true")
		if r.Header.Get("X-Test-Mode") == "json" {
			io.WriteString(w, rawJSON)
			return
		}
		io.WriteString(w, buildSampleSSETurn("OK", false))
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	for i := 0; i < 4; i++ {
		req := httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true,"reasoning":{"effort":"disabled"}}`))
		req.Header.Set("Accept", "text/event-stream")
		if i > 1 {
			req.Header.Set("X-Test-Mode", "json")
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "【信号提醒】") != (i == 1) || (i > 1 && w.Body.String() != rawJSON) {
			t.Fatalf("incorrect text/plain handling at %d: %s", i, w.Body.String())
		}
	}
	if got := s.Snapshot(); got.TotalObservedTurns != 4 || got.ConsecutiveMisses != 2 || got.RecentTurns[3].Transport != "http_json" {
		t.Fatal(got)
	}
}

func TestWebSocketRelayHandshakeTurnStateDetectsMissingSignal(t *testing.T) {
	// Real Codex WS v2 backends (and relays like sub2api) return x-codex-turn-state
	// in the HTTP 101 WebSocket handshake response header, not necessarily inside
	// every codex.response.metadata frame.
	var sendSafety bool
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrade := websocket.Upgrader{}
		respHdr := http.Header{}
		respHdr.Set("X-Codex-Turn-State", "opaque-ws-turn-state")
		c, err := upgrade.Upgrade(w, r, respHdr)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
			mu.Lock()
			on := sendSafety
			mu.Unlock()
			meta := `{"type":"codex.response.metadata","headers":{"x-models-etag":"W/1"}}`
			if on {
				meta = `{"type":"codex.response.metadata","headers":{"x-models-etag":"W/1","x-codex-safety-buffering-enabled":"true"}}`
			}
			_ = c.WriteMessage(websocket.TextMessage, []byte(meta))
			for _, line := range strings.Split(buildSampleSSETurn("hello", false), "\n") {
				if strings.HasPrefix(line, "data: ") {
					_ = c.WriteMessage(websocket.TextMessage, []byte(strings.TrimPrefix(line, "data: ")))
				}
			}
		}
	}))
	defer up.Close()

	s, _ := NewStateStore("", "", up.URL)
	advance := useTestClock(s, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	p, _ := NewProxy(up.URL, s)
	local := httptest.NewServer(p)
	defer local.Close()

	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(local.URL, "http")+"/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(8 * time.Second))

	runTurn := func(safety bool) string {
		mu.Lock()
		sendSafety = safety
		mu.Unlock()
		advance(2 * time.Minute)
		if err := c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6.3-astra","input":[]}`)); err != nil {
			t.Fatal(err)
		}
		for {
			_, buf, err := c.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if gjson.GetBytes(buf, "type").String() == "response.completed" {
				return gjson.GetBytes(buf, "response.output.0.content.0.text").String()
			}
		}
	}

	// Turn 1: suspect (no notice yet)
	if out := runTurn(false); out != "hello" {
		t.Fatalf("turn 1 unexpected notice: %q", out)
	}
	// Turn 2: signal_missing -> initial warning
	if out := runTurn(false); !strings.Contains(out, "【信号提醒】") {
		t.Fatalf("turn 2 expected missing-signal alert, got %q (snap=%+v)", out, s.Snapshot())
	}
	// Turn 3: still missing -> compact 1-line red footer
	if out := runTurn(false); !strings.Contains(out, "仍处于降智状态（已持续 4 分钟）") {
		t.Fatalf("turn 3 expected ongoing red footer, got %q", out)
	}
	// Turn 4: recovered -> green recovery alert
	if out := runTurn(true); !strings.Contains(out, "【信号恢复】") {
		t.Fatalf("turn 4 expected recovery alert, got %q", out)
	}
}

func TestCommentaryPlusFinalAnswerAndWebSearchObserved(t *testing.T) {
	// A single Codex response often contains a commentary bubble or built-in
	// web_search_call followed by a final_answer message. We must observe the
	// turn and inject any alert ONLY onto the final_answer, never commentary.
	mixedSSE := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed"}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"msg_c","type":"message","role":"assistant","phase":"commentary","content":[]}}`,
		``,
		`event: response.output_text.done`,
		`data: {"type":"response.output_text.done","item_id":"msg_c","output_index":1,"content_index":0,"text":"checking...","sequence_number":2}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"id":"msg_f","type":"message","role":"assistant","phase":"final_answer","content":[]}}`,
		``,
		`event: response.output_text.done`,
		`data: {"type":"response.output_text.done","item_id":"msg_f","output_index":2,"content_index":0,"text":"Final answer","sequence_number":4}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","output_index":2,"item":{"id":"msg_f","type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Final answer"}]},"sequence_number":5}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":6,"response":{"status":"completed","model":"gpt-6.3-astra","output":[{"id":"ws_1","type":"web_search_call"},{"id":"msg_c","type":"message","phase":"commentary","content":[{"type":"output_text","text":"checking..."}]},{"id":"msg_f","type":"message","phase":"final_answer","content":[{"type":"output_text","text":"Final answer"}]}],"usage":{"output_tokens":20}}}`,
		``,
		``,
	}, "\n")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Codex-Turn-State", "ok")
		_, _ = io.WriteString(w, mixedSSE)
	}))
	defer up.Close()

	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	s.Record(TurnRecord{Upstream: p.upstream.Host, RequestedModel: "gpt-6.3-astra", Transport: "http_sse", MetadataObserved: true, TurnStateObserved: true})

	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true}`)))
	got := s.Snapshot()
	if got.TotalObservedTurns != 2 || got.OverallVerdict != VerdictSignalMissing {
		t.Fatalf("expected mixed commentary+final_answer turn to be observed, got %+v", got)
	}
	body := w.Body.String()
	if strings.Contains(body, `"checking...\n\n`) {
		t.Fatalf("commentary bubble must NOT receive inline alert: %s", body)
	}
	var completedData string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"response.completed"`) {
			completedData = strings.TrimPrefix(line, "data: ")
		}
	}
	if gotC := gjson.Get(completedData, "response.output.1.content.0.text").String(); gotC != "checking..." {
		t.Fatalf("commentary output altered: %q", gotC)
	}
	if gotF := gjson.Get(completedData, "response.output.2.content.0.text").String(); !strings.Contains(gotF, "Final answer\n\n> ⚠️ **【信号提醒】**") {
		t.Fatalf("final_answer must receive inline alert, got: %q", gotF)
	}
}

func TestRecoveryAlertNotSwallowedByCodeBlockTurn(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	advance := useTestClock(s, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))

	miss := TurnRecord{Upstream: "chatgpt.com", RequestedModel: "gpt-6.3-astra", Transport: "websocket", MetadataObserved: true}
	s.finishReply(miss, true)
	advance(time.Minute)
	if inj := s.finishReply(miss, true); inj == nil || inj.kind != AlertMissing {
		t.Fatalf("expected AlertMissing on 2nd miss, got %+v", inj)
	}

	// First recovered turn is a fenced code block (canNotify=false) -> must NOT swallow recovery notice.
	ok := TurnRecord{Upstream: "chatgpt.com", RequestedModel: "gpt-6.3-astra", Transport: "websocket", MetadataObserved: true, SafetyBufferingEnabled: true, Signal: SignalOn}
	advance(time.Minute)
	if inj := s.finishReply(ok, false); inj != nil {
		t.Fatalf("expected nil injector when canNotify=false")
	}

	// Next prose turn (canNotify=true) MUST deliver AlertRecovered!
	advance(time.Minute)
	inj := s.finishReply(ok, true)
	if inj == nil || inj.kind != AlertRecovered {
		t.Fatalf("expected deferred AlertRecovered on next prose turn, got %+v", inj)
	}
	// Subsequent normal turn must NOT repeat AlertRecovered.
	advance(time.Minute)
	if inj2 := s.finishReply(ok, true); inj2 != nil {
		t.Fatalf("unexpected duplicate recovery alert: %+v", inj2)
	}
}

func TestCompressedSSELateMetadataTriggersInlineAlert(t *testing.T) {
	ok := buildSampleSSETurn("Hello", false)
	lateMismatch := ok[:strings.LastIndex(ok, `"model"`)] + `"headers":{"OpenAI-Model":"gpt-5.6-luna"},` + ok[strings.LastIndex(ok, `"model"`):]

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("X-Codex-Turn-State", "ok")
		gz := gzip.NewWriter(w)
		_, _ = io.WriteString(gz, lateMismatch)
		_ = gz.Close()
	}))
	defer up.Close()

	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true}`)))
	if got := s.Snapshot(); got.OverallVerdict != VerdictModelMismatch {
		t.Fatalf("expected model_mismatch, got %+v", got)
	}
	if !strings.Contains(w.Body.String(), "【模型名称不一致】") {
		t.Fatalf("expected inline alert on compressed SSE stream, got: %s", w.Body.String())
	}
}

func TestGPT5FrontierModelsRecognizedWithoutPriorNormalTurn(t *testing.T) {
	for _, m := range []string{"gpt-5.4", "gpt-5.3-codex", "gpt-5.2-codex", "gpt-6.3-astra"} {
		if !IsFrontierSafetyBufferedModel(m) {
			t.Errorf("expected %s to be recognized as frontier model by default", m)
		}
	}
	for _, m := range []string{"gpt-5-mini", "gpt-5-nano", "gpt-5.6-luna", "gpt-5.3-codex-spark", "codex-auto-review"} {
		if IsFrontierSafetyBufferedModel(m) {
			t.Errorf("expected %s to stay excluded as non-frontier model", m)
		}
	}
}
