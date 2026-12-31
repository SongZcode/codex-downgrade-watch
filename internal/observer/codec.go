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
	// Skip peeking oversized requests. A positive server ContentLength is an
	// exact framing boundary. Reject truncated bodies instead of parsing them.
	if r.ContentLength > maxPeek {
		return requestInfo{structured: true}, r.Body, r.ContentLength, false, nil
	}
	var peeked []byte
	var readErr error
	if n := r.ContentLength; n > 0 && n <= 8<<20 {
		peeked = make([]byte, n)
		_, readErr = io.ReadFull(r.Body, peeked)
	} else {
		peeked, readErr = io.ReadAll(io.LimitReader(r.Body, maxPeek+1))
	}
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
	if !exceeded && strings.EqualFold(ce, "zstd") {
		// The original compressed bytes continue upstream. Only a changed
		// assistant history needs a distinct outgoing buffer.
		z := requestDecoders.Get().(*requestDecoder)
		defer z.release()
		data, err := z.decoder.DecodeAll(peeked, z.scratch[:0])
		if err != nil {
			return requestInfo{structured: true}, bodyReader, contentLen, false, nil
		}
		z.scratch = data
		rawForParse = data
	} else if ce != "" && !strings.EqualFold(ce, "identity") {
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

type requestDecoder struct {
	decoder *zstd.Decoder
	scratch []byte
}

var requestDecoders = sync.Pool{New: func() any {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDecompressPeek), zstd.WithDecoderMaxWindow(maxDecompressPeek))
	if err != nil {
		panic(err)
	} // constant, validated decoder options
	return &requestDecoder{decoder: decoder}
}}

func (z *requestDecoder) release() {
	if cap(z.scratch) > 2<<20 {
		// Avoid retaining large conversations or decompression windows.
		z.decoder.Close()
		return
	}
	clear(z.scratch)
	requestDecoders.Put(z)
}

// decompressPayload decodes gzip, zstd, br, or deflate payloads safely up to maxBytes.
func decompressPayload(raw []byte, contentEncoding string, maxBytes int64) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, true
	}
	// Handle potential chained encodings right-to-left (outermost first).
	parts := strings.Split(contentEncoding, ",")
	if len(parts) > 4 {
		return nil, false
	}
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
			zr, err = zstd.NewReader(bytes.NewReader(cur), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(maxDecompressPeek)), zstd.WithDecoderMaxWindow(uint64(maxDecompressPeek)))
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

// One reader owns this sniffer. For compressed responses Finish joins the
// decoder goroutine before accessing the result.
type sseLineSniffer struct {
	res                    sseMetadataResult
	framer                 sseFramer
	jsonFallback           bytes.Buffer
	jsonOnly, jsonOverflow bool
	onTerminal             func(sseMetadataResult)
	onRejection            func(TurnRecord, []byte)
}

func (s *sseLineSniffer) Write(p []byte) (int, error) {
	if !s.res.LooksLikeSSE && !s.jsonOverflow {
		if s.jsonFallback.Len()+len(p) > maxJSONFallbackBytes {
			s.jsonOverflow = true
			s.jsonFallback = bytes.Buffer{}
		} else {
			s.jsonFallback.Write(p)
			if !s.jsonOnly {
				raw := bytes.TrimSpace(s.jsonFallback.Bytes())
				s.jsonOnly = len(raw) > 0 && raw[0] == '{'
			}
		}
	}
	if !s.jsonOnly && !s.res.TerminalSeen {
		_ = s.framer.feed(p, func(block []byte, whole, deltas bool) error {
			if !whole {
				s.res.Failed = true
				return nil
			}
			if deltas {
				s.res.LooksLikeSSE = true
				return nil
			}
			s.parseBlock(block)
			return nil
		})
		if s.res.LooksLikeSSE {
			s.jsonFallback = bytes.Buffer{}
		}
	}
	return len(p), nil
}

func (s *sseLineSniffer) Finish() sseMetadataResult {
	if !s.res.LooksLikeSSE && s.jsonFallback.Len() > 0 {
		s.res.observeJSON(s.jsonFallback.Bytes())
	}
	return s.res
}

// Both the read-only path and ordinary non-streaming replies use the same
// completion, tool-step and metadata checks.
func (m *sseMetadataResult) observeJSON(raw []byte) {
	if gjson.ValidBytes(raw) {
		if !successfulStatus(gjson.GetBytes(raw, "status").String()) {
			m.Failed = true
		}
		m.ToolStep = hasToolStep(gjson.ParseBytes(raw))
		if h := gjson.GetBytes(raw, "headers"); h.IsObject() {
			m.Record.absorbHeaders(h)
		}
		if gjson.GetBytes(raw, "error").Exists() && gjson.GetBytes(raw, "error").Type != gjson.Null {
			m.Failed = true
		}
		if model := strings.TrimSpace(gjson.GetBytes(raw, "model").String()); model != "" {
			m.ResponseModel = model
		}
		m.OutputTokens = int(gjson.GetBytes(raw, "usage.output_tokens").Int())
		m.ReasoningTokens = int(gjson.GetBytes(raw, "usage.output_tokens_details.reasoning_tokens").Int())
		if m.ResponseModel != "" || gjson.GetBytes(raw, "id").String() != "" {
			m.TerminalSeen = true
		}
	}
}

func (m *sseMetadataResult) completedJSON() (TurnRecord, bool) {
	if m.LooksLikeSSE || m.Failed || !m.TerminalSeen || m.ToolStep {
		return TurnRecord{}, false
	}
	rec := m.Record
	rec.ResponseModel, rec.OutputTokens, rec.ReasoningTokens = m.ResponseModel, m.OutputTokens, m.ReasoningTokens
	return rec, true
}

// responseStreamSniffer wraps sseLineSniffer with optional streaming
// decompression. A pipe provides bounded backpressure without retaining the stream.
type responseStreamSniffer struct {
	sniffer *sseLineSniffer
	pw      *io.PipeWriter
	done    chan struct{}
	broken  atomic.Bool
}

func newResponseStreamSniffer(contentEncoding string, isSSE bool, rec TurnRecord, store *StateStore) *responseStreamSniffer {
	enc := strings.ToLower(strings.TrimSpace(contentEncoding))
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
		sniffer: sn,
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
		dec, closeFn, err := openDecompressedReader(pr, enc)
		if err != nil {
			return
		}
		defer closeFn()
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
