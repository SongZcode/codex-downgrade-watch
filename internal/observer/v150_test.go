package observer

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

func makeFakeJWT(payloadJSON string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	return hdr + "." + body + ".sig_rotated_" + base64.RawURLEncoding.EncodeToString([]byte(time.Now().String()))
}

func TestAccountFingerprint_JWTRotationAndKeyIsolation(t *testing.T) {
	jwtA1 := makeFakeJWT(`{"sub":"user_1","https://api.openai.com/auth":{"chatgpt_account_id":"ws_alpha","chatgpt_user_id":"u_alpha"},"exp":111}`)
	jwtA2 := makeFakeJWT(`{"sub":"user_1","https://api.openai.com/auth":{"chatgpt_account_id":"ws_alpha","chatgpt_user_id":"u_alpha"},"exp":999}`)
	jwtB := makeFakeJWT(`{"sub":"user_2","https://api.openai.com/auth":{"chatgpt_account_id":"ws_beta","chatgpt_user_id":"u_beta"},"exp":999}`)

	fpA1 := AccountFingerprint("chatgpt.com", "", "Bearer "+jwtA1)
	fpA2 := AccountFingerprint("chatgpt.com", "", "Bearer "+jwtA2)
	fpB := AccountFingerprint("chatgpt.com", "", "Bearer "+jwtB)
	if fpA1 != fpA2 {
		t.Fatalf("OAuth JWT refresh for same ChatGPT account must keep same fingerprint: %q vs %q", fpA1, fpA2)
	}
	if fpA1 == fpB {
		t.Fatalf("different ChatGPT accounts must have distinct fingerprints: %q", fpA1)
	}
	if strings.Contains(fpA1, "ws_alpha") || strings.Contains(fpA1, "u_alpha") {
		t.Fatalf("fingerprint must be opaque hash, not leak IDs: %q", fpA1)
	}

	k1 := AccountFingerprint("relay.example.com", "", "Bearer sk-secret-key-AAA")
	k2 := AccountFingerprint("relay.example.com", "", "Bearer sk-secret-key-BBB")
	if k1 == k2 || strings.Contains(k1, "secret") {
		t.Fatalf("distinct relay API keys must isolate cleanly without leaking raw key: %q vs %q", k1, k2)
	}
}

func TestPerAccountIsolation_NoCrossContaminationOrFalseRecovery(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := t0
	var emitSafety atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(HeaderPlanType, "team")
		if emitSafety.Load() {
			w.Header().Set(HeaderSafetyBufferingEnabled, "true")
			w.Header().Set(HeaderSafetyBufferingFasterModel, "gpt-6-luna")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, buildSampleSSETurn("reply", false))
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "acct_iso.json"), "127.0.0.1:0", upstream.URL+"/v1")
	store.nowFn = func() time.Time { return now }
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	sendAs := func(apiKey string) string {
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return string(raw)
	}

	// Account A gets confirmed downgraded (2 misses)
	emitSafety.Store(false)
	_ = sendAs("sk-account-A")
	now = now.Add(time.Minute)
	rawA2 := sendAs("sk-account-A")
	if !strings.Contains(rawA2, "【降智警报】") {
		t.Fatalf("expected Account A downgrade alert on 2nd miss, got: %s", rawA2)
	}

	// User switches to healthy Account B -> MUST NOT falsely celebrate "已恢复正常"!
	emitSafety.Store(true)
	now = now.Add(time.Minute)
	rawB1 := sendAs("sk-account-B")
	if strings.Contains(rawB1, "恢复") || strings.Contains(rawB1, "降智") {
		t.Fatalf("healthy Account B must stay 100%% silent and NOT inherit Account A downgrade: %s", rawB1)
	}
	if snap := store.Snapshot(); snap.AccountCount != 2 {
		t.Fatalf("expected 2 isolated accounts, got %d", snap.AccountCount)
	}

	// 3 days later, user switches BACK to Account A -> still downgraded, remembers 3-day duration!
	emitSafety.Store(false)
	now = now.Add(72 * time.Hour)
	rawABackStill := sendAs("sk-account-A")
	if !strings.Contains(rawABackStill, "仍处于降智状态") || !strings.Contains(rawABackStill, "3 天") {
		t.Fatalf("switching back to downgraded Account A must resume its 3-day timer, got: %s", rawABackStill)
	}

	// 1 hour later, Account A actually recovers -> celebrates with 3-day duration!
	emitSafety.Store(true)
	now = now.Add(time.Hour)
	rawARecovered := sendAs("sk-account-A")
	if !strings.Contains(rawARecovered, "【已恢复正常】") || !strings.Contains(rawARecovered, "3 天") {
		t.Fatalf("expected Account A recovery celebration with 3-day duration, got: %s", rawARecovered)
	}
}

