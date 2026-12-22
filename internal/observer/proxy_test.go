package observer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
)

func TestProxy_PassiveHTTPNormalAndDowngraded_ZeroExtraCalls(t *testing.T) {
	var upstreamCalls atomic.Int32
	var emitSafetyHeader atomic.Bool
	emitSafetyHeader.Store(true)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		if emitSafetyHeader.Load() {
			w.Header().Set(HeaderSafetyBufferingEnabled, "true")
			w.Header().Set(HeaderSafetyBufferingFasterModel, "gpt-6-luna")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"usage\":{\"output_tokens\":21,\"output_tokens_details\":{\"reasoning_tokens\":0}}}}\n\n")
	}))
	defer upstream.Close()

	statePath := filepath.Join(t.TempDir(), "state.json")
	store, err := NewStateStore(statePath, "127.0.0.1:0", upstream.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewProxy(upstream.URL+"/v1", store)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(proxy)
	defer front.Close()

	sendTurn := func(model string) *http.Response {
		reqBody := `{"model":"` + model + `","input":"hi","stream":true}`
		resp, reqErr := http.Post(front.URL+"/v1/responses", "application/json", bytes.NewBufferString(reqBody))
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp
	}

	// 1. Normal frontier turn -> VerdictNormal + header passed through
	resp1 := sendTurn("gpt-6.3-astra")
	if got := resp1.Header.Get(HeaderSafetyBufferingEnabled); got != "true" {
		t.Fatalf("expected safety header passthrough, got %q", got)
	}
	snap := store.Snapshot()
	if snap.OverallVerdict != VerdictNormal || snap.FrontierNormalTurns != 1 {
		t.Fatalf("unexpected normal snap: %+v", snap)
	}

	// 2. Small luna model without header -> skipped, verdict stays Normal
	emitSafetyHeader.Store(false)
	sendTurn("gpt-6-luna")
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictNormal || snap.FrontierTurns != 1 {
		t.Fatalf("luna model should be skipped: %+v", snap)
	}

	// 3. Frontier model missing header once -> Suspect (1/2)
	sendTurn("gpt-6.3-astra")
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictSuspect || snap.ConsecutiveMisses != 1 {
		t.Fatalf("expected suspect after 1 miss: %+v", snap)
	}

	// 4. Frontier model missing header twice -> Downgraded (2/2)
	sendTurn("gpt-6.3-astra")
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictDowngraded || snap.ConsecutiveMisses != 2 {
		t.Fatalf("expected downgraded after 2 misses: %+v", snap)
	}

	// Verify ZERO extra upstream calls were made (only our 4 client calls).
	if got := upstreamCalls.Load(); got != 4 {
		t.Fatalf("expected exactly 4 upstream calls (zero extra probes), got %d", got)
	}

	// Status endpoint must also not trigger upstream calls.
	stResp, err := http.Get(front.URL + ControlPrefix + "status?format=json")
	if err != nil {
		t.Fatal(err)
	}
	defer stResp.Body.Close()
	var apiSnap StateSnapshot
	if err := json.NewDecoder(stResp.Body).Decode(&apiSnap); err != nil {
		t.Fatal(err)
	}
	if apiSnap.OverallVerdict != VerdictDowngraded {
		t.Fatalf("expected downgraded from status API, got %s", apiSnap.OverallVerdict)
	}
	if got := upstreamCalls.Load(); got != 4 {
		t.Fatalf("status check must consume 0 upstream calls, got %d", got)
	}
}

func TestProxy_PassiveWebSocketObservation(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for turn := 0; turn < 2; turn++ {
			_, _, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if turn == 0 {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true","x-codex-safety-buffering-faster-model":"gpt-6-luna"}}`))
			} else {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"codex.response.metadata","headers":{"x-models-etag":"W/\"1\""}}`))
			}
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"model":"gpt-6.3-astra","usage":{"output_tokens":42,"output_tokens_details":{"reasoning_tokens":12}}}}`))
		}
	}))
	defer upstream.Close()

	statePath := filepath.Join(t.TempDir(), "ws_state.json")
	store, _ := NewStateStore(statePath, "127.0.0.1:0", upstream.URL+"/backend-api/codex")
	proxy, _ := NewProxy(upstream.URL+"/backend-api/codex", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/backend-api/codex/responses"
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Turn 1: normal WS turn
	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6.3-astra"}`))
	_, _, _ = client.ReadMessage() // metadata
	_, _, _ = client.ReadMessage() // completed

	// Turn 2: downgraded WS turn (missing safety-buffering header)
	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6.3-astra"}`))
	_, _, _ = client.ReadMessage() // metadata
	_, _, _ = client.ReadMessage() // completed

	snap := store.Snapshot()
	if snap.FrontierTurns != 2 || snap.FrontierNormalTurns != 1 || snap.FrontierMissingTurns != 1 {
		t.Fatalf("unexpected ws snap: %+v", snap)
	}
	if snap.OverallVerdict != VerdictSuspect {
		t.Fatalf("expected suspect after 1 normal + 1 miss, got %s", snap.OverallVerdict)
	}
	if snap.RecentTurns[0].Transport != "websocket" || !snap.RecentTurns[0].SafetyBufferingEnabled {
		t.Fatalf("turn 0 unexpected: %+v", snap.RecentTurns[0])
	}
	if snap.RecentTurns[1].SafetyBufferingEnabled {
		t.Fatalf("turn 1 should show missing safety buffering: %+v", snap.RecentTurns[1])
	}
}
