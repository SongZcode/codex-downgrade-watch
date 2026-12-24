package observer

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

const (
	maxJSONFallbackBytes = 512 * 1024
	maxSSELineBytes      = 4 * 1024 * 1024
	maxDecompressPeek    = 64 * 1024 * 1024
)

// peekRequestModel reads up to maxPeek bytes from r.Body to extract the JSON
// "model" field (supporting zstd/gzip/br/deflate compressed request bodies)
// without ever truncating requests larger than maxPeek.
func peekRequestModel(r *http.Request, maxPeek int64) (model string, bodyReader io.Reader, contentLen int64, err error) {
	info, bodyReader, contentLen, _, err := inspectAndSanitizeRequest(r, maxPeek)
	model = info.model
	return model, bodyReader, contentLen, err
}

// inspectAndSanitizeRequest peeks the request model AND transparently strips
// any previously injected codex-downgrade-watch inline alert tails from
// assistant history entries so upstream LLMs consume 0 extra context tokens
// and never imitate alert text. Unmodified requests keep original raw/compressed bytes.
func inspectAndSanitizeRequest(r *http.Request, maxPeek int64) (info requestInfo, bodyReader io.Reader, contentLen int64, stripped bool, err error) {
	if r == nil || r.Body == nil {
		return requestInfo{structured: true}, nil, 0, false, nil
	}
	if maxPeek <= 0 {
		maxPeek = maxModelPeekBytes
	}
	// Read up to maxPeek+1 bytes to detect whether the request exceeded maxPeek.
	peeked, readErr := io.ReadAll(io.LimitReader(r.Body, maxPeek+1))
	if readErr != nil {
		return requestInfo{structured: true}, nil, 0, false, readErr
	}
	exceeded := int64(len(peeked)) > maxPeek
	if exceeded {
		// Preserve the entire original stream intact without truncation.
		bodyReader = io.MultiReader(bytes.NewReader(peeked), r.Body)
		contentLen = r.ContentLength
	} else {
		bodyReader = bytes.NewReader(peeked)
		contentLen = int64(len(peeked))
	}

	rawForParse := peeked
	ce := strings.TrimSpace(r.Header.Get("Content-Encoding"))
	if ce != "" && !strings.EqualFold(ce, "identity") {
		if !exceeded {
			if dec, ok := decompressPayload(peeked, ce, maxDecompressPeek); ok {
				rawForParse = dec
			} else {
				return requestInfo{structured: true}, bodyReader, contentLen, false, nil
			}
		} else {
			// Compressed body larger than maxPeek: rely on response metadata fallback.
			return requestInfo{structured: true}, bodyReader, contentLen, false, nil
		}
	}

	info = inspectRequest(rawForParse, r.Header.Get("x-codex-turn-metadata"))
	if exceeded {
		info.structured = true
	}
	if !exceeded {
		if cleaned, modified := StripAlertsFromRequestJSON(rawForParse); modified {
			return info, bytes.NewReader(cleaned), int64(len(cleaned)), true, nil
		}
	}
	return info, bodyReader, contentLen, false, nil
}

// decompressPayload decodes gzip, zstd, br, or deflate payloads safely up to maxBytes.
func decompressPayload(raw []byte, contentEncoding string, maxBytes int64) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, true
	}
	// Handle potential chained encodings right-to-left (outermost first).
	parts := strings.Split(contentEncoding, ",")
	cur := raw
	for i := len(parts) - 1; i >= 0; i-- {
		enc := strings.ToLower(strings.TrimSpace(parts[i]))
		if enc == "" || enc == "identity" {
			continue
		}
		var out []byte
		var err error
		switch enc {
		case "gzip", "x-gzip":
			var gz *gzip.Reader
			gz, err = gzip.NewReader(bytes.NewReader(cur))
			if err == nil {
				out, err = io.ReadAll(io.LimitReader(gz, maxBytes+1))
				_ = gz.Close()
			}
		case "zstd":
			var zr *zstd.Decoder
			zr, err = zstd.NewReader(bytes.NewReader(cur))
			if err == nil {
				out, err = io.ReadAll(io.LimitReader(zr, maxBytes+1))
				zr.Close()
			}
		case "br":
			br := brotli.NewReader(bytes.NewReader(cur))
			out, err = io.ReadAll(io.LimitReader(br, maxBytes+1))
		case "deflate":
			var zr io.ReadCloser
			zr, err = zlib.NewReader(bytes.NewReader(cur))
			if err == nil {
				out, err = io.ReadAll(io.LimitReader(zr, maxBytes+1))
				_ = zr.Close()
			} else {
				fr := flate.NewReader(bytes.NewReader(cur))
				out, err = io.ReadAll(io.LimitReader(fr, maxBytes+1))
				_ = fr.Close()
			}
		default:
			return nil, false
		}
		if err != nil || int64(len(out)) > maxBytes {
			return nil, false
		}
		cur = out
	}
	return cur, true
}

