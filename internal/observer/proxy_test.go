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
	"time"

	"github.com/andybalholm/brotli"
	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
)

func TestProxy_PassiveHTTPNormalAndMissing_ZeroExtraCalls(t *testing.T) {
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
		w.Header().Set("X-Codex-Turn-State", "present")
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
	t.Cleanup(func() { _ = store.Close() })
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

	// 1. Normal frontier turn with header passed through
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

	// 3. Frontier model missing header once on a relay with turn-state -> Suspect (1/2)
	sendTurn("gpt-6.3-astra")
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictSuspect || snap.ConsecutiveMisses != 1 {
		t.Fatalf("expected suspect after 1 miss: %+v", snap)
	}

	// 4. Frontier model missing header twice -> signal missing (2/2)
	sendTurn("gpt-6.3-astra")
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictSignalMissing || snap.ConsecutiveMisses != 2 {
		t.Fatalf("expected missing signal after 2 misses: %+v", snap)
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
	if apiSnap.OverallVerdict != VerdictSignalMissing {
		t.Fatalf("expected missing signal from status API, got %s", apiSnap.OverallVerdict)
	}
	if got := upstreamCalls.Load(); got != 4 {
		t.Fatalf("status check must consume 0 upstream calls, got %d", got)
	}
}

func TestProxy_UnverifiedRelayDoesNotFalseFlagDowngrade(t *testing.T) {
	// Simulates a typical third-party relay (One-API / New-API) that strips all x-codex-* headers.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"usage\":{\"output_tokens\":33,\"output_tokens_details\":{\"reasoning_tokens\":5}}}}\n\n")
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "s.json"), "127.0.0.1:0", upstream.URL+"/v1")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	for i := 0; i < 3; i++ {
		resp, err := http.Post(front.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"gpt-6.3-astra","input":"hi"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	snap := store.Snapshot()
	if snap.OverallVerdict != VerdictUnverifiedRelay {
		t.Fatalf("expected unverified_relay (no false downgrade on header-stripping relay), got %s: %+v", snap.OverallVerdict, snap)
	}
	if snap.FrontierUnverifiedTurns != 3 || snap.ConsecutiveMisses != 0 {
		t.Fatalf("unexpected unverified stats: %+v", snap)
	}
}

func TestProxy_ZstdRequestBrotliResponseAndLargeSSEStream(t *testing.T) {
	// Build a >2.5MB SSE stream with response.completed at the very end, compressed with Brotli.
	var sseBuf bytes.Buffer
	sseBuf.WriteString("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n")
	chunkData := strings.Repeat("A", 32*1024)
	for i := 0; i < 85; i++ { // ~2.7MB
		sseBuf.WriteString("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"" + chunkData + "\"}\n\n")
	}
	sseBuf.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"usage\":{\"output_tokens\":9876,\"output_tokens_details\":{\"reasoning_tokens\":4321}}}}\n\n")

	var brCompressed bytes.Buffer
	bw := brotli.NewWriter(&brCompressed)
	_, _ = bw.Write(sseBuf.Bytes())
	_ = bw.Close()

	var receivedReqBytes int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		receivedReqBytes = len(raw)
		if r.URL.Path != "/api/v1/responses" {
			t.Errorf("expected custom path /api/v1/responses, got %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "br")
		w.Header().Set(HeaderSafetyBufferingEnabled, "true")
		w.Header().Set(HeaderSafetyBufferingFasterModel, "gpt-6-luna")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(brCompressed.Bytes())
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "zstd_br.json"), "127.0.0.1:0", upstream.URL+"/api/v1")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/api/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	// Compress request body with zstd (just like Codex CLI).
	var zstdBody bytes.Buffer
	zw, _ := zstd.NewWriter(&zstdBody)
	_, _ = zw.Write([]byte(`{"model":"gpt-6.3-astra","input":"hello world","stream":true}`))
	_ = zw.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL+"/api/v1/responses", bytes.NewReader(zstdBody.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Accept-Encoding", "br, zstd, gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	gotBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if receivedReqBytes != zstdBody.Len() {
		t.Fatalf("upstream zstd body size mismatch: got %d want %d", receivedReqBytes, zstdBody.Len())
	}
	if !bytes.Equal(gotBody, brCompressed.Bytes()) || resp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("transparent brotli response body size mismatch: got %d want %d", len(gotBody), brCompressed.Len())
	}

	snap := store.Snapshot()
	if snap.OverallVerdict != VerdictNormal || len(snap.RecentTurns) != 1 {
		t.Fatalf("unexpected snap: %+v", snap)
	}
	turn := snap.RecentTurns[0]
	if turn.RequestedModel != "gpt-6.3-astra" {
		t.Fatalf("failed to extract model from zstd request: got %q", turn.RequestedModel)
	}
	if turn.OutputTokens != 9876 || turn.ReasoningTokens != 4321 {
		t.Fatalf("failed to extract trailing usage from >2.5MB brotli SSE: out=%d rsn=%d", turn.OutputTokens, turn.ReasoningTokens)
	}
}

