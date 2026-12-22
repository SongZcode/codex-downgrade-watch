package observer

import (
	"bytes"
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
	xproxy "golang.org/x/net/proxy"
)

const (
	ControlPrefix     = "/__downgrade_watch/"
	maxWSMessageBytes = 256 * 1024 * 1024
	maxModelPeekBytes = 64 * 1024 * 1024
	maxWSErrBodyBytes = 1 * 1024 * 1024
)

// Proxy is a transparent, zero-extra-token passive HTTP SSE & WebSocket observer.
type Proxy struct {
	upstream   *url.URL
	store      *StateStore
	httpClient *http.Client
	wsDialer   *websocket.Dialer
	upgrader   websocket.Upgrader
	proxyFn    func(*http.Request) (*url.URL, error)
}

func NewProxy(upstreamRaw string, store *StateStore) (*Proxy, error) {
	u, err := url.Parse(strings.TrimSpace(upstreamRaw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid upstream URL %q", upstreamRaw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	proxyFn := resolveProxyFunc()
	baseDialer := &net.Dialer{
		Timeout:   25 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 proxyFn,
		DialContext:           baseDialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		DisableCompression:    true, // preserve upstream Content-Encoding transparently
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}

	// gorilla/websocket's Proxy field supports http:// and https:// CONNECT proxies,
	// while socks5:// / socks5h:// proxies require dialing through NetDialContext.
	wsHTTPProxyFn := func(req *http.Request) (*url.URL, error) {
		pu, pErr := proxyFn(req)
		if pErr != nil || pu == nil {
			return pu, pErr
		}
		if isSOCKSScheme(pu.Scheme) {
			return nil, nil
		}
		return pu, nil
	}
	wsNetDialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		probeReq := &http.Request{URL: &url.URL{Scheme: "https", Host: addr}}
		if u.Scheme == "http" || u.Scheme == "ws" {
			probeReq.URL.Scheme = "http"
		}
		pu, pErr := proxyFn(probeReq)
		if pErr == nil && pu != nil && isSOCKSScheme(pu.Scheme) {
			d, dErr := xproxy.FromURL(pu, baseDialer)
			if dErr != nil {
				return nil, dErr
			}
			if cd, ok := d.(xproxy.ContextDialer); ok {
				return cd.DialContext(ctx, network, addr)
			}
			return d.Dial(network, addr)
		}
		return baseDialer.DialContext(ctx, network, addr)
	}

	return &Proxy{
		upstream: u,
		store:    store,
		proxyFn:  proxyFn,
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		wsDialer: &websocket.Dialer{
			Proxy:             wsHTTPProxyFn,
			NetDialContext:    wsNetDialContext,
			HandshakeTimeout:  25 * time.Second,
			EnableCompression: false,
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  65536,
			WriteBufferSize: 65536,
			CheckOrigin: func(r *http.Request) bool {
				return isAllowedLocalOrigin(r.Header.Get("Origin"))
			},
		},
	}, nil
}

func isSOCKSScheme(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "socks5", "socks5h", "socks4", "socks":
		return true
	default:
		return false
	}
}

func isLoopbackHost(host string) bool {
	h := normalizeHost(host)
	if h == "127.0.0.1" || h == "localhost" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func isAllowedLocalOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

// IsLoopbackListenAddr reports whether listenAddr binds strictly to a loopback interface.
func IsLoopbackListenAddr(listenAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil {
		return false
	}
	return isLoopbackHost(host)
}

// matchesBypassList evaluates semicolon/comma-separated bypass rules supporting
// <local>, exact host, *.domain, and wildcard globs (e.g., 192.168.*, 10.*, 127.*).
func matchesBypassList(host, raw, sep string) bool {
	var rules []string
	for _, r := range strings.Split(raw, sep) {
		if t := strings.TrimSpace(r); t != "" {
			rules = append(rules, t)
		}
	}
	return matchesBypassRules(host, rules)
}

func matchesBypassRules(host string, rules []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, rule := range rules {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "<local>" && !strings.Contains(h, ".") {
			return true
		}
		if r == h {
			return true
		}
		if strings.HasPrefix(r, "*.") && strings.HasSuffix(h, r[1:]) {
			return true
		}
		if strings.Contains(r, "*") && wildcardMatch(r, h) {
			return true
		}
	}
	return false
}

func wildcardMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(s, parts[i])
		if idx < 0 {
			return false
		}
		s = s[idx+len(parts[i]):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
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
	// Guard against DNS Rebinding attacks from arbitrary web pages.
	if !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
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
		if !isAllowedLocalOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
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

func hasAnyCodexHeader(h http.Header) bool {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-codex-") {
			return true
		}
	}
	return false
}

