package observer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

const (
	ControlPrefix      = "/__downgrade_watch/"
	maxWSMessageBytes  = 256 * 1024 * 1024
	maxModelPeekBytes  = 64 * 1024 * 1024
)

// Proxy is a transparent, zero-extra-token passive HTTP SSE & WebSocket observer.
type Proxy struct {
	upstream   *url.URL
	store      *StateStore
	httpClient *http.Client
	wsDialer   *websocket.Dialer
	upgrader   websocket.Upgrader
}

func NewProxy(upstreamRaw string, store *StateStore) (*Proxy, error) {
	u, err := url.Parse(strings.TrimSpace(upstreamRaw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid upstream URL %q", upstreamRaw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	proxyFn := resolveProxyFunc()
	transport := &http.Transport{
		Proxy: proxyFn,
		DialContext: (&net.Dialer{
			Timeout:   25 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		DisableCompression:    true, // preserve upstream Content-Encoding transparently
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &Proxy{
		upstream: u,
		store:    store,
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		wsDialer: &websocket.Dialer{
			Proxy:             proxyFn,
			HandshakeTimeout:  25 * time.Second,
			EnableCompression: false,
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  65536,
			WriteBufferSize: 65536,
			CheckOrigin:     func(*http.Request) bool { return true },
		},
	}, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, ControlPrefix) {
		p.handleControl(w, r)
		return
	}
	if isWebSocketUpgrade(r) {
		p.handleWebSocket(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *Proxy) handleControl(w http.ResponseWriter, r *http.Request) {
	sub := strings.TrimPrefix(r.URL.Path, ControlPrefix)
	switch sub {
	case "health":
		snap := p.store.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"upstream":        p.upstream.String(),
			"overall_verdict": snap.OverallVerdict,
			"frontier_turns":  snap.FrontierTurns,
			"updated_at":      snap.UpdatedAt,
		})
	case "clear":
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		snap := p.store.Clear()
		writeJSON(w, http.StatusOK, snap)
	case "status", "":
		snap := p.store.Snapshot()
		wantsHTML := strings.Contains(r.Header.Get("Accept"), "text/html") && r.URL.Query().Get("format") != "json"
		if wantsHTML {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, renderStatusHTML(snap))
			return
		}
		writeJSON(w, http.StatusOK, snap)
	default:
		http.NotFound(w, r)
	}
}

func (p *Proxy) buildTargetURL(incoming *url.URL, forWS bool) *url.URL {
	target := *p.upstream
	if forWS {
		if strings.EqualFold(target.Scheme, "https") {
			target.Scheme = "wss"
		} else if strings.EqualFold(target.Scheme, "http") {
			target.Scheme = "ws"
		}
	}
	basePath := strings.TrimRight(target.Path, "/")
	inPath := incoming.Path
	if basePath != "" && (inPath == basePath || strings.HasPrefix(inPath, basePath+"/")) {
		target.Path = inPath
	} else {
		if !strings.HasPrefix(inPath, "/") {
			inPath = "/" + inPath
		}
		target.Path = basePath + inPath
	}
	target.RawQuery = incoming.RawQuery
	return &target
}

func isResponsesTurnPath(path string) bool {
	p := strings.TrimRight(strings.ToLower(strings.TrimSpace(path)), "/")
	return strings.HasSuffix(p, "/responses")
}

func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	targetURL := p.buildTargetURL(r.URL, false)
	observeTurn := r.Method == http.MethodPost && isResponsesTurnPath(targetURL.Path)

	var bodyReader io.Reader = r.Body
	var requestedModel string
	var contentLen int64 = r.ContentLength
	if observeTurn && r.Body != nil {
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxModelPeekBytes))
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		requestedModel = strings.TrimSpace(gjson.GetBytes(rawBody, "model").String())
		bodyReader = bytes.NewReader(rawBody)
		contentLen = int64(len(rawBody))
	}

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), bodyReader)
	if err != nil {
		http.Error(w, fmt.Sprintf("build upstream request: %v", err), http.StatusBadGateway)
		return
	}
	outReq.Host = targetURL.Host
	outReq.ContentLength = contentLen
	copyHeaders(outReq.Header, r.Header, hopByHopHTTPHeaders)

	resp, err := p.httpClient.Do(outReq)
	if err != nil {
		http.Error(w, fmt.Sprintf("upstream error: %v", err), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header, hopByHopHTTPHeaders)
	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	var sniffBuf bytes.Buffer
	shouldSniff := observeTurn && resp.StatusCode >= 200 && resp.StatusCode < 300

	buf := make([]byte, 32*1024)
	var totalWritten int64
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, writeErr := w.Write(chunk); writeErr != nil {
				return
			}
			totalWritten += int64(n)
			if shouldSniff && sniffBuf.Len() < 2*1024*1024 {
				sniffBuf.Write(chunk)
			}
			if resp.ContentLength > 0 && totalWritten >= resp.ContentLength {
				break
			}
			if canFlush && isSSE {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}

	if !shouldSniff {
		return
	}

	rec := TurnRecord{
		Timestamp:              time.Now().UTC().Format(time.RFC3339),
		Transport:              "http_json",
		Upstream:               p.upstream.Host,
		Path:                   targetURL.Path,
		RequestedModel:         requestedModel,
		MetadataObserved:       true,
		SafetyBufferingEnabled: strings.EqualFold(strings.TrimSpace(resp.Header.Get(HeaderSafetyBufferingEnabled)), "true"),
		FasterModel:            strings.TrimSpace(resp.Header.Get(HeaderSafetyBufferingFasterModel)),
		PlanType:               strings.TrimSpace(resp.Header.Get(HeaderPlanType)),
		Quota5hPercent:         strings.TrimSpace(resp.Header.Get(HeaderPrimaryUsedPercent)),
		Quota7dPercent:         strings.TrimSpace(resp.Header.Get(HeaderSecondaryUsedPercent)),
		HTTPStatus:             resp.StatusCode,
	}
	if isSSE {
		rec.Transport = "http_sse"
	}

	rawResp := sniffBuf.Bytes()
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		if gz, gzErr := gzip.NewReader(bytes.NewReader(rawResp)); gzErr == nil {
			if dec, decErr := io.ReadAll(io.LimitReader(gz, 4*1024*1024)); decErr == nil {
				rawResp = dec
			}
			_ = gz.Close()
		}
	}
	looksLikeSSE := isSSE || bytes.Contains(rawResp, []byte("event: response.")) || bytes.Contains(rawResp, []byte("data: {\"type\":\"response."))
	if looksLikeSSE {
		rec.Transport = "http_sse"
		parseSSECompletedMetadata(rawResp, &rec)
	} else {
		parseJSONResponseMetadata(rawResp, &rec)
	}
	p.store.Record(rec)
}