func TestProxy_HTTP200SSEFailedSkipped(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(HeaderPlanType, "team") // Codex headers present, safety-buffering absent
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"rate_limit\"}}}\n\n")
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "fail.json"), "127.0.0.1:0", upstream.URL+"/v1")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	resp, err := http.Post(front.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"gpt-6.3-astra"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	snap := store.Snapshot()
	if snap.TotalObservedTurns != 0 || snap.OverallVerdict != VerdictNoData {
		t.Fatalf("HTTP 200 SSE response.failed must not be recorded as a downgrade miss: %+v", snap)
	}
}

func TestPeekRequestModel_DoesNotTruncateLargeBody(t *testing.T) {
	fullBody := `{"model":"gpt-6.3-astra","padding":"` + strings.Repeat("x", 1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/responses", strings.NewReader(fullBody))
	req.ContentLength = int64(len(fullBody))

	_, reader, cl, err := peekRequestModel(req, 64) // deliberately tiny peek limit
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != fullBody || cl != int64(len(fullBody)) {
		t.Fatalf("large body was truncated! got len=%d cl=%d want len=%d", len(got), cl, len(fullBody))
	}
}

func TestProxy_ControlPlaneSecurityGuards(t *testing.T) {
	store, _ := NewStateStore(filepath.Join(t.TempDir(), "sec.json"), "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy("https://chatgpt.com/backend-api/codex", store)

	// 1. DNS Rebinding host rejected
	reqRebind := httptest.NewRequest(http.MethodGet, "http://evil.example.com/__downgrade_watch/status?format=json", nil)
	rec1 := httptest.NewRecorder()
	proxy.ServeHTTP(rec1, reqRebind)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d", rec1.Code)
	}

	// 2. Cross-origin POST clear rejected
	reqCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18765/__downgrade_watch/clear", nil)
	reqCSRF.Header.Set("Origin", "https://evil.example.com")
	rec2 := httptest.NewRecorder()
	proxy.ServeHTTP(rec2, reqCSRF)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin clear, got %d", rec2.Code)
	}

	// 3. Valid loopback clear succeeds
	reqOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18765/__downgrade_watch/clear", nil)
	reqOK.Header.Set("Origin", "http://127.0.0.1:18765")
	rec3 := httptest.NewRecorder()
	proxy.ServeHTTP(rec3, reqOK)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 for loopback clear, got %d", rec3.Code)
	}
}

func TestProxy_PassiveWebSocketObservationAndCancellationReset(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// Read session.update
		_, _, _ = conn.ReadMessage()
		for turn := 0; turn < 3; turn++ {
			_, _, err := conn.ReadMessage()
			if err != nil {
				return
			}
			switch turn {
			case 0:
				// Normal frontier turn with codex.response.metadata
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true","x-codex-safety-buffering-faster-model":"gpt-6-luna"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"model":"gpt-6.3-astra","usage":{"output_tokens":42,"output_tokens_details":{"reasoning_tokens":12}}}}`))
			case 1:
				// Cancelled turn after metadata arrived — must NOT pollute turn 2!
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"codex.response.metadata","headers":{"x-codex-safety-buffering-enabled":"true"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancelled"}`))
			case 2:
				// Downgraded turn using response.metadata alias (missing safety-buffering)
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.metadata","headers":{"x-codex-turn-state":"abc"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"model":"gpt-6.3-astra","usage":{"output_tokens":120,"output_tokens_details":{"reasoning_tokens":95}}}}`))
			}
		}
	}))
	defer upstream.Close()

	statePath := filepath.Join(t.TempDir(), "ws_state.json")
	store, _ := NewStateStore(statePath, "127.0.0.1:0", upstream.URL+"/backend-api/codex")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/backend-api/codex", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/backend-api/codex/responses"
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"model":"gpt-6.3-astra"}}`))

	// Turn 0: normal
	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6.3-astra"}`))
	_, _, _ = client.ReadMessage()
	_, _, _ = client.ReadMessage()

	// Turn 1: cancelled
	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6-luna"}`))
	_, _, _ = client.ReadMessage()
	_, _, _ = client.ReadMessage()

	// Turn 2: omits model -> must fall back to sessionModel (gpt-6.3-astra), NOT turn 1's gpt-6-luna!
	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create"}`))
	_, _, _ = client.ReadMessage()
	_, _, _ = client.ReadMessage()

	snap := store.Snapshot()
	if snap.FrontierTurns != 2 || snap.FrontierNormalTurns != 1 || snap.FrontierMissingTurns != 1 {
		t.Fatalf("unexpected ws snap: %+v", snap)
	}
	if snap.OverallVerdict != VerdictSuspect {
		t.Fatalf("expected suspect after 1 normal + 1 miss, got %s", snap.OverallVerdict)
	}
	if snap.RecentTurns[1].RequestedModel != "gpt-6.3-astra" || snap.RecentTurns[1].SafetyBufferingEnabled {
		t.Fatalf("turn 2 should inherit sessionModel and be missing safety buffering: %+v", snap.RecentTurns[1])
	}
}

