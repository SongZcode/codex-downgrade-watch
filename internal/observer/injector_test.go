package observer

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

func buildSampleSSETurn(text string, includeToolOnly bool) string {
	if includeToolOnly {
		return strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_tool","model":"gpt-6.3-astra"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_1","type":"function_call","name":"exec_command"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_tool","model":"gpt-6.3-astra","output":[{"id":"fc_1","type":"function_call"}],"usage":{"output_tokens":15,"output_tokens_details":{"reasoning_tokens":0}}}}`,
			``,
			``,
		}, "\n")
	}
	return strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","model":"gpt-6.3-astra"}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","content":[]}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"` + text + `"}`,
		``,
		`event: response.output_text.done`,
		`data: {"type":"response.output_text.done","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"text":"` + text + `"}`,
		``,
		`event: response.content_part.done`,
		`data: {"type":"response.content_part.done","sequence_number":4,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"` + text + `"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"` + text + `"}]}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_1","model":"gpt-6.3-astra","output":[{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"` + text + `"}]}],"usage":{"output_tokens":40,"output_tokens_details":{"reasoning_tokens":10}}}}`,
		``,
		``,
	}, "\n")
}

func assertMonotonicSSE(t *testing.T, rawSSE string) []string {
	t.Helper()
	lastSeq := -1
	var deltas []string
	for _, line := range strings.Split(rawSSE, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if seq := gjson.Get(payload, "sequence_number"); seq.Exists() {
			n := int(seq.Int())
			if n <= lastSeq {
				t.Fatalf("non-monotonic sequence_number %d after %d in:\n%s", n, lastSeq, rawSSE)
			}
			lastSeq = n
		}
		if gjson.Get(payload, "type").String() == "response.output_text.delta" {
			deltas = append(deltas, gjson.Get(payload, "delta").String())
		}
	}
	return deltas
}