func (p *Proxy) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	targetURL := p.buildTargetURL(r.URL, true)

	upHeaders := http.Header{}
	copyHeaders(upHeaders, r.Header, hopByHopWSHeaders)
	upHeaders.Set("Host", targetURL.Host)

	upConn, upResp, err := p.wsDialer.DialContext(r.Context(), targetURL.String(), upHeaders)
	if err != nil {
		status := http.StatusBadGateway
		if upResp != nil {
			status = upResp.StatusCode
			copyHeaders(w.Header(), upResp.Header, hopByHopHTTPHeaders)
		}
		http.Error(w, fmt.Sprintf("upstream websocket dial failed: %v", err), status)
		return
	}
	defer upConn.Close()
	upConn.SetReadLimit(maxWSMessageBytes)

	respHeaders := http.Header{}
	if upResp != nil {
		if proto := upResp.Header.Get("Sec-WebSocket-Protocol"); proto != "" {
			respHeaders.Set("Sec-WebSocket-Protocol", proto)
		}
		for _, k := range []string{"X-Request-Id", "X-Oai-Request-Id", "X-Models-Etag", "X-Codex-Turn-State"} {
			if v := upResp.Header.Get(k); v != "" {
				respHeaders.Set(k, v)
			}
		}
	}
	clientConn, err := p.upgrader.Upgrade(w, r, respHeaders)
	if err != nil {
		return
	}
	defer clientConn.Close()
	clientConn.SetReadLimit(maxWSMessageBytes)

	type wsTurnState struct {
		mu                     sync.Mutex
		sessionModel           string
		requestedModel         string
		responseModel          string
		metadataObserved       bool
		safetyBufferingEnabled bool
		fasterModel            string
		planType               string
		quota5h                string
		quota7d                string
	}
	turn := &wsTurnState{}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)

	// Client -> Upstream
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			msgType, payload, readErr := clientConn.ReadMessage()
			if readErr != nil {
				_ = upConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(2*time.Second))
				return
			}
			if msgType == websocket.TextMessage && len(payload) > 0 {
				et := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
				switch et {
				case "session.update":
					if m := strings.TrimSpace(gjson.GetBytes(payload, "session.model").String()); m != "" {
						turn.mu.Lock()
						turn.sessionModel = m
						turn.mu.Unlock()
					}
				case "response.create":
					m := strings.TrimSpace(gjson.GetBytes(payload, "model").String())
					turn.mu.Lock()
					if m != "" {
						turn.requestedModel = m
					} else if turn.sessionModel != "" {
						turn.requestedModel = turn.sessionModel
					}
					turn.mu.Unlock()
				}
			}
			if writeErr := upConn.WriteMessage(msgType, payload); writeErr != nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
		}
	}()

	// Upstream -> Client
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			msgType, payload, readErr := upConn.ReadMessage()
			if readErr != nil {
				_ = clientConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(2*time.Second))
				return
			}
			if msgType == websocket.TextMessage && len(payload) > 0 {
				et := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
				switch et {
				case "codex.response.metadata":
					hdrs := gjson.GetBytes(payload, "headers")
					if hdrs.Exists() && hdrs.IsObject() {
						var sbVal, fmVal string
						hdrs.ForEach(func(k, v gjson.Result) bool {
							switch strings.ToLower(strings.TrimSpace(k.String())) {
							case HeaderSafetyBufferingEnabled:
								sbVal = strings.TrimSpace(v.String())
							case HeaderSafetyBufferingFasterModel:
								fmVal = strings.TrimSpace(v.String())
							}
							return true
						})
						turn.mu.Lock()
						turn.metadataObserved = true
						turn.safetyBufferingEnabled = strings.EqualFold(sbVal, "true")
						turn.fasterModel = fmVal
						turn.mu.Unlock()
					}
				case "codex.rate_limits":
					turn.mu.Lock()
					if pt := strings.TrimSpace(gjson.GetBytes(payload, "plan_type").String()); pt != "" {
						turn.planType = pt
					}
					if p5 := strings.TrimSpace(gjson.GetBytes(payload, "rate_limits.primary.used_percent").String()); p5 != "" {
						turn.quota5h = p5
					}
					if p7 := strings.TrimSpace(gjson.GetBytes(payload, "rate_limits.secondary.used_percent").String()); p7 != "" {
						turn.quota7d = p7
					}
					turn.mu.Unlock()
				case "response.created":
					if m := strings.TrimSpace(gjson.GetBytes(payload, "response.model").String()); m != "" {
						turn.mu.Lock()
						turn.responseModel = m
						turn.mu.Unlock()
					}
				case "response.completed", "response.incomplete", "response.done":
					respObj := gjson.GetBytes(payload, "response")
					turn.mu.Lock()
					rec := TurnRecord{
						Timestamp:              time.Now().UTC().Format(time.RFC3339),
						Transport:              "websocket",
						Upstream:               p.upstream.Host,
						Path:                   targetURL.Path,
						RequestedModel:         turn.requestedModel,
						ResponseModel:          firstNonEmpty(strings.TrimSpace(respObj.Get("model").String()), turn.responseModel),
						MetadataObserved:       turn.metadataObserved,
						SafetyBufferingEnabled: turn.safetyBufferingEnabled,
						FasterModel:            turn.fasterModel,
						PlanType:               turn.planType,
						Quota5hPercent:         turn.quota5h,
						Quota7dPercent:         turn.quota7d,
						OutputTokens:           int(respObj.Get("usage.output_tokens").Int()),
						ReasoningTokens:        int(respObj.Get("usage.output_tokens_details.reasoning_tokens").Int()),
						HTTPStatus:             101,
					}
					// Reset per-turn fields for next turn on same WS connection.
					turn.responseModel = ""
					turn.metadataObserved = false
					turn.safetyBufferingEnabled = false
					turn.fasterModel = ""
					turn.mu.Unlock()
					p.store.Record(rec)
				case "response.failed", "error":
					turn.mu.Lock()
					turn.responseModel = ""
					turn.metadataObserved = false
					turn.safetyBufferingEnabled = false
					turn.fasterModel = ""
					turn.mu.Unlock()
				}
			}
			if writeErr := clientConn.WriteMessage(msgType, payload); writeErr != nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
		}
	}()

	wg.Wait()
}