func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	targetURL := p.buildTargetURL(r.URL, false)
	observeTurn := r.Method == http.MethodPost && isResponsesTurnPath(targetURL.Path)

	var bodyReader io.Reader = r.Body
	var requestedModel string
	var contentLen int64 = r.ContentLength
	if observeTurn && r.Body != nil {
		var err error
		requestedModel, bodyReader, contentLen, err = peekRequestModel(r, maxModelPeekBytes)
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
	}

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), bodyReader)
	if err != nil {
		http.Error(w, fmt.Sprintf("build upstream request: %v", err), http.StatusBadGateway)
		return
	}
	outReq.Host = targetURL.Host
	outReq.ContentLength = contentLen
	copyHTTPHeaders(outReq.Header, r.Header, hopByHopHTTPHeaders)

	resp, err := p.httpClient.Do(outReq)
	if err != nil {
		http.Error(w, fmt.Sprintf("upstream error: %v", err), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHTTPHeaders(w.Header(), resp.Header, hopByHopHTTPHeaders)
	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	acceptsSSE := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
	shouldFlush := canFlush && (isSSE || (observeTurn && acceptsSSE))

	shouldSniff := observeTurn && resp.StatusCode >= 200 && resp.StatusCode < 300
	var sniffer *responseStreamSniffer
	if shouldSniff {
		sniffer = newResponseStreamSniffer(resp.Header.Get("Content-Encoding"), isSSE)
	}

	buf := make([]byte, 32*1024)
	var totalWritten int64
	var streamErr error
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, writeErr := w.Write(chunk); writeErr != nil {
				if sniffer != nil {
					_ = sniffer.Finish()
				}
				return
			}
			totalWritten += int64(n)
			if sniffer != nil {
				sniffer.WriteChunk(chunk)
			}
			if !shouldFlush && canFlush && observeTurn && (bytes.Contains(chunk, []byte("event:")) || bytes.Contains(chunk, []byte("data:"))) {
				shouldFlush = true
			}
			if resp.ContentLength > 0 && totalWritten >= resp.ContentLength {
				break
			}
			if shouldFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if readErr != io.EOF {
				streamErr = readErr
			}
			break
		}
	}

	if !shouldSniff {
		return
	}

	meta := sniffer.Finish()
	// Skip turns where the SSE/JSON body reported an application-level failure
	// (e.g. HTTP 200 followed by event: response.failed / error) or where the
	// upstream stream broke before delivering a terminal event.
	if meta.Failed || (streamErr != nil && !meta.TerminalSeen) {
		return
	}

	rec := TurnRecord{
		Timestamp:              time.Now().UTC().Format(time.RFC3339),
		Transport:              "http_json",
		Upstream:               p.upstream.Host,
		Path:                   targetURL.Path,
		RequestedModel:         requestedModel,
		ResponseModel:          meta.ResponseModel,
		MetadataObserved:       true,
		CodexHeadersObserved:   hasAnyCodexHeader(resp.Header),
		SafetyBufferingEnabled: strings.EqualFold(strings.TrimSpace(resp.Header.Get(HeaderSafetyBufferingEnabled)), "true"),
		FasterModel:            strings.TrimSpace(resp.Header.Get(HeaderSafetyBufferingFasterModel)),
		PlanType:               strings.TrimSpace(resp.Header.Get(HeaderPlanType)),
		Quota5hPercent:         strings.TrimSpace(resp.Header.Get(HeaderPrimaryUsedPercent)),
		Quota7dPercent:         strings.TrimSpace(resp.Header.Get(HeaderSecondaryUsedPercent)),
		OutputTokens:           meta.OutputTokens,
		ReasoningTokens:        meta.ReasoningTokens,
		HTTPStatus:             resp.StatusCode,
	}
	if isSSE || meta.LooksLikeSSE {
		rec.Transport = "http_sse"
	}
	p.store.Record(rec)
}

