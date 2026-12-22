package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"codex-downgrade-watch/internal/observer"
)

const ServerVersion = "1.5.1"

// Server implements a minimal zero-tool MCP stdio lifecycle host so Codex
// Desktop / CLI natively launches and supervises the passive observer proxy
// WITHOUT injecting any skill or tool schemas into the LLM prompt (0.000 token overhead).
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

func (s *Server) SetStore(st *observer.StateStore) {
	s.storeMu.Lock()
	s.store = st
	s.storeMu.Unlock()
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
				"capabilities":    map[string]any{},
				"serverInfo": map[string]any{
					"name":    "codex-downgrade-watch",
					"version": ServerVersion,
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		// Pure code passive detector: expose 0 model tools so zero prompt tokens are consumed.
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": []any{}}}
	case "resources/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": []any{}}}
	case "prompts/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"prompts": []any{}}}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}
