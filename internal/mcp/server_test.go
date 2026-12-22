package mcp

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"codex-downgrade-watch/internal/observer"
)

func TestMCPServer_ZeroToolPureCodeLifecycleHost(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, err := observer.NewStateStore(statePath, "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"prompts/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`,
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
	if !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("expected negotiated protocolVersion, got: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"tools":[]`) {
		t.Fatalf("expected 0 model tools (pure code, zero prompt token overhead), got: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"resources":[]`) || !strings.Contains(lines[3], `"prompts":[]`) {
		t.Fatalf("unexpected resources/prompts responses:\n%s\n%s", lines[2], lines[3])
	}
}