func (p *Proxy) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	targetURL := p.buildTargetURL(r.URL, true)

	upHeaders := http.Header{}
	copyHTTPHeaders(upHeaders, r.Header, hopByHopWSHeaders)
	upHeaders.Set("Host", targetURL.Host)

	upConn, upResp, err := p.wsDialer.DialContext(r.Context(), targetURL.String(), upHeaders)
	if err != nil {
		if upResp != nil {
			defer upResp.Body.Close()
			bodyBytes, _ := io.ReadAll(io.LimitReader(upResp.Body, maxWSErrBodyBytes))
			copyHTTPHeaders(w.Header(), upResp.Header, hopByHopHTTPHeaders)
			w.Header().Del("Content-Length")
			w.WriteHeader(upResp.StatusCode)
			if len(bodyBytes) > 0 {
				_, _ = w.Write(bodyBytes)
			}
			return
		}
		http.Error(w, fmt.Sprintf("upstream websocket dial failed: %v", err), http.StatusBadGateway)
		return
	}
	defer upConn.Close()
	upConn.SetReadLimit(maxWSMessageBytes)

	respHeaders := http.Header{}
	if upResp != nil {
		if upResp.Body != nil {
			_ = upResp.Body.Close()
		}
		for k, vals := range upResp.Header {
			lk := strings.ToLower(k)
			if hopByHopWSHeaders[lk] {
				continue
			}
			if lk == "sec-websocket-protocol" || lk == "set-cookie" || strings.HasPrefix(lk, "x-") {
				for _, v := range vals {
					respHeaders.Add(k, v)
				}
			}
		}
	}
	clientConn, err := p.upgrader.Upgrade(w, r, respHeaders)
	if err != nil {
		return
	}
	defer clientConn.Close()
	clientConn.SetReadLimit(maxWSMessageBytes)

	var upWriteMu, clientWriteMu sync.Mutex
	writeUp := func(msgType int, data []byte) error {
		upWriteMu.Lock()
		defer upWriteMu.Unlock()
		return upConn.WriteMessage(msgType, data)
	}
	writeClient := func(msgType int, data []byte) error {
		clientWriteMu.Lock()
		defer clientWriteMu.Unlock()
		return clientConn.WriteMessage(msgType, data)
	}
	writeUpCtrl := func(msgType int, data []byte) error {
		upWriteMu.Lock()
		defer upWriteMu.Unlock()
		return upConn.WriteControl(msgType, data, time.Now().Add(2*time.Second))
	}
	writeClientCtrl := func(msgType int, data []byte) error {
		clientWriteMu.Lock()
		defer clientWriteMu.Unlock()
		return clientConn.WriteControl(msgType, data, time.Now().Add(2*time.Second))
	}

	// Forward Ping/Pong end-to-end so keepalive health reflects true upstream liveness.
	clientConn.SetPingHandler(func(appData string) error {
		return writeUpCtrl(websocket.PingMessage, []byte(appData))
	})
	clientConn.SetPongHandler(func(appData string) error {
		return writeUpCtrl(websocket.PongMessage, []byte(appData))
	})
	upConn.SetPingHandler(func(appData string) error {
		return writeClientCtrl(websocket.PingMessage, []byte(appData))
	})
	upConn.SetPongHandler(func(appData string) error {
		return writeClientCtrl(websocket.PongMessage, []byte(appData))
	})

	type wsTurnState struct {
		mu                     sync.Mutex
		sessionModel           string
		requestedModel         string
		responseModel          string
		metadataObserved       bool
		codexHeadersObserved   bool
		safetyBufferingEnabled bool
		fasterModel            string
		planType               string
		quota5h                string
		quota7d                string
	}
	turn := &wsTurnState{}
	resetPerTurnLocked := func() {
		turn.responseModel = ""
		turn.metadataObserved = false
		turn.codexHeadersObserved = false
		turn.safetyBufferingEnabled = false
		turn.fasterModel = ""
	}

	var closeOnce sync.Once
	teardown := func() {
		closeOnce.Do(func() {
			_ = clientConn.Close()
			_ = upConn.Close()
		})
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		<-ctx.Done()
		teardown()
	}()

	var wg sync.WaitGroup
	wg.Add(2)

	// Client -> Upstream
	go func() {
		defer wg.Done()
		defer teardown()
		defer cancel()
		for {
			msgType, payload, readErr := clientConn.ReadMessage()
			if readErr != nil {
				_ = writeUpCtrl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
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
					resetPerTurnLocked()
					if m != "" {
						turn.requestedModel = m
					} else {
						turn.requestedModel = turn.sessionModel
					}
					turn.mu.Unlock()
				case "response.cancel":
					turn.mu.Lock()
					resetPerTurnLocked()
					turn.mu.Unlock()
				}
			}
			if writeErr := writeUp(msgType, payload); writeErr != nil {
				return
			}
		}
	}()

	// Upstream -> Client
	go func() {
		defer wg.Done()
		defer teardown()
		defer cancel()
		for {
			msgType, payload, readErr := upConn.ReadMessage()
			if readErr != nil {
				_ = writeClientCtrl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				return
			}
			if msgType == websocket.TextMessage && len(payload) > 0 {
				et := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
				switch et {
				case "codex.response.metadata", "response.metadata":
					hdrs := gjson.GetBytes(payload, "headers")
					if hdrs.Exists() && hdrs.IsObject() {
						var sbVal, fmVal string
						hasCodexHdr := et == "codex.response.metadata"
						hdrs.ForEach(func(k, v gjson.Result) bool {
							lk := strings.ToLower(strings.TrimSpace(k.String()))
							if strings.HasPrefix(lk, "x-codex-") {
								hasCodexHdr = true
							}
							switch lk {
							case HeaderSafetyBufferingEnabled:
								sbVal = strings.TrimSpace(v.String())
							case HeaderSafetyBufferingFasterModel:
								fmVal = strings.TrimSpace(v.String())
							}
							return true
						})
						turn.mu.Lock()
						turn.metadataObserved = true
						turn.codexHeadersObserved = hasCodexHdr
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
						CodexHeadersObserved:   turn.codexHeadersObserved,
						SafetyBufferingEnabled: turn.safetyBufferingEnabled,
						FasterModel:            turn.fasterModel,
						PlanType:               turn.planType,
						Quota5hPercent:         turn.quota5h,
						Quota7dPercent:         turn.quota7d,
						OutputTokens:           int(respObj.Get("usage.output_tokens").Int()),
						ReasoningTokens:        int(respObj.Get("usage.output_tokens_details.reasoning_tokens").Int()),
						HTTPStatus:             101,
					}
					resetPerTurnLocked()
					turn.mu.Unlock()
					p.store.Record(rec)
				case "response.failed", "response.cancelled", "response.canceled", "error":
					turn.mu.Lock()
					resetPerTurnLocked()
					turn.mu.Unlock()
				}
			}
			if writeErr := writeClient(msgType, payload); writeErr != nil {
				return
			}
		}
	}()

	wg.Wait()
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

