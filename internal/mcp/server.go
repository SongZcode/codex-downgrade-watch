package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"codex-downgrade-watch/internal/observer"
)

const ServerVersion = "1.3.0"

// Server implements a minimal zero-runtime-dependency MCP stdio server
// (supporting both NDJSON and Content-Length framing for full Codex CLI / Desktop compatibility).
type Server struct {
	statePath  string
	statusURL  string
	storeMu    sync.RWMutex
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

// SetStore attaches or updates the live in-process StateStore (e.g. after
// automatic failover takeover when another Codex window closes).
func (s *Server) SetStore(st *observer.StateStore) {
	s.storeMu.Lock()
	s.store = st
	s.storeMu.Unlock()
}

func (s *Server) getStore() *observer.StateStore {
	s.storeMu.RLock()
	defer s.storeMu.RUnlock()
	return s.store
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
		protoVer := "2024-11-05"
		if len(req.Params) > 0 {
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
				protoVer = strings.TrimSpace(p.ProtocolVersion)
			}
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protoVer,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "codex-downgrade-watch",
					"version": ServerVersion,
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "resources/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": []map[string]any{
					{
						"uri":         AppResourceURI,
						"name":        "Codex 降智检测可视化面板",
						"description": "实时展示当前是否降智、持续天数、恢复喜报以及一键复测/独立窗口按钮",
						"mimeType":    AppMIMEType,
						"_meta": map[string]any{
							"ui": map[string]any{
								"prefersBorder": false,
							},
						},
					},
				},
			},
		}
	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params: uri required"}}
		}
		if strings.TrimSpace(params.URI) != AppResourceURI {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32002, Message: "resource not found: " + params.URI}}
		}
		snap, _ := s.loadLatestSnapshot()
		htmlDoc := RenderMCPAppHTML(snap, s.dashboardURL())
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{
					{
						"uri":      AppResourceURI,
						"mimeType": AppMIMEType,
						"text":     htmlDoc,
						"_meta": map[string]any{
							"ui": map[string]any{
								"prefersBorder": false,
							},
						},
					},
				},
			},
		}
	case "prompts/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"prompts": []any{}}}
	case "tools/list":
		uiMeta := map[string]any{
			"ui":             map[string]any{"resourceUri": AppResourceURI},
			"ui/resourceUri": AppResourceURI,
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{
					{
						"name":        "check_codex_downgrade_status",
						"title":       "检查 Codex 降智状态",
						"description": "零额外探测请求检查 Codex 当前是否被静默降智路由到小模型，并在对话中渲染可视化状态卡片。",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
						"_meta": uiMeta,
					},
					{
						"name":        "open_codex_downgrade_dashboard",
						"title":       "打开独立可视化检测窗口",
						"description": "在桌面上弹出一个干净的独立可视化看板小窗（每 5 秒自动刷新，无需切终端或记网址），同时返回最新状态。",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
						"_meta": uiMeta,
					},
					{
						"name":        "get_codex_recent_turns",
						"title":       "查看最近检测明细",
						"description": "查看最近 N 轮被动观测到的 Codex 对话元数据（模型、协议、x-codex-safety-buffering-enabled、faster-model、reasoning_tokens、判定结果），不发起任何上游调用。",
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
						"name":        "start_codex_recovery_retest",
						"title":       "复测是否恢复",
						"description": "进入“复测是否恢复”模式（保留首次降智时间以计算持续天数，清空旧对话噪音，等待用户下一句正常对话自动判断是否已恢复）。",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{},
						},
						"_meta": uiMeta,
					},
					{
						"name":        "clear_codex_downgrade_history",
						"title":       "换号清空记录",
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
		snap, source := s.loadLatestSnapshot()
		summary := map[string]any{
			"overall_verdict":            snap.OverallVerdict,
			"overall_summary":            snap.OverallSummary,
			"consecutive_misses":         snap.ConsecutiveMisses,
			"frontier_turns":             snap.FrontierTurns,
			"frontier_normal_turns":      snap.FrontierNormalTurns,
			"frontier_missing_turns":     snap.FrontierMissingTurns,
			"frontier_unverified_turns":  snap.FrontierUnverifiedTurns,
			"last_model":                 snap.LastModel,
			"last_checked_at":            snap.LastCheckedAt,
			"last_normal_at":             snap.LastNormalAt,
			"last_missing_at":            snap.LastMissingAt,
			"downgrade_since":            snap.DowngradeSince,
			"recovered_at":               snap.RecoveredAt,
			"last_downgrade_since":       snap.LastDowngradeSince,
			"retesting":                  snap.Retesting,
			"mixed_pool_warning":         snap.MixedPoolWarning,
			"stale":                      snap.Stale,
			"upstream_url":               snap.UpstreamURL,
			"listen_addr":                snap.ListenAddr,
			"updated_at":                 snap.UpdatedAt,
			"snapshot_source":            source,
			"extra_upstream_calls":       0,
			"extra_tokens_consumed":      0,
		}
		if n := len(snap.RecentTurns); n > 0 {
			summary["latest_turn"] = snap.RecentTurns[n-1]
		}
		summary["dashboard_url"] = s.dashboardURL()
		return toolStructuredResult(id, summary, snap)

	case "open_codex_downgrade_dashboard":
		snap, source := s.loadLatestSnapshot()
		dashURL := s.dashboardURL()
		opened := false
		var openErr string
		if dashURL != "" {
			if err := OpenDashboardWindow(dashURL); err != nil {
				openErr = err.Error()
			} else {
				opened = true
			}
		} else {
			openErr = "local dashboard URL unavailable"
		}
		payload := map[string]any{
			"opened":                opened,
			"dashboard_url":         dashURL,
			"overall_verdict":       snap.OverallVerdict,
			"overall_summary":       snap.OverallSummary,
			"snapshot_source":       source,
			"extra_upstream_calls":  0,
			"extra_tokens_consumed": 0,
		}
		if openErr != "" {
			payload["error"] = openErr
		}
		return toolStructuredResult(id, payload, snap)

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
		snap, _ := s.loadLatestSnapshot()
		turns := snap.RecentTurns
		if len(turns) > limit {
			turns = turns[len(turns)-limit:]
		}
		return toolJSONResult(id, map[string]any{
			"overall_verdict":       snap.OverallVerdict,
			"total_observed_turns":  snap.TotalObservedTurns,
			"returned_turns":        len(turns),
			"turns":                 turns,
			"extra_upstream_calls":  0,
			"extra_tokens_consumed": 0,
		})

	case "start_codex_recovery_retest":
		snap, ok, errMsg := s.startRetest()
		res := map[string]any{
			"retesting":             ok,
			"downgrade_since":       snap.DowngradeSince,
			"overall_summary":       snap.OverallSummary,
			"extra_upstream_calls":  0,
			"extra_tokens_consumed": 0,
		}
		if errMsg != "" {
			res["error"] = errMsg
		}
		return toolStructuredResult(id, res, snap)

	case "clear_codex_downgrade_history":
		snap, cleared, errMsg := s.clearHistory()
		res := map[string]any{
			"cleared":               cleared,
			"overall_verdict":       snap.OverallVerdict,
			"extra_upstream_calls":  0,
			"extra_tokens_consumed": 0,
		}
		if errMsg != "" {
			res["error"] = errMsg
		}
		return toolStructuredResult(id, res, snap)

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32602, Message: "unknown tool: " + name},
		}
	}
}