func parseSSECompletedMetadata(raw []byte, rec *TurnRecord) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		et := gjson.Get(payload, "type").String()
		switch et {
		case "response.created":
			if m := strings.TrimSpace(gjson.Get(payload, "response.model").String()); m != "" {
				rec.ResponseModel = m
			}
		case "response.completed", "response.incomplete", "response.done":
			resp := gjson.Get(payload, "response")
			if m := strings.TrimSpace(resp.Get("model").String()); m != "" {
				rec.ResponseModel = m
			}
			rec.OutputTokens = int(resp.Get("usage.output_tokens").Int())
			rec.ReasoningTokens = int(resp.Get("usage.output_tokens_details.reasoning_tokens").Int())
		}
	}
}

func parseJSONResponseMetadata(raw []byte, rec *TurnRecord) {
	if !gjson.ValidBytes(raw) {
		return
	}
	if m := strings.TrimSpace(gjson.GetBytes(raw, "model").String()); m != "" {
		rec.ResponseModel = m
	}
	rec.OutputTokens = int(gjson.GetBytes(raw, "usage.output_tokens").Int())
	rec.ReasoningTokens = int(gjson.GetBytes(raw, "usage.output_tokens_details.reasoning_tokens").Int())
}

var hopByHopHTTPHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailers":            true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"host":                true,
}

