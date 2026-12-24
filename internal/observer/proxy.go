package observer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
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

// ResolveProxyFunc returns an HTTP proxy selector honoring environment variables
// first and falling back to OS system proxy settings (Windows Registry / macOS scutil).
func ResolveProxyFunc() func(*http.Request) (*url.URL, error) {
	return resolveProxyFunc()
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
			"ok":                     true,
			"pid":                    os.Getpid(),
			"app_version":            snap.AppVersion,
			"upstream":               p.upstream.String(),
			"overall_verdict":        snap.OverallVerdict,
			"frontier_turns":         snap.FrontierTurns,
			"inline_alerts_disabled": snap.InlineAlertsDisabled,
			"active_account_label":   snap.ActiveAccountLabel,
			"account_count":          snap.AccountCount,
			"updated_at":             snap.UpdatedAt,
		})
	case "alerts":
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if !isAllowedLocalOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		rawEnabled := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("enabled")))
		enabled := rawEnabled == "true" || rawEnabled == "1" || rawEnabled == "on"
		if rawEnabled == "" {
			var body struct {
				Enabled *bool `json:"enabled"`
			}
			if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) == nil && body.Enabled != nil {
				enabled = *body.Enabled
			}
		}
		snap := p.store.SetInlineAlertsEnabled(enabled)
		writeJSON(w, http.StatusOK, snap)
	case "retest":
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if !isAllowedLocalOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		snap := p.store.StartRetest()
		writeJSON(w, http.StatusOK, snap)
	case "simulate":
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if !isAllowedLocalOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		mode := r.URL.Query().Get("mode")
		snap := p.store.SetSimulation(mode)
		writeJSON(w, http.StatusOK, snap)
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

type capturePrefix struct {
	src io.Reader
	buf *bytes.Buffer
}