func TestProxy_WebSocketNon101ForwardsExactUpstreamBody(t *testing.T) {
	wantBody := `{"error":{"code":"upgrade_required","message":"use http sse"}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Test-Header", "preserved")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = io.WriteString(w, wantBody)
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "ws426.json"), "127.0.0.1:0", upstream.URL+"/v1")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/v1/responses"
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		t.Fatal("expected dial error on 426")
	}
	if resp == nil || resp.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 response, got %+v", resp)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != wantBody {
		t.Fatalf("expected exact upstream body %q, got %q", wantBody, string(body))
	}
	if resp.Header.Get("X-Test-Header") != "preserved" {
		t.Fatalf("expected header preserved, got %q", resp.Header.Get("X-Test-Header"))
	}
}

func TestProxy_WebSocketUnverifiedRelayWithoutMetadata(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, _, _ = conn.ReadMessage()
		// Relay omits codex.response.metadata entirely
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"model":"gpt-6.3-astra","usage":{"output_tokens":19,"output_tokens_details":{"reasoning_tokens":0}}}}`))
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "ws_unverified.json"), "127.0.0.1:0", upstream.URL+"/v1")
	t.Cleanup(func() { _ = store.Close() })
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/v1/responses"
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	_ = client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6.3-astra"}`))
	_, _, _ = client.ReadMessage()

	snap := store.Snapshot()
	if snap.OverallVerdict != VerdictUnverifiedRelay || snap.FrontierUnverifiedTurns != 1 {
		t.Fatalf("expected unverified_relay for WS without metadata frame, got %+v", snap)
	}
}