// sseMetadataResult captures extracted fields from a streamed HTTP response.
type sseMetadataResult struct {
	Record          TurnRecord
	ToolStep        bool
	LooksLikeSSE    bool
	ResponseModel   string
	OutputTokens    int
	ReasoningTokens int
	TerminalSeen    bool
	Failed          bool
}

// sseLineSniffer incrementally scans an arbitrarily large SSE stream (or JSON
// response) in O(single line) memory so >2MB responses never lose trailing
// response.completed usage or response.failed error events.
type sseLineSniffer struct {
	mu            sync.Mutex
	res           sseMetadataResult
	lineBuf       bytes.Buffer
	lineOverflow  bool
	jsonFallback  bytes.Buffer
	checkedPrefix bool
	onTerminal    func(sseMetadataResult)
	onRejection   func(TurnRecord, []byte)
}

func (s *sseLineSniffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.checkedPrefix && len(p) > 0 {
		s.checkedPrefix = true
		if bytes.HasPrefix(bytes.TrimSpace(p), []byte("event:")) || bytes.HasPrefix(bytes.TrimSpace(p), []byte("data:")) {
			s.res.LooksLikeSSE = true
		}
	}
	if s.jsonFallback.Len() < maxJSONFallbackBytes {
		rem := maxJSONFallbackBytes - s.jsonFallback.Len()
		if len(p) <= rem {
			s.jsonFallback.Write(p)
		} else {
			s.jsonFallback.Write(p[:rem])
		}
	}

	remaining := p
	for len(remaining) > 0 {
		nl := bytes.IndexByte(remaining, '\n')
		if nl == -1 {
			s.appendLineChunk(remaining)
			break
		}
		s.appendLineChunk(remaining[:nl])
		s.flushLine()
		remaining = remaining[nl+1:]
	}
	return len(p), nil
}

func (s *sseLineSniffer) appendLineChunk(chunk []byte) {
	if s.lineOverflow {
		return
	}
	if s.lineBuf.Len()+len(chunk) > maxSSELineBytes {
		s.lineOverflow = true
		s.lineBuf.Reset()
		return
	}
	s.lineBuf.Write(chunk)
}

func (s *sseLineSniffer) flushLine() {
	if s.lineOverflow {
		s.lineOverflow = false
		s.lineBuf.Reset()
		return
	}
	line := strings.TrimSpace(s.lineBuf.String())
	s.lineBuf.Reset()
	if line == "" {
		return
	}
	if strings.HasPrefix(line, "event:") {
		ev := strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		if strings.HasPrefix(ev, "response.") || ev == "error" {
			s.res.LooksLikeSSE = true
		}
		if ev == "response.failed" || ev == "error" {
			s.res.Failed = true
		}
		return
	}
	if !strings.HasPrefix(line, "data:") {
		return
	}
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return
	}
	et := strings.TrimSpace(gjson.Get(payload, "type").String())
	if et != "" {
		s.res.LooksLikeSSE = true
	}
	switch et {
	case "response.metadata", "codex.response.metadata":
		s.res.Record.absorbEvent([]byte(payload))
	case "response.output_item.added", "response.output_item.done":
		item := gjson.Get(payload, "item")
		if isPendingToolCall(item) {
			s.res.ToolStep = true
		}
	case "response.created":
		s.res.Record.absorbEvent([]byte(payload))
		if m := strings.TrimSpace(gjson.Get(payload, "response.model").String()); m != "" {
			s.res.ResponseModel = m
		}
	case "response.incomplete", "response.cancelled", "response.canceled":
		s.res.Failed = true
	case "response.completed", "response.done":
		s.res.Record.absorbEvent([]byte(payload))
		s.res.TerminalSeen = true
		resp := gjson.Get(payload, "response")
		if !successfulStatus(resp.Get("status").String()) {
			s.res.Failed = true
		}
		s.res.ToolStep = s.res.ToolStep || hasToolStep(resp)
		if m := strings.TrimSpace(resp.Get("model").String()); m != "" {
			s.res.ResponseModel = m
		}
		s.res.OutputTokens = int(resp.Get("usage.output_tokens").Int())
		s.res.ReasoningTokens = int(resp.Get("usage.output_tokens_details.reasoning_tokens").Int())
		if s.onTerminal != nil {
			s.onTerminal(s.res)
			s.onTerminal = nil
		}
	case "response.failed", "error":
		s.res.Failed = true
		if s.onRejection != nil {
			s.onRejection(s.res.Record, []byte(payload))
		}
	}
}