var hopByHopWSHeaders = map[string]bool{
	"connection":               true,
	"keep-alive":               true,
	"proxy-authenticate":       true,
	"proxy-authorization":      true,
	"te":                       true,
	"trailers":                 true,
	"transfer-encoding":        true,
	"upgrade":                  true,
	"host":                     true,
	"sec-websocket-key":        true,
	"sec-websocket-version":    true,
	"sec-websocket-extensions": true,
	"sec-websocket-accept":     true,
}

func copyHeaders(dst, src http.Header, skip map[string]bool) {
	for k, vals := range src {
		if skip[strings.ToLower(k)] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func renderStatusHTML(snap StateSnapshot) string {
	badgeColor := "#6b7280"
	badgeText := "暂无数据"
	switch snap.OverallVerdict {
	case VerdictNormal:
		badgeColor = "#059669"
		badgeText = "正常（真实旗舰大模型）"
	case VerdictSuspect:
		badgeColor = "#d97706"
		badgeText = fmt.Sprintf("疑似降智（%d/2）", snap.ConsecutiveMisses)
	case VerdictDowngraded:
		badgeColor = "#dc2626"
		badgeText = fmt.Sprintf("已确认降智（连续缺失 %d 次）", snap.ConsecutiveMisses)
	}
	var rows strings.Builder
	for i := len(snap.RecentTurns) - 1; i >= 0; i-- {
		t := snap.RecentTurns[i]
		sb := "缺失 (-)"
		if !t.MetadataObserved {
			sb = "无元数据"
		} else if t.SafetyBufferingEnabled {
			sb = "true"
		}
		rows.WriteString(fmt.Sprintf(
			"<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%d / %d</td><td><strong>%s</strong></td></tr>",
			html.EscapeString(t.Timestamp),
			html.EscapeString(t.Transport),
			html.EscapeString(firstNonEmpty(t.RequestedModel, t.ResponseModel)),
			html.EscapeString(sb),
			html.EscapeString(t.FasterModel),
			t.OutputTokens, t.ReasoningTokens,
			html.EscapeString(string(t.Verdict)),
		))
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>Codex 零消耗降智检测</title>
<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;max-width:980px;margin:28px auto;padding:0 16px;color:#111827;background:#f9fafb}
.card{background:#fff;border:1px solid #e5e7eb;border-radius:12px;padding:18px 20px;margin-bottom:16px}
.badge{display:inline-block;padding:4px 10px;border-radius:999px;color:#fff;font-weight:600;font-size:13px;background:%s}
table{width:100%%;border-collapse:collapse;font-size:13px}th,td{text-align:left;padding:8px;border-bottom:1px solid #e5e7eb}th{color:#6b7280}</style>
</head><body>
<div class="card"><h2 style="margin:0 0 8px">Codex 零消耗降智被动检测</h2>
<span class="badge">%s</span>
<p style="margin:10px 0 4px">%s</p>
<small style="color:#6b7280">上游：%s · 前沿回合：%d（正常 %d / 缺失 %d）· 更新：%s</small></div>
<div class="card"><h3 style="margin:0 0 10px">最近观测回合（0 额外 Token 消耗）</h3>
<table><thead><tr><th>时间</th><th>协议</th><th>模型</th><th>safety-buffering</th><th>faster-model</th><th>out / rsn</th><th>判定</th></tr></thead>
<tbody>%s</tbody></table></div></body></html>`,
		badgeColor, html.EscapeString(badgeText), html.EscapeString(snap.OverallSummary),
		html.EscapeString(snap.UpstreamURL), snap.FrontierTurns, snap.FrontierNormalTurns, snap.FrontierMissingTurns,
		html.EscapeString(snap.UpdatedAt), rows.String(),
	)
}