func (c *capturePrefix) Read(b []byte) (int, error) {
	n, err := c.src.Read(b)
	if c.buf != nil {
		c.buf.Write(b[:n])
	}
	return n, err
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
	record := TurnRecord{AccountKey: accountKey, Transport: "http_json", Upstream: p.upstream.Host,
		Path: targetURL.Path, RequestedModel: info.model, ReasoningEffort: info.effort, TurnKey: info.turnKey, HTTPStatus: resp.StatusCode,
		PlanType: resp.Header.Get(HeaderPlanType), Quota5hPercent: resp.Header.Get(HeaderPrimaryUsedPercent), Quota7dPercent: resp.Header.Get(HeaderSecondaryUsedPercent)}
	record.absorbHTTP(resp.Header)
	if isSSE {
		record.Transport = "http_sse"
	}
	ce := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
	// The ChatGPT OAuth endpoint also serves Responses SSE as text/plain.
	// Check the payload prefix (ignoring leading UTF-8 BOM / whitespace) so a JSON body is never rewritten as SSE.
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if shouldSniff && !isSSE && (contentType == "" || strings.HasPrefix(contentType, "text/plain")) &&
		(ce == "" || strings.EqualFold(ce, "identity")) {
		buf := bufio.NewReader(resp.Body)
		head, _ := buf.Peek(32)
		trimmedHead := bytes.TrimLeft(head, "\xef\xbb\xbf \t\r\n")
		if bytes.HasPrefix(trimmedHead, []byte("event:")) || bytes.HasPrefix(trimmedHead, []byte("data:")) || bytes.HasPrefix(trimmedHead, []byte(":")) {
			isSSE = true
			record.Transport = "http_sse"
		}
		resp.Body = io.NopCloser(buf)
	}
	inline := shouldSniff && !info.structured && isSSE
	if inline && ce != "" && !strings.EqualFold(ce, "identity") {
		// Preserve transparent upstream compression on already-confirmed healthy
		// turns when no notice is pending, while still streaming-decompressing
		// compressed SSE whenever headers have not confirmed SignalOn (so late
		// SSE metadata/model_mismatch/missing-signal alerts are never missed).
		if p.store.InlineAlertsDisabled() || strings.Contains(ce, ",") {
			inline = false
		} else if record.Signal == SignalOn {
			k, _ := p.store.peekAlert(record)
			inline = k != AlertNone
		}
	}
	copyHTTPHeaders(w.Header(), resp.Header, hopByHopHTTPHeaders)
	var httpAlertBody io.Reader
	var httpAlertClose func()
	if inline {
		// Rewriting SSE events changes byte length and requires uncompressed stream.
		w.Header().Del("Content-Length")
		if ce != "" && !strings.EqualFold(ce, "identity") {
			// Preserve bytes consumed by decoders that fail while reading headers.
			var prefix bytes.Buffer
			capture := &capturePrefix{src: resp.Body, buf: &prefix}
			if dec, closeFn, decErr := openDecompressedReader(capture, ce); decErr == nil {
				capture.buf = nil
				w.Header().Del("Content-Encoding")
				httpAlertBody = dec
				httpAlertClose = closeFn
			} else {
				resp.Body = io.NopCloser(io.MultiReader(&prefix, resp.Body))
				inline = false
			}
		} else {
			httpAlertBody = resp.Body
			httpAlertClose = func() {}
		}
	}
	w.WriteHeader(resp.StatusCode)

	var meta sseMetadataResult
	var streamErr error
	var rejected bytes.Buffer
	inspectRejection := observeTurn && !info.warmup && (info.effort == "disabled" || info.effort == "persistent") && (resp.StatusCode == 400 || resp.StatusCode == 422)
	if inline {
		defer httpAlertClose()
		lineSniffer := &sseLineSniffer{res: sseMetadataResult{Record: record, LooksLikeSSE: true}}
		lineSniffer.onRejection = p.store.observeEffortError
		_ = streamHTTPAlertSSE(w, httpAlertBody, lineSniffer, p.store)
		return
	}
	{
		flusher, canFlush := w.(http.Flusher)
		shouldFlush := canFlush && (isSSE || (observeTurn && acceptsSSE))

		var sniffer *responseStreamSniffer
		if shouldSniff {
			sniffer = newResponseStreamSniffer(ce, isSSE, record, p.store)
		}

		buf := make([]byte, 32*1024)
		var totalWritten int64
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if inspectRejection && rejected.Len() < 64*1024 {
					rejected.Write(chunk)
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
	p.store.Record(rec)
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
		mu                           sync.Mutex
		sessionModel                 string
		record                       TurnRecord
		active, structured, toolStep bool
		generation                   uint64
	}
	turn := &wsTurnState{}
	resetPerTurnLocked := func() {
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
					info := inspectRequest(payload, "")
					turn.mu.Lock()
					resetPerTurnLocked()
					turn.active = !info.warmup && isResponsesTurnPath(targetURL.Path)
					turn.structured = info.structured
					turn.record = TurnRecord{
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
		for {
			msgType, payload, readErr := upConn.ReadMessage()
			if readErr != nil {
				_ = writeClientCtrl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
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
			var out []replyEvent
			var injector *turnAlertInjector
			{
				et := gjson.GetBytes(payload, "type").String()
				turn.mu.Lock()
				if generation != turn.generation {
					out = tail.release()
					tail.reset()
					generation = turn.generation
				}
				event := replyEvent{payload, payload}
				if !turn.active {
					out = append(out, event)
				} else {
					rec := &turn.record
					rec.absorbEvent(payload)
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
					out = append(out, tail.push(event, et, !turn.toolStep && !turn.structured)...)
					switch et {
					case "response.completed", "response.done":
						resp := gjson.GetBytes(payload, "response")
						if successfulStatus(resp.Get("status").String()) && !turn.toolStep && !isIntermediateOnlyResponse(resp) {
							rec.OutputTokens = int(resp.Get("usage.output_tokens").Int())
							rec.ReasoningTokens = int(resp.Get("usage.output_tokens_details.reasoning_tokens").Int())
							injector = p.store.finishReply(*rec, len(tail.pending) > 0)
							tail.applyCommentaryTo(injector)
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
			for _, ev := range out {
				extraFrames, outPayload := injector.ProcessEvent(ev.data)
				for _, ef := range extraFrames {
					if writeClient(websocket.TextMessage, ef) != nil {
						return
					}
				}
				if writeClient(websocket.TextMessage, outPayload) != nil {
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