func (s *sseLineSniffer) Finish() sseMetadataResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lineBuf.Len() > 0 {
		s.flushLine()
	}
	if !s.res.LooksLikeSSE && s.jsonFallback.Len() > 0 {
		raw := s.jsonFallback.Bytes()
		if gjson.ValidBytes(raw) {
			if !successfulStatus(gjson.GetBytes(raw, "status").String()) {
				s.res.Failed = true
			}
			s.res.ToolStep = hasToolStep(gjson.ParseBytes(raw))
			if h := gjson.GetBytes(raw, "headers"); h.IsObject() {
				s.res.Record.absorbHeaders(h)
			}
			if gjson.GetBytes(raw, "error").Exists() && gjson.GetBytes(raw, "error").Type != gjson.Null {
				s.res.Failed = true
			}
			if m := strings.TrimSpace(gjson.GetBytes(raw, "model").String()); m != "" {
				s.res.ResponseModel = m
			}
			s.res.OutputTokens = int(gjson.GetBytes(raw, "usage.output_tokens").Int())
			s.res.ReasoningTokens = int(gjson.GetBytes(raw, "usage.output_tokens_details.reasoning_tokens").Int())
			if s.res.ResponseModel != "" || gjson.GetBytes(raw, "id").String() != "" {
				s.res.TerminalSeen = true
			}
		}
	}
	return s.res
}

// responseStreamSniffer wraps sseLineSniffer with optional streaming
// decompression (gzip / zstd / br / deflate) that never blocks proxy forwarding.
type responseStreamSniffer struct {
	sniffer  *sseLineSniffer
	pw       *io.PipeWriter
	done     chan struct{}
	broken   atomic.Bool
	encoding string
}

func newResponseStreamSniffer(contentEncoding string, isSSE bool, rec TurnRecord, store *StateStore) *responseStreamSniffer {
	enc := strings.ToLower(strings.TrimSpace(contentEncoding))
	if idx := strings.LastIndex(enc, ","); idx >= 0 {
		enc = strings.TrimSpace(enc[idx+1:])
	}
	sn := &sseLineSniffer{res: sseMetadataResult{Record: rec}}
	// Clients can close right after response.completed without waiting for
	// the trailing gzip checksum or the upstream to close the connection.
	sn.onRejection = store.observeEffortError
	sn.onTerminal = func(result sseMetadataResult) {
		if result.ToolStep || result.Failed {
			return
		}
		r := result.Record
		r.Transport = "http_sse"
		r.OutputTokens, r.ReasoningTokens = result.OutputTokens, result.ReasoningTokens
		store.finishReply(r, false)
	}
	if isSSE {
		sn.res.LooksLikeSSE = true
	}
	rs := &responseStreamSniffer{
		sniffer:  sn,
		encoding: enc,
	}
	if enc == "" || enc == "identity" {
		return rs
	}

	pr, pw := io.Pipe()
	rs.pw = pw
	rs.done = make(chan struct{})
	go func() {
		defer close(rs.done)
		defer func() {
			rs.broken.Store(true)
			_, _ = io.Copy(io.Discard, pr)
			_ = pr.Close()
		}()
		var dec io.Reader
		var closer func()
		switch enc {
		case "gzip", "x-gzip":
			gz, err := gzip.NewReader(pr)
			if err != nil {
				return
			}
			dec = gz
			closer = func() { _ = gz.Close() }
		case "zstd":
			zr, err := zstd.NewReader(pr)
			if err != nil {
				return
			}
			dec = zr
			closer = func() { zr.Close() }
		case "br":
			dec = brotli.NewReader(pr)
		case "deflate":
			// Peek first 2 bytes to distinguish zlib vs raw deflate if needed,
			// defaulting to zlib with raw deflate fallback via buffered read.
			head := make([]byte, 2)
			n, err := io.ReadFull(pr, head)
			if n == 0 && err != nil {
				return
			}
			combined := io.MultiReader(bytes.NewReader(head[:n]), pr)
			if zr, zErr := zlib.NewReader(combined); zErr == nil {
				dec = zr
				closer = func() { _ = zr.Close() }
			} else {
				fr := flate.NewReader(io.MultiReader(bytes.NewReader(head[:n]), pr))
				dec = fr
				closer = func() { _ = fr.Close() }
			}
		default:
			return
		}
		if closer != nil {
			defer closer()
		}
		_, _ = io.Copy(sn, dec)
	}()
	return rs
}

func (r *responseStreamSniffer) WriteChunk(chunk []byte) {
	if r == nil || len(chunk) == 0 || r.broken.Load() {
		return
	}
	if r.pw == nil {
		_, _ = r.sniffer.Write(chunk)
		return
	}
	if _, err := r.pw.Write(chunk); err != nil {
		r.broken.Store(true)
	}
}

func (r *responseStreamSniffer) Finish() sseMetadataResult {
	if r == nil {
		return sseMetadataResult{}
	}
	if r.pw != nil {
		_ = r.pw.Close()
		<-r.done
	}
	return r.sniffer.Finish()
}
