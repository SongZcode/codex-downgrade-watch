package observer

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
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
	routeID    string
	upstream   *url.URL
	store      *StateStore
	httpClient *http.Client
	wsDialer   *websocket.Dialer
	upgrader   websocket.Upgrader
	proxyFn    func(*http.Request) (*url.URL, error)
}

// ResolveProxyFunc returns an HTTP proxy selector honoring environment variables
// first and falling back to OS system proxy settings (Windows Registry / macOS scutil).
func ResolveProxyFunc() func(*http.Request) (*url.URL, error) {
	return resolveProxyFunc()
}

// ParseUpstream validates before a URL can reach state, logs or the local
// status API. An explicit local relay may use a different port from ours.
func ParseUpstream(raw, listen string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("上游必须是无凭据、查询参数和片段的 HTTP 或 HTTPS 地址")
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return nil, fmt.Errorf("上游端口无效")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
		return nil, fmt.Errorf("上游地址不能是通配监听地址")
	}
	if listen != "" {
		host, p, e := net.SplitHostPort(listen)
		localPort, _ := strconv.ParseUint(p, 10, 16)
		if e == nil && n == localPort && (isLoopbackHost(u.Hostname()) || strings.EqualFold(host, u.Hostname())) {
			return nil, fmt.Errorf("上游不能指向插件自身的监听端口")
		}
	}
	return u, nil
}