func TestStateStore_TTL_NoPoolInference_Stale_AndAPIKeyEndpoint(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := t0
	store, _ := NewStateStore(filepath.Join(t.TempDir(), "ttl.json"), "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	t.Cleanup(func() { _ = store.Close() })
	store.nowFn = func() time.Time { return now }

	// Miss #1 at t0
	store.Record(TurnRecord{
		Timestamp:            t0.Format(time.RFC3339),
		Transport:            "http_sse",
		Upstream:             "chatgpt.com",
		RequestedModel:       "gpt-6.3-astra",
		MetadataObserved:     true,
		CodexHeadersObserved: true,
	})
	if got := store.Snapshot().ConsecutiveMisses; got != 1 {
		t.Fatalf("expected 1 miss, got %d", got)
	}

	// Miss #2 30 hours later (> 24h TTL) -> resets chain to 1 (suspect), NOT downgraded!
	now = t0.Add(30 * time.Hour)
	store.Record(TurnRecord{
		Timestamp:            now.Format(time.RFC3339),
		Transport:            "http_sse",
		Upstream:             "chatgpt.com",
		RequestedModel:       "gpt-6.3-astra",
		MetadataObserved:     true,
		CodexHeadersObserved: true,
	})
	snap := store.Snapshot()
	if snap.OverallVerdict != VerdictSuspect || snap.ConsecutiveMisses != 1 {
		t.Fatalf("expected TTL reset to suspect (1/2), got %s (misses=%d)", snap.OverallVerdict, snap.ConsecutiveMisses)
	}

	// An alternating signal on a direct connection cannot identify a relay pool.
	now = now.Add(2 * time.Minute)
	store.Record(TurnRecord{
		Timestamp:              now.Format(time.RFC3339),
		Transport:              "http_sse",
		Upstream:               "chatgpt.com",
		RequestedModel:         "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: true,
	})
	snap = store.Snapshot()
	if snap.OverallVerdict != VerdictNormal || strings.Contains(snap.OverallSummary, "中转池") {
		t.Fatalf("unexpected pool inference: %s (%s)", snap.OverallVerdict, snap.OverallSummary)
	}

	// Advance clock by 25h -> Stale becomes true
	now = now.Add(25 * time.Hour)
	if !store.Snapshot().Stale {
		t.Fatalf("expected Stale=true after 25h")
	}

	// Verify api.openai.com returns VerdictUnsupportedEndpoint
	apiStore, _ := NewStateStore(filepath.Join(t.TempDir(), "apikey.json"), "127.0.0.1:18765", "https://api.openai.com/v1")
	t.Cleanup(func() { _ = apiStore.Close() })
	apiStore.Record(TurnRecord{
		Transport:        "http_sse",
		Upstream:         "api.openai.com",
		RequestedModel:   "gpt-6.3-astra",
		MetadataObserved: true,
	})
	if got := apiStore.Snapshot().OverallVerdict; got != VerdictUnsupportedEndpoint {
		t.Fatalf("expected unsupported_endpoint for api.openai.com, got %s", got)
	}
}

func TestStateStore_RetestDoesNotExtrapolateAcrossDays(t *testing.T) {
	day1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := day1
	store, _ := NewStateStore(filepath.Join(t.TempDir(), "recovery.json"), "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	t.Cleanup(func() { _ = store.Close() })
	store.nowFn = func() time.Time { return now }

	// Day 1: 2 misses -> start a missing-signal interval
	for i := 0; i < 2; i++ {
		now = day1.Add(time.Duration(i) * time.Minute)
		store.Record(TurnRecord{
			Timestamp:            now.Format(time.RFC3339),
			Transport:            "websocket",
			Upstream:             "chatgpt.com",
			RequestedModel:       "gpt-6.3-astra",
			MetadataObserved:     true,
			CodexHeadersObserved: true,
		})
	}
	s1 := store.Snapshot()
	if s1.OverallVerdict != VerdictSignalMissing || s1.SignalMissingSince == "" {
		t.Fatalf("expected missing-signal interval, got %+v", s1)
	}

	// Day 4 (3 days 2 hours later): user clicks "复测是否恢复"
	now = day1.Add(74 * time.Hour)
	sRetest := store.StartRetest()
	if !sRetest.Retesting || sRetest.SignalMissingSince != "" || len(sRetest.RecentTurns) != 2 || sRetest.ConsecutiveMisses != 0 {
		t.Fatalf("reset should keep history and clear evidence, got %+v", sRetest)
	}

	// One new observation cannot establish the duration of a prior gap.
	now = now.Add(time.Minute)
	sRec := store.Record(TurnRecord{
		Timestamp:              now.Format(time.RFC3339),
		Transport:              "websocket",
		Upstream:               "chatgpt.com",
		RequestedModel:         "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: true,
	})
	if sRec.OverallVerdict != VerdictNormal || sRec.RecoveredAt != "" || sRec.LastSignalMissingSince != "" || sRec.SignalMissingSince != "" || sRec.Retesting {
		t.Fatalf("expected clean recovery transition, got %+v", sRec)
	}
	if strings.Contains(sRec.OverallSummary, "已恢复正常") || strings.Contains(sRec.OverallSummary, "3 天") {
		t.Fatalf("unexpected unobserved duration, got %q", sRec.OverallSummary)
	}
}

func TestMatchesBypassList_Wildcards(t *testing.T) {
	override := "localhost;127.*;10.*;172.16.*;192.168.*;*.corp.local;<local>"
	cases := []struct {
		host string
		want bool
	}{
		{"192.168.1.50", true},
		{"10.0.0.1", true},
		{"127.0.0.1", true},
		{"api.corp.local", true},
		{"intranet", true},
		{"chatgpt.com", false},
		{"ai.example.com", false},
	}
	for _, tc := range cases {
		if got := matchesBypassList(tc.host, override, ";"); got != tc.want {
			t.Errorf("matchesBypassList(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}