func TestSelfLearningFrontierModel(t *testing.T) {
	store, _ := NewStateStore(filepath.Join(t.TempDir(), "learn.json"), "127.0.0.1:0", "https://chatgpt.com/backend-api/codex")

	// Future unknown model returns safety-buffering: true once -> auto-learned!
	s1 := store.Record(TurnRecord{
		Transport:              "websocket",
		Upstream:               "chatgpt.com",
		RequestedModel:         "gpt-9-supernova",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: true,
	})
	if s1.OverallVerdict != VerdictNormal || !s1.LearnedFrontierModels["gpt-9-supernova"] {
		t.Fatalf("expected gpt-9-supernova to be auto-learned as frontier model: %+v", s1)
	}

	// Next 2 misses on gpt-9-supernova must be detected as downgraded!
	store.Record(TurnRecord{
		Transport:            "websocket",
		Upstream:             "chatgpt.com",
		RequestedModel:       "gpt-9-supernova",
		MetadataObserved:     true,
		CodexHeadersObserved: true,
	})
	kind, text := store.PeekAlertForTurn(DefaultAccountKey, "gpt-9-supernova", "chatgpt.com", true, true, false)
	if kind != AlertDowngraded || !strings.Contains(text, "【降智警报】") {
		t.Fatalf("auto-learned model must trigger downgrade alert on 2nd miss: kind=%s text=%q", kind, text)
	}
}

func TestStripAlertsFromRequestJSON_HTTPZstdAndWebSocket(t *testing.T) {
	injectedAssistant := "收到，111\n\n> 🔴 *仍处于降智状态（已持续 5 分钟）*"
	userQuoted := "为什么显示这个？\n\n> 🔴 *仍处于降智状态（已持续 5 分钟）*"

	reqJSON := `{
		"type":"response.create",
		"model":"gpt-6.3-astra",
		"input":[
			{"role":"user","content":[{"type":"input_text","text":"` + strings.ReplaceAll(userQuoted, "\n", `\n`) + `"}]},
			{"role":"assistant","content":[{"type":"output_text","text":"` + strings.ReplaceAll(injectedAssistant, "\n", `\n`) + `"}]}
		]
	}`

	cleaned, modified := StripAlertsFromRequestJSON([]byte(reqJSON))
	if !modified {
		t.Fatal("expected assistant alert tail to be stripped")
	}
	gotUser := gjson.GetBytes(cleaned, "input.0.content.0.text").String()
	gotAsst := gjson.GetBytes(cleaned, "input.1.content.0.text").String()
	if gotUser != userQuoted {
		t.Fatalf("user message must NEVER be modified! got=%q want=%q", gotUser, userQuoted)
	}
	if gotAsst != "收到，111" {
		t.Fatalf("assistant alert tail must be cleanly stripped! got=%q", gotAsst)
	}

	// Also verify end-to-end HTTP zstd request stripping through Proxy!
	var upstreamGotBody string
	var upstreamGotCE string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		upstreamGotBody = string(b)
		upstreamGotCE = r.Header.Get("Content-Encoding")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(HeaderSafetyBufferingEnabled, "true")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, buildSampleSSETurn("ok", false))
	}))
	defer upstream.Close()

	store, _ := NewStateStore(filepath.Join(t.TempDir(), "strip_http.json"), "127.0.0.1:0", upstream.URL+"/v1")
	proxy, _ := NewProxy(upstream.URL+"/v1", store)
	front := httptest.NewServer(proxy)
	defer front.Close()

	var zbuf bytes.Buffer
	zw, _ := zstd.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(reqJSON))
	_ = zw.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/responses", bytes.NewReader(zbuf.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if upstreamGotCE != "" {
		t.Fatalf("expected Content-Encoding cleared after stripping zstd body, got %q", upstreamGotCE)
	}
	if gjson.Get(upstreamGotBody, "input.1.content.0.text").String() != "收到，111" {
		t.Fatalf("upstream received unstripped assistant alert tail: %s", upstreamGotBody)
	}
}