func (s *Server) startRetest() (observer.StateSnapshot, bool, string) {
	if st := s.getStore(); st != nil {
		return st.StartRetest(), true, ""
	}
	if s.statusURL != "" {
		retestURL := strings.TrimRight(s.statusURL, "/") + "/retest"
		client := &http.Client{Timeout: 3 * time.Second}
		if resp, err := client.Post(retestURL, "application/json", nil); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var snap observer.StateSnapshot
				if json.NewDecoder(resp.Body).Decode(&snap) == nil {
					return snap, true, ""
				}
				return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData, Retesting: true}, true, ""
			}
		}
	}
	if s.statePath != "" {
		st, err := observer.NewStateStore(s.statePath, "", "")
		if err != nil {
			return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData}, false, err.Error()
		}
		return st.StartRetest(), true, ""
	}
	return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData}, false, "no live proxy or state file available"
}

func (s *Server) clearHistory() (observer.StateSnapshot, bool, string) {
	if st := s.getStore(); st != nil {
		return st.Clear(), true, ""
	}
	if s.statusURL != "" {
		clearURL := strings.TrimRight(s.statusURL, "/") + "/clear"
		client := &http.Client{Timeout: 3 * time.Second}
		if resp, err := client.Post(clearURL, "application/json", nil); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var snap observer.StateSnapshot
				if json.NewDecoder(resp.Body).Decode(&snap) == nil {
					return snap, true, ""
				}
				return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData}, true, ""
			}
		}
	}
	if s.statePath != "" {
		st, err := observer.NewStateStore(s.statePath, "", "")
		if err != nil {
			return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData}, false, err.Error()
		}
		return st.Clear(), true, ""
	}
	return observer.StateSnapshot{OverallVerdict: observer.VerdictNoData}, false, "no live proxy or state file available"
}

func (s *Server) loadLatestSnapshot() (observer.StateSnapshot, string) {
	// Zero-latency in-process read when this MCP server owns the embedded proxy.
	if st := s.getStore(); st != nil {
		return st.Snapshot(), "embedded_proxy"
	}
	// Query live proxy status URL when another window or daemon owns the listener.
	if s.statusURL != "" {
		client := &http.Client{Timeout: 2 * time.Second}
		if resp, err := client.Get(strings.TrimRight(s.statusURL, "/") + "/status?format=json"); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var snap observer.StateSnapshot
				if json.NewDecoder(resp.Body).Decode(&snap) == nil {
					return snap, "shared_proxy"
				}
			}
		}
	}
	if s.statePath != "" {
		if snap, err := observer.LoadSnapshot(s.statePath); err == nil && snap != nil {
			return *snap, "disk_snapshot"
		}
	}
	return observer.StateSnapshot{
		OverallVerdict: observer.VerdictNoData,
		OverallSummary: "尚未观测到任何记录。",
		RecentTurns:    []observer.TurnRecord{},
	}, "empty"
}

func (s *Server) dashboardURL() string {
	if s.statusURL == "" {
		return ""
	}
	return strings.TrimRight(s.statusURL, "/") + "/status"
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

func toolStructuredResult(id json.RawMessage, payload any, structured any) rpcResponse {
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
			"structuredContent": structured,
		},
	}
}
