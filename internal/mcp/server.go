package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"codex-downgrade-watch/internal/observer"
)

// Server implements a minimal zero-dependency MCP stdio server (supporting both
// NDJSON and Content-Length framing for full Codex CLI / Desktop compatibility).
type Server struct {
	statePath  string
	statusURL  string
	store      *observer.StateStore
	in         *bufio.Reader
	out        io.Writer
	useCLFrame bool
}

func NewServer(statePath, statusURL string, store *observer.StateStore, in io.Reader, out io.Writer) *Server {
	return &Server{
		statePath: statePath,
		statusURL: statusURL,
		store:     store,
		in:        bufio.NewReaderSize(in, 256*1024),
		out:       out,
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) Serve() error {
	for {
		payload, clFramed, err := s.readMessage()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if clFramed {
			s.useCLFrame = true
		}
		var req rpcRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			// JSON-RPC notification (e.g., notifications/initialized) — no reply.
			continue
		}
		resp := s.dispatch(&req)
		if err := s.writeMessage(resp); err != nil {
			return err
		}
	}
}

func (s *Server) readMessage() ([]byte, bool, error) {
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && strings.HasPrefix(trimmed, "{") {
				return []byte(trimmed), false, nil
			}
			return nil, false, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "{") {
			return []byte(trimmed), false, nil
		}
		// Content-Length framing
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			rawLen := strings.TrimSpace(trimmed[len("content-length:"):])
			n, convErr := strconv.Atoi(rawLen)
			if convErr != nil || n < 0 {
				return nil, true, fmt.Errorf("invalid Content-Length: %q", rawLen)
			}
			for {
				hdrLine, hdrErr := s.in.ReadString('\n')
				if hdrErr != nil {
					return nil, true, hdrErr
				}
				if strings.TrimSpace(hdrLine) == "" {
					break
				}
			}
			body := make([]byte, n)
			if _, readErr := io.ReadFull(s.in, body); readErr != nil {
				return nil, true, readErr
			}
			return body, true, nil
		}
	}
}

func (s *Server) writeMessage(resp rpcResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	if s.useCLFrame {
		_, err = fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n%s", len(raw), raw)
		return err
	}
	_, err = fmt.Fprintf(s.out, "%s\n", raw)
	return err
}

func (s *Server) dispatch(req *rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "codex-downgrade-watch",
					"version": "1.0.0",
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{
					{
						"name":        "check_codex_downgrade_status",
						"description": "零额外 Token 消耗检查 Codex 当前是否被静默降智路由到小模型（基于本地被动监听到的上游 x-codex-safety-buffering-enabled 响应头 / WS codex.response.metadata 帧）。",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
					{
						"name":        "get_codex_recent_turns",
						"description": "查看最近 N 轮被动观测到的 Codex 对话元数据（模型、协议、x-codex-safety-buffering-enabled、faster-model、reasoning_tokens、判定结果），零额外 Token 消耗。",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"limit": map[string]any{
									"type":        "integer",
									"description": "返回最近多少轮记录（默认 10，最大 100）",
									"default":     10,
								},
							},
						},
					},
					{
						"name":        "clear_codex_downgrade_history",
						"description": "清空本地被动观测记录（切换账号或更换中转站后用于重新开始观测）。",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
					},
				},
			},
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		return s.handleToolCall(req.ID, params.Name, params.Arguments)
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) handleToolCall(id json.RawMessage, name string, rawArgs json.RawMessage) rpcResponse {
	switch name {
	case "check_codex_downgrade_status":
		snap := s.loadLatestSnapshot()
		summary := map[string]any{
			"overall_verdict":        snap.OverallVerdict,
			"overall_summary":        snap.OverallSummary,
			"consecutive_misses":     snap.ConsecutiveMisses,
			"frontier_turns":         snap.FrontierTurns,
			"frontier_normal_turns":  snap.FrontierNormalTurns,
			"frontier_missing_turns": snap.FrontierMissingTurns,
			"last_model":             snap.LastModel,
			"last_normal_at":         snap.LastNormalAt,
			"last_missing_at":        snap.LastMissingAt,
			"upstream_url":           snap.UpstreamURL,
			"listen_addr":            snap.ListenAddr,
			"updated_at":             snap.UpdatedAt,
			"extra_tokens_consumed":  0,
		}
		if n := len(snap.RecentTurns); n > 0 {
			summary["latest_turn"] = snap.RecentTurns[n-1]
		}
		return toolJSONResult(id, summary)

	case "get_codex_recent_turns":
		limit := 10
		if len(rawArgs) > 0 {
			var a struct {
				Limit int `json:"limit"`
			}
			if json.Unmarshal(rawArgs, &a) == nil && a.Limit > 0 {
				limit = a.Limit
			}
		}
		if limit > observer.MaxRecordedTurns {
			limit = observer.MaxRecordedTurns
		}
		snap := s.loadLatestSnapshot()
		turns := snap.RecentTurns
		if len(turns) > limit {
			turns = turns[len(turns)-limit:]
		}
		return toolJSONResult(id, map[string]any{
			"overall_verdict":       snap.OverallVerdict,
			"total_observed_turns":  snap.TotalObservedTurns,
			"returned_turns":        len(turns),
			"turns":                 turns,
			"extra_tokens_consumed": 0,
		})

	case "clear_codex_downgrade_history":
		var snap observer.StateSnapshot
		if s.store != nil {
			snap = s.store.Clear()
		} else if s.statusURL != "" {
			clearURL := strings.TrimRight(s.statusURL, "/") + "/clear"
			client := &http.Client{Timeout: 3 * time.Second}
			if resp, err := client.Post(clearURL, "application/json", nil); err == nil {
				_ = json.NewDecoder(resp.Body).Decode(&snap)
				_ = resp.Body.Close()
			}
		}
		return toolJSONResult(id, map[string]any{
			"cleared":               true,
			"overall_verdict":       snap.OverallVerdict,
			"extra_tokens_consumed": 0,
		})

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32602, Message: "unknown tool: " + name},
		}
	}
}

func (s *Server) loadLatestSnapshot() observer.StateSnapshot {
	// Prefer live proxy status URL if another process owns the listener.
	if s.statusURL != "" {
		client := &http.Client{Timeout: 2 * time.Second}
		if resp, err := client.Get(strings.TrimRight(s.statusURL, "/") + "/status?format=json"); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var snap observer.StateSnapshot
				if json.NewDecoder(resp.Body).Decode(&snap) == nil {
					return snap
				}
			}
		}
	}
	if s.statePath != "" {
		if snap, err := observer.LoadSnapshot(s.statePath); err == nil && snap != nil {
			return *snap
		}
	}
	if s.store != nil {
		return s.store.Snapshot()
	}
	return observer.StateSnapshot{
		OverallVerdict: observer.VerdictNoData,
		OverallSummary: "尚未观测到任何记录。",
		RecentTurns:    []observer.TurnRecord{},
	}
}

func toolJSONResult(id json.RawMessage, payload any) rpcResponse {
	raw, _ := json.MarshalIndent(payload, "", "  ")
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{
				{
					"type": "text",
					"text": string(raw),
				},
			},
		},
	}
}