func TestSmartAlerts_Welcome_UnverifiedOnce_CommentarySkip_MuteToggle(t *testing.T) {
	// 1. Welcome once on fresh install
	stWelcome, _ := NewStateStore(filepath.Join(t.TempDir(), "welcome.json"), "127.0.0.1:0", "https://chatgpt.com/backend-api/codex")
	stWelcome.ArmWelcome()
	k1, txt1 := stWelcome.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "chatgpt.com", true, true, true)
	if k1 != AlertWelcome || !strings.Contains(txt1, "Codex 降智检测已生效") {
		t.Fatalf("expected welcome greeting on 1st normal turn: kind=%s text=%q", k1, txt1)
	}
	stWelcome.Record(TurnRecord{
		Transport: "websocket", Upstream: "chatgpt.com", RequestedModel: "gpt-6.3-astra",
		MetadataObserved: true, CodexHeadersObserved: true, SafetyBufferingEnabled: true, AlertKind: k1,
	})
	k2, _ := stWelcome.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "chatgpt.com", true, true, true)
	if k2 != AlertNone {
		t.Fatalf("2nd normal turn after welcome must be 100%% silent, got %s", k2)
	}

	// 2. Unverified relay notices ONCE on 2nd unverified turn, silent on 3rd
	stRelay, _ := NewStateStore(filepath.Join(t.TempDir(), "relay.json"), "127.0.0.1:0", "https://strip-relay.example.com/v1")
	ku1, _ := stRelay.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "strip-relay.example.com", true, false, false)
	if ku1 != AlertNone {
		t.Fatalf("1st unverified turn should stay silent, got %s", ku1)
	}
	stRelay.Record(TurnRecord{
		Transport: "http_sse", Upstream: "strip-relay.example.com", RequestedModel: "gpt-6.3-astra", MetadataObserved: true,
	})
	ku2, tu2 := stRelay.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "strip-relay.example.com", true, false, false)
	if ku2 != AlertUnverifiedRelay || !strings.Contains(tu2, "未透传检测信号") {
		t.Fatalf("2nd unverified turn should inform user once: kind=%s text=%q", ku2, tu2)
	}
	stRelay.Record(TurnRecord{
		Transport: "http_sse", Upstream: "strip-relay.example.com", RequestedModel: "gpt-6.3-astra",
		MetadataObserved: true, AlertKind: ku2,
	})
	ku3, _ := stRelay.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "strip-relay.example.com", true, false, false)
	if ku3 != AlertNone {
		t.Fatalf("3rd unverified turn must stay silent (no spam), got %s", ku3)
	}

	// 3. Commentary phase skips AlertStillDown, but final_answer gets it!
	inj := newTurnAlertInjector(AlertStillDown, "\n\n> 🔴 *仍处于降智状态（已持续 5 分钟）*")
	_, _ = inj.ProcessEvent([]byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_c","type":"message","phase":"commentary"}}`))
	efC, _ := inj.ProcessEvent([]byte(`{"type":"response.output_text.done","sequence_number":2,"item_id":"msg_c","output_index":0,"content_index":0,"text":"我先读一下文件"}`))
	if len(efC) != 0 || inj.Injected() {
		t.Fatalf("AlertStillDown must NOT spam commentary bubbles!")
	}
	_, _ = inj.ProcessEvent([]byte(`{"type":"response.output_item.added","sequence_number":3,"output_index":1,"item":{"id":"msg_f","type":"message","phase":"final_answer"}}`))
	efF, outF := inj.ProcessEvent([]byte(`{"type":"response.output_text.done","sequence_number":4,"item_id":"msg_f","output_index":1,"content_index":0,"text":"改好了"}`))
	if len(efF) != 1 || !inj.Injected() || !strings.Contains(string(outF), "仍处于降智状态") {
		t.Fatalf("final_answer must receive AlertStillDown tag! ef=%d out=%s", len(efF), string(outF))
	}

	// 4. Mute toggle endpoint /__downgrade_watch/alerts
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	_ = upgrader
	proxy, _ := NewProxy("https://chatgpt.com/backend-api/codex", stWelcome)
	reqMute := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18765/__downgrade_watch/alerts?enabled=false", nil)
	recMute := httptest.NewRecorder()
	proxy.ServeHTTP(recMute, reqMute)
	if recMute.Code != http.StatusOK || !stWelcome.Snapshot().InlineAlertsDisabled {
		t.Fatalf("alerts mute endpoint failed: code=%d disabled=%v", recMute.Code, stWelcome.Snapshot().InlineAlertsDisabled)
	}
	stWelcome.SetSimulation("downgraded")
	if kMuted, _ := stWelcome.PeekAlertForTurn(DefaultAccountKey, "gpt-6.3-astra", "chatgpt.com", true, true, true); kMuted != AlertNone {
		t.Fatalf("muted mode must suppress all inline alerts, got %s", kMuted)
	}
}