// copyHTTPHeaders copies headers while stripping both static hop-by-hop headers
// and any header names dynamically nominated in the Connection header (RFC 7230 §6.1).
func copyHTTPHeaders(dst, src http.Header, staticSkip map[string]bool) {
	var dynamicSkip map[string]bool
	for _, connVal := range src.Values("Connection") {
		for _, tok := range strings.Split(connVal, ",") {
			if name := strings.ToLower(strings.TrimSpace(tok)); name != "" {
				if dynamicSkip == nil {
					dynamicSkip = map[string]bool{}
				}
				dynamicSkip[name] = true
			}
		}
	}
	for k, vals := range src {
		lk := strings.ToLower(k)
		if staticSkip[lk] || dynamicSkip[lk] {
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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
	case VerdictUnverifiedRelay:
		badgeColor = "#7c3aed"
		badgeText = "中转未透传 Codex 响应头（无法判定）"
	case VerdictUnsupportedEndpoint:
		badgeColor = "#2563eb"
		badgeText = "API Key 接口（不适用该信号）"
	}

	var alerts strings.Builder
	if snap.MixedPoolWarning != "" {
		alerts.WriteString(fmt.Sprintf(`<div class="alert warn">%s</div>`, html.EscapeString(snap.MixedPoolWarning)))
	}
	if snap.Stale {
		alerts.WriteString(`<div class="alert info">最近一条前沿模型观测记录距今已超过 24 小时，建议发一轮新对话以刷新实时判定。</div>`)
	}

	var rows strings.Builder
	for i := len(snap.RecentTurns) - 1; i >= 0; i-- {
		t := snap.RecentTurns[i]
		sb := "缺失 (-)"
		if !t.MetadataObserved {
			sb = "无元数据"
		} else if t.SafetyBufferingEnabled {
			sb = "true"
		} else if t.Verdict == VerdictUnverifiedRelay {
			sb = "未透传 (?)"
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
<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;max-width:1020px;margin:28px auto;padding:0 16px;color:#111827;background:#f9fafb}
.card{background:#fff;border:1px solid #e5e7eb;border-radius:12px;padding:18px 20px;margin-bottom:16px}
.row{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}
.badge{display:inline-block;padding:4px 10px;border-radius:999px;color:#fff;font-weight:600;font-size:13px;background:%s}
.btn{padding:6px 12px;border-radius:8px;border:1px solid #d1d5db;background:#fff;color:#374151;cursor:pointer;font-size:12px}
.btn:hover{background:#f3f4f6}
.alert{margin-top:10px;padding:10px 12px;border-radius:8px;font-size:13px}
.alert.warn{background:#fef3c7;border:1px solid #fcd34d;color:#92400e}
.alert.info{background:#eff6ff;border:1px solid #bfdbfe;color:#1e40af}
table{width:100%%;border-collapse:collapse;font-size:13px}th,td{text-align:left;padding:8px;border-bottom:1px solid #e5e7eb}th{color:#6b7280}</style>
</head><body>
<div class="card">
<div class="row"><h2 style="margin:0">Codex 零消耗降智被动检测</h2>
<div><button class="btn" onclick="location.reload()">刷新</button>
<button class="btn" onclick="fetch('%sclear',{method:'POST'}).then(()=>location.reload())">清空记录</button></div></div>
<div style="margin-top:10px"><span class="badge">%s</span></div>
<p style="margin:10px 0 4px">%s</p>%s
<small style="color:#6b7280">上游：%s · 前沿回合：%d（正常 %d / 缺失 %d / 未透传 %d）· 更新：%s</small></div>
<div class="card"><h3 style="margin:0 0 10px">最近观测回合（0 额外 Token 消耗）</h3>
<table><thead><tr><th>时间</th><th>协议</th><th>模型</th><th>safety-buffering</th><th>faster-model</th><th>out / rsn</th><th>判定</th></tr></thead>
<tbody>%s</tbody></table></div></body></html>`,
		badgeColor, ControlPrefix, html.EscapeString(badgeText), html.EscapeString(snap.OverallSummary), alerts.String(),
		html.EscapeString(snap.UpstreamURL), snap.FrontierTurns, snap.FrontierNormalTurns, snap.FrontierMissingTurns, snap.FrontierUnverifiedTurns,
		html.EscapeString(snap.UpdatedAt), rows.String(),
	)
}
