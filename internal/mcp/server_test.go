package mcp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"codex-downgrade-watch/internal/observer"
)

func TestMCPServer_ZeroCostStatusTools(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, err := observer.NewStateStore(statePath, "127.0.0.1:18765", "https://api.example.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	store.Record(observer.TurnRecord{
		Transport:              "websocket",
		Upstream:               "api.example.com",
		Path:                   "/v1/responses",
		RequestedModel:         "gpt-6.3-astra",
		ResponseModel:          "gpt-6.3-astra",
		MetadataObserved:       true,
		SafetyBufferingEnabled: false,
		OutputTokens:           66,
		ReasoningTokens:        48,
		HTTPStatus:             101,
	})
	store.Record(observer.TurnRecord{
		Transport:              "websocket",
		Upstream:               "api.example.com",
		Path:                   "/v1/responses",
		RequestedModel:         "gpt-6.3-astra",
		ResponseModel:          "gpt-6.3-astra",
		MetadataObserved:       true,
		SafetyBufferingEnabled: false,
		OutputTokens:           273,
		ReasoningTokens:        260,
		HTTPStatus:             101,
	})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"check_codex_downgrade_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_codex_recent_turns","arguments":{"limit":5}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"clear_codex_downgrade_history","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := NewServer(statePath, "", store, strings.NewReader(input), &out)
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	// Verify check_codex_downgrade_status response (id=3 -> index 2)
	var r3 struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &r3); err != nil {
		t.Fatal(err)
	}
	text := r3.Result.Content[0].Text
	if !strings.Contains(text, `"overall_verdict": "downgraded"`) || !strings.Contains(text, `"extra_tokens_consumed": 0`) {
		t.Fatalf("unexpected status tool result:\n%s", text)
	}

	// Verify clear_codex_downgrade_history cleared store
	if got := store.Snapshot().OverallVerdict; got != observer.VerdictNoData {
		t.Fatalf("expected no_data after clear, got %s", got)
	}
}
