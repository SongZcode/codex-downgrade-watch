package mcp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"codex-downgrade-watch/internal/observer"
)

func TestMCPServer_ZeroCostStatusToolsAndNegotiation(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, err := observer.NewStateStore(statePath, "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	if err != nil {
		t.Fatal(err)
	}
	store.Record(observer.TurnRecord{
		Transport:              "websocket",
		Upstream:               "chatgpt.com",
		Path:                   "/backend-api/codex/responses",
		RequestedModel:         "gpt-6.3-astra",
		ResponseModel:          "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: false,
		OutputTokens:           66,
		ReasoningTokens:        48,
		HTTPStatus:             101,
	})
	store.Record(observer.TurnRecord{
		Transport:              "websocket",
		Upstream:               "chatgpt.com",
		Path:                   "/backend-api/codex/responses",
		RequestedModel:         "gpt-6.3-astra",
		ResponseModel:          "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: false,
		OutputTokens:           273,
		ReasoningTokens:        260,
		HTTPStatus:             101,
	})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"prompts/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"check_codex_downgrade_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_codex_recent_turns","arguments":{"limit":5}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"clear_codex_downgrade_history","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := NewServer(statePath, "", store, strings.NewReader(input), &out)
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("expected 7 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	// Verify initialize echoed client protocolVersion 2025-03-26
	if !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("expected negotiated protocolVersion, got: %s", lines[0])
	}

	// Verify resources/list advertises our MCP App UI resource, and prompts/list succeeds
	if !strings.Contains(lines[2], AppResourceURI) || !strings.Contains(lines[2], AppMIMEType) || !strings.Contains(lines[3], `"prompts":[]`) {
		t.Fatalf("unexpected resources/prompts responses:\n%s\n%s", lines[2], lines[3])
	}

	// Verify check_codex_downgrade_status response (id=5 -> index 4)
	var r5 struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[4]), &r5); err != nil {
		t.Fatal(err)
	}
	text := r5.Result.Content[0].Text
	if !strings.Contains(text, `"overall_verdict": "downgraded"`) ||
		!strings.Contains(text, `"snapshot_source": "embedded_proxy"`) ||
		!strings.Contains(text, `"extra_tokens_consumed": 0`) {
		t.Fatalf("unexpected status tool result:\n%s", text)
	}

	// Verify clear_codex_downgrade_history cleared store
	if got := store.Snapshot().OverallVerdict; got != observer.VerdictNoData {
		t.Fatalf("expected no_data after clear, got %s", got)
	}
}

func TestMCPServer_MCPAppResourceReadAndStructuredContent(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "app_state.json")
	store, _ := observer.NewStateStore(statePath, "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	store.Record(observer.TurnRecord{
		Transport:              "websocket",
		Upstream:               "chatgpt.com",
		RequestedModel:         "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: true,
	})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"ui://codex-downgrade-watch/status.html"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"check_codex_downgrade_status","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := NewServer(statePath, "http://127.0.0.1:18765/__downgrade_watch", store, strings.NewReader(input), &out)
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(lines))
	}
	if !strings.Contains(lines[0], AppResourceURI) {
		t.Fatalf("tools/list missing UI resourceUri metadata: %s", lines[0])
	}
	if !strings.Contains(lines[1], AppMIMEType) || !strings.Contains(lines[1], "ui/initialize") {
		t.Fatalf("resources/read missing MCP App HTML: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"structuredContent"`) || !strings.Contains(lines[2], `"overall_verdict":"normal"`) {
		t.Fatalf("tools/call missing structuredContent for MCP App: %s", lines[2])
	}
}

func TestMCPServer_ClearDiskFallbackWhenProxyStopped(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "offline_state.json")
	seed, _ := observer.NewStateStore(statePath, "127.0.0.1:19991", "https://chatgpt.com/backend-api/codex")
	seed.Record(observer.TurnRecord{
		Transport:              "http_sse",
		Upstream:               "chatgpt.com",
		RequestedModel:         "gpt-6.3-astra",
		MetadataObserved:       true,
		CodexHeadersObserved:   true,
		SafetyBufferingEnabled: true,
	})
	if seed.Snapshot().FrontierTurns != 1 {
		t.Fatal("expected seeded turn")
	}

	// No in-memory store, and unreachable statusURL -> must fall back to clearing statePath on disk!
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"clear_codex_downgrade_history","arguments":{}}}` + "\n"
	var out bytes.Buffer
	srv := NewServer(statePath, "http://127.0.0.1:1", nil, strings.NewReader(input), &out)
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `\"cleared\": true`) {
		t.Fatalf("expected cleared=true via disk fallback, got: %s", out.String())
	}
	reloaded, err := observer.LoadSnapshot(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.FrontierTurns != 0 || reloaded.OverallVerdict != observer.VerdictNoData {
		t.Fatalf("disk state was NOT actually cleared: %+v", reloaded)
	}
}