func TestInlineAlert_HTTPFullLifecycle_DowngradeDeferSpamThrottleAndRecover(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := t0

	var emitSafety atomic.Bool
	var toolOnly atomic.Bool
	emitSafety.Store(true)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if emitSafety.Load() {
			w.Header().Set(HeaderSafetyBufferingEnabled, "true")
			w.Header().Set(HeaderSafetyBufferingFasterModel, "gpt-6-luna")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, buildSampleSSETurn("Hello world", toolOnly.Load()))
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "inline_http.json"), "127.0.0.1:0", upstream.URL+"/v1")
	store.nowFn = func() time.Time { return now }
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	call := func() string {
		resp, err := http.Post(front.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true}`))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return string(raw)
	}

	// 1. Normal turn -> ZERO modification
	rawNormal := call()
	if strings.Contains(rawNormal, "降智") || strings.Contains(rawNormal, "恢复") {
		t.Fatalf("normal turn must stay 100%% untouched: %s", rawNormal)
	}

	// 2. Downgrade miss #1 (suspect) -> silent (no premature alarm)
	emitSafety.Store(false)
	now = now.Add(time.Minute)
	rawMiss1 := call()
	if strings.Contains(rawMiss1, "降智警报") {
		t.Fatalf("1st miss should not alarm yet: %s", rawMiss1)
	}

	// 3. Downgrade miss #2 on a TOOL-CALL-ONLY step -> must NOT inject into tool turn!
	toolOnly.Store(true)
	now = now.Add(time.Minute)
	rawTool := call()
	if strings.Contains(rawTool, "降智警报") {
		t.Fatalf("must not inject alert into tool-call-only turn: %s", rawTool)
	}

	// 4. Final text reply right after tool call -> STILL alerts because LastAlertedAt was not marked yet!
	toolOnly.Store(false)
	now = now.Add(time.Minute)
	rawAlert := call()
	deltas := assertMonotonicSSE(t, rawAlert)
	joined := strings.Join(deltas, "")
	if !strings.Contains(joined, "Hello world") || !strings.Contains(joined, "【降智警报】") {
		t.Fatalf("expected inline downgrade alert appended to final text, got deltas=%q", joined)
	}
	if !strings.Contains(rawAlert, "response.completed") {
		t.Fatalf("missing response.completed")
	}

	// 5. Next downgraded reply 5 minutes later -> shows compact 1-line red footer tag (never silently misleads user)!
	now = now.Add(5 * time.Minute)
	rawSubseq := call()
	deltasSubseq := assertMonotonicSSE(t, rawSubseq)
	subseqText := strings.Join(deltasSubseq, "")
	if !strings.Contains(subseqText, "仍处于降智状态") || !strings.Contains(subseqText, "6 分钟") {
		t.Fatalf("expected compact 1-line downgraded footer tag on subsequent turn, got %q", subseqText)
	}

	// 6. 3 days later, STILL downgraded -> compact 1-line tag shows 3-day duration!
	now = now.Add(72 * time.Hour)
	rawStill := call()
	deltasStill := assertMonotonicSSE(t, rawStill)
	if !strings.Contains(strings.Join(deltasStill, ""), "仍处于降智状态") || !strings.Contains(strings.Join(deltasStill, ""), "3 天") {
		t.Fatalf("expected 3-day still-downgraded tag, got %q", strings.Join(deltasStill, ""))
	}

	// 7. 1 hour later, account RECOVERS -> injects celebration alert once!
	emitSafety.Store(true)
	now = now.Add(time.Hour)
	rawRecover := call()
	deltasRec := assertMonotonicSSE(t, rawRecover)
	if !strings.Contains(strings.Join(deltasRec, ""), "【已恢复正常】") {
		t.Fatalf("expected recovery celebration alert, got %q", strings.Join(deltasRec, ""))
	}

	// 8. Subsequent normal turn -> back to 100% silent invisible mode!
	now = now.Add(time.Minute)
	rawQuiet := call()
	if strings.Contains(rawQuiet, "恢复") || strings.Contains(rawQuiet, "降智") {
		t.Fatalf("expected silent mode after recovery, got %s", rawQuiet)
	}
}

func TestInlineAlert_WebSocketMonotonicSeqAndOneShotSimulation(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for i := 0; i < 3; i++ {
			_, reqBytes, err := conn.ReadMessage()
			if err != nil {
				return
			}
			model := gjson.GetBytes(reqBytes, "model").String()
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true","x-codex-safety-buffering-faster-model":"gpt-6-luna"}}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","sequence_number":1,"item_id":"m1","output_index":0,"content_index":0,"delta":"OK"}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.done","sequence_number":2,"item_id":"m1","output_index":0,"content_index":0,"text":"OK"}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.content_part.done","sequence_number":3,"item_id":"m1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"OK"}}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"m1","type":"message","content":[{"type":"output_text","text":"OK"}]}}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","sequence_number":5,"response":{"model":"`+model+`","output":[{"id":"m1","type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"output_tokens":10,"output_tokens_details":{"reasoning_tokens":0}}}}`))
		}
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "ws_sim.json"), "127.0.0.1:0", upstream.URL+"/backend-api/codex")
	store.SetSimulation("downgraded")

	proxy, _ := NewProxy(upstream.URL+"/backend-api/codex", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/backend-api/codex/responses"
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	readTurn := func(model string) ([]string, string) {
		_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"`+model+`"}`))
		var deltas []string
		var completedText string
		lastSeq := -1
		for {
			_, msg, err := client.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			et := gjson.GetBytes(msg, "type").String()
			if seq := gjson.GetBytes(msg, "sequence_number"); seq.Exists() {
				n := int(seq.Int())
				if n <= lastSeq {
					t.Fatalf("non-monotonic WS sequence_number %d after %d on %s", n, lastSeq, et)
				}
				lastSeq = n
			}
			if et == "response.output_text.delta" {
				deltas = append(deltas, gjson.GetBytes(msg, "delta").String())
			}
			if et == "response.completed" {
				completedText = gjson.GetBytes(msg, "response.output.0.content.0.text").String()
				break
			}
		}
		return deltas, completedText
	}

	// Turn 0: helper model codex-auto-review must NOT consume the simulation!
	d0, c0 := readTurn("codex-auto-review")
	if strings.Contains(strings.Join(d0, ""), "降智警报") || c0 != "OK" {
		t.Fatalf("helper model should not steal simulation: d0=%v c0=%q", d0, c0)
	}

	// Turn 1: real frontier model consumes one-shot simulation with monotonic sequence numbers!
	d1, c1 := readTurn("gpt-6.3-astra")
	if !strings.Contains(strings.Join(d1, ""), "【降智警报·演练】") || !strings.Contains(c1, "【降智警报·演练】") {
		t.Fatalf("expected simulated alert on frontier WS turn: d1=%v c1=%q", d1, c1)
	}

	// Turn 2: simulation auto-disarmed -> back to clean normal output!
	d2, c2 := readTurn("gpt-6.3-astra")
	if strings.Join(d2, "") != "OK" || c2 != "OK" {
		t.Fatalf("expected simulation auto-disarmed on turn 2: d2=%v c2=%q", d2, c2)
	}
	_ = bytes.NewReader(nil)
}