func NewProxy(upstreamRaw string, store *StateStore) (*Proxy, error) {
	u, err := ParseUpstream(upstreamRaw, "")
	if err != nil {
		return nil, err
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
		MaxIdleConnsPerHost:   16,
		ReadBufferSize:        32 << 10,
		WriteBufferSize:       16 << 10,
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
	accountKey := AccountFingerprint(p.upstream.Host, r.Header.Get("ChatGPT-Account-Id"), r.Header.Get("Authorization"))

	var bodyReader io.Reader = r.Body
	var info requestInfo
	var contentLen int64 = r.ContentLength
	var bodyStripped bool
	if r.Method == http.MethodPost && r.Body != nil && (observeTurn || strings.HasSuffix(strings.TrimRight(targetURL.Path, "/"), "/responses/compact")) {
		var err error
		info, bodyReader, contentLen, bodyStripped, err = inspectAndSanitizeRequest(r, maxModelPeekBytes)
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
	if bodyStripped {
		outReq.Header.Del("Content-Encoding")
	}

	resp, err := p.httpClient.Do(outReq)
	if err != nil {
		http.Error(w, fmt.Sprintf("upstream error: %v", err), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	acceptsSSE := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
	shouldSniff := observeTurn && !info.warmup && resp.StatusCode >= 200 && resp.StatusCode < 300
	record := TurnRecord{routeID: p.routeID, AccountKey: accountKey, Transport: "http_json", Upstream: p.upstream.Host,
		Path: targetURL.Path, RequestedModel: info.model, ReasoningEffort: info.effort, TurnKey: info.turnKey, HTTPStatus: resp.StatusCode,
		PlanType: resp.Header.Get(HeaderPlanType), Quota5hPercent: resp.Header.Get(HeaderPrimaryUsedPercent), Quota7dPercent: resp.Header.Get(HeaderSecondaryUsedPercent)}
	record.absorbHTTP(resp.Header)
	if isSSE {
		record.Transport = "http_sse"
	}
	ce := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
	// OAuth may send SSE as text/plain, optionally compressed. Sniff only
	// when injecting is possible; the passive decoder also recognises SSE.
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	plain := contentType == "" || strings.HasPrefix(contentType, "text/plain")
	canInline := shouldSniff && !info.structured && (isSSE || plain) && !p.store.InlineAlertsDisabled()
	copyHTTPHeaders(w.Header(), resp.Header, hopByHopHTTPHeaders)
	if canInline && ce != "" && !strings.EqualFold(ce, "identity") && isSSE && record.Signal == SignalOn {
		if p.forwardBufferedSSE(w, resp, ce, record) {
			return
		}
	}
	if canInline {
		if body, closeFn, ok := prepareSSE(resp, ce, isSSE); ok {
			if closeFn != nil {
				defer closeFn()
			}
			for _, k := range []string{"Content-Encoding", "Content-Length", "Content-MD5", "Digest", "ETag"} {
				w.Header().Del(k)
			}
			w.WriteHeader(resp.StatusCode)
			record.Transport = "http_sse"
			lineSniffer := &sseLineSniffer{res: sseMetadataResult{Record: record, LooksLikeSSE: true}, onRejection: p.store.observeEffortError}
			_ = streamHTTPAlertSSE(w, body, lineSniffer, p.store)
			return
		}
	}
	w.WriteHeader(resp.StatusCode)

	var meta sseMetadataResult
	var streamErr error
	var rejected bytes.Buffer
	inspectRejection := observeTurn && !info.warmup && (info.effort == "disabled" || info.effort == "persistent") && (resp.StatusCode == 400 || resp.StatusCode == 422)
	{
		flusher, canFlush := w.(http.Flusher)
		shouldFlush := canFlush && (isSSE || (observeTurn && (acceptsSSE || plain)))

		var sniffer *responseStreamSniffer
		if shouldSniff {
			sniffer = newResponseStreamSniffer(ce, isSSE, record, p.store)
		}

		buffer := streamBuffers.Get().(*[32 << 10]byte)
		defer streamBuffers.Put(buffer)
		buf := buffer[:]
		var totalWritten int64
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if inspectRejection && rejected.Len() <= 64*1024 {
					rejected.Write(chunk[:min(len(chunk), 64*1024+1-rejected.Len())])
				}
				if sniffer != nil {
					sniffer.WriteChunk(chunk)
				}
				if _, writeErr := w.Write(chunk); writeErr != nil {
					if sniffer != nil {
						_ = sniffer.Finish()
					}
					return
				}
				totalWritten += int64(n)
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
		if sniffer != nil {
			meta = sniffer.Finish()
		}
	}

	if !shouldSniff {
		if inspectRejection && streamErr == nil && rejected.Len() <= 64*1024 {
			if raw, ok := decompressPayload(rejected.Bytes(), ce, 64*1024); ok && gjson.ValidBytes(raw) {
				p.store.observeEffortError(record, raw)
			}
		}
		return
	}

	// A clean HTTP EOF alone is not a completed Responses request.
	if meta.LooksLikeSSE || meta.Failed || streamErr != nil || !meta.TerminalSeen || meta.ToolStep {
		return
	}
	rec := meta.Record
	rec.ResponseModel = meta.ResponseModel
	rec.OutputTokens = meta.OutputTokens
	rec.ReasoningTokens = meta.ReasoningTokens
	p.store.finishReply(rec, false)
}

func (p *Proxy) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	targetURL := p.buildTargetURL(r.URL, true)
	accountKey := AccountFingerprint(p.upstream.Host, r.Header.Get("ChatGPT-Account-Id"), r.Header.Get("Authorization"))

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
	var (
		handshakeTurnState bool
		handshakePlanType  string
		handshakeQuota5h   string
		handshakeQuota7d   string
	)
	if upResp != nil {
		if upResp.Body != nil {
			_ = upResp.Body.Close()
		}
		handshakeTurnState = strings.TrimSpace(upResp.Header.Get("X-Codex-Turn-State")) != ""
		handshakePlanType = strings.TrimSpace(upResp.Header.Get(HeaderPlanType))
		handshakeQuota5h = strings.TrimSpace(upResp.Header.Get(HeaderPrimaryUsedPercent))
		handshakeQuota7d = strings.TrimSpace(upResp.Header.Get(HeaderSecondaryUsedPercent))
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

	writeUp := func(msgType int, data []byte) error { return writeEvent(upConn, msgType, data) }
	writeClient := func(msgType int, data []byte) error { return writeEvent(clientConn, msgType, data) }
	writeUpCtrl := func(msgType int, data []byte) error {
		return upConn.WriteControl(msgType, data, time.Now().Add(2*time.Second))
	}
	writeClientCtrl := func(msgType int, data []byte) error {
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
		mu                           sync.Mutex
		ids                          wsResponseIDs
		sessionModel                 string
		record                       TurnRecord
		active, structured, toolStep bool
		generation                   uint64
	}
	turn := &wsTurnState{}
	resetPerTurnLocked := func() {
		turn.ids.active = ""
		turn.record = TurnRecord{}
		turn.active = false
		turn.structured = false
		turn.toolStep = false
		turn.generation++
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
				_ = writeUpCtrl(websocket.CloseMessage, relayClose(readErr))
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
					info := inspectRequest(payload, "")
					turn.mu.Lock()
					if turn.active {
						turn.ids.cancel()
					}
					resetPerTurnLocked()
					turn.active = !info.warmup && isResponsesTurnPath(targetURL.Path)
					turn.structured = info.structured
					turn.record = TurnRecord{
						routeID:           p.routeID,
						AccountKey:        accountKey,
						Transport:         "websocket",
						Upstream:          p.upstream.Host,
						Path:              targetURL.Path,
						HTTPStatus:        101,
						RequestedModel:    firstNonEmpty(info.model, turn.sessionModel),
						ReasoningEffort:   info.effort,
						TurnKey:           info.turnKey,
						TurnStateObserved: handshakeTurnState,
						PlanType:          handshakePlanType,
						Quota5hPercent:    handshakeQuota5h,
						Quota7dPercent:    handshakeQuota7d,
					}
					turn.mu.Unlock()
					if cleaned, modified := StripAlertsFromRequestJSON(payload); modified {
						payload = cleaned
					}
				case "response.cancel":
					turn.mu.Lock()
					turn.ids.cancel()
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
		var tail replyTail
		var generation uint64
		buffer := streamBuffers.Get().(*[32 << 10]byte)
		defer streamBuffers.Put(buffer)
		for {
			msgType, payload, readErr := readEvent(upConn, buffer[:])
			if readErr != nil {
				_ = writeClientCtrl(websocket.CloseMessage, relayClose(readErr))
				return
			}
			if msgType != websocket.TextMessage || len(payload) == 0 {
				for _, ev := range tail.release() {
					if writeClient(websocket.TextMessage, ev.raw) != nil {
						return
					}
				}
				if writeClient(msgType, payload) != nil {
					return
				}
				continue
			}
			et := eventType(payload)
			// Deltas cannot alter the verdict. Send them immediately, without a
			// turn-state lock or tail allocation on the common path.
			if et == "response.output_text.delta" && len(tail.pending) == 0 {
				if writeClient(msgType, payload) != nil {
					return
				}
				continue
			}
			var out, previous []replyEvent
			{
				turn.mu.Lock()
				if generation != turn.generation {
					previous = tail.release()
					tail.reset()
					generation = turn.generation
				}
				event := replyEvent{payload, payload}
				if !turn.active || turn.ids.unrelated(et, payload) {
					out = append(out, event)
				} else {
					rec := &turn.record
					if (et == "response.metadata" || et == "codex.response.metadata" || et == "response.created") && !gjson.ValidBytes(payload) {
						turn.active = false
						out = append(tail.release(), event)
						turn.mu.Unlock()
						for _, ev := range append(previous, out...) {
							if writeClient(msgType, ev.raw) != nil {
								return
							}
						}
						continue
					}
					rec.absorbEvent(payload, et)
					switch et {
					case "codex.rate_limits":
						if pt := gjson.GetBytes(payload, "plan_type").String(); pt != "" {
							rec.PlanType = pt
						}
						if v := gjson.GetBytes(payload, "rate_limits.primary.used_percent").String(); v != "" {
							rec.Quota5hPercent = v
						}
						if v := gjson.GetBytes(payload, "rate_limits.secondary.used_percent").String(); v != "" {
							rec.Quota7dPercent = v
						}
					case "response.output_item.added", "response.output_item.done":
						if isPendingToolCall(gjson.GetBytes(payload, "item")) {
							turn.toolStep = true
						}
					}
					out = tail.push(event, et, !turn.toolStep && !turn.structured)
					if len(out) == 0 && len(tail.pending) > 0 && len(payload) <= len(buffer) {
						owned := bytes.Clone(payload)
						tail.pending[len(tail.pending)-1] = replyEvent{owned, owned}
					}
					switch et {
					case "response.completed", "response.done":
						resp := gjson.GetBytes(payload, "response")
						if validCompletion(payload, resp) && !turn.toolStep && !isIntermediateOnlyResponse(resp) {
							rec.OutputTokens = int(resp.Get("usage.output_tokens").Int())
							rec.ReasoningTokens = int(resp.Get("usage.output_tokens_details.reasoning_tokens").Int())
							out = append(out, tail.finish(p.store, *rec)...)
						}
						out = append(out, tail.release()...)
						tail.reset()
						resetPerTurnLocked()
					case "response.failed", "response.cancelled", "response.canceled", "response.incomplete", "error":
						if et == "error" || et == "response.failed" {
							p.store.observeEffortError(*rec, payload)
						}
						out = append(out, tail.release()...)
						tail.reset()
						resetPerTurnLocked()
					}
				}
				turn.mu.Unlock()
			}
			for _, ev := range previous {
				if writeClient(msgType, ev.raw) != nil {
					return
				}
			}
			for _, ev := range out {
				if writeClient(websocket.TextMessage, ev.raw) != nil {
					return
				}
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
// and any header names dynamically nominated in the Connection header (RFC 7230 `6.1).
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
