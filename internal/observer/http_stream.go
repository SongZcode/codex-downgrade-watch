package observer

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

// Distinguish streams from JSON objects without stalling on a short reply.
// An initial short heartbeat may be the only data for many seconds.
func sniffReply(b *bufio.Reader) (stream, object bool) {
	for i := 1; i <= 256; i++ {
		p, err := b.Peek(i)
		if err != nil {
			return false, false
		}
		if len(p) < 3 && bytes.HasPrefix([]byte("\xef\xbb\xbf"), p) {
			continue
		}
		p = bytes.TrimSpace(bytes.TrimPrefix(p, []byte("\xef\xbb\xbf")))
		if len(p) == 0 {
			continue
		}
		if p[0] == '{' {
			return false, true
		}
		if p[0] == ':' {
			return true, false
		}
		for _, prefix := range []string{"event:", "data:", "id:", "retry:"} {
			if p[0] == prefix[0] {
				head, err := b.Peek(i + len(prefix) - 1)
				return err == nil && bytes.Equal(head[i-1:], []byte(prefix)), false
			}
		}
		return false, false
	}
	return false, false
}

type capturePrefix struct {
	src io.Reader
	buf *bytes.Buffer
}

func (c *capturePrefix) Read(b []byte) (int, error) {
	if c.buf == nil {
		return c.src.Read(b)
	}
	// A decoder can consume many input blocks before producing one byte.
	// Abandon sniffing and replay the exact original bytes at the limit.
	left := (256 << 10) - c.buf.Len()
	if left <= 0 {
		return 0, errors.New("compressed header too long")
	}
	n, err := c.src.Read(b[:min(len(b), left)])
	c.buf.Write(b[:n])
	return n, err
}

func openDecompressedReader(r io.Reader, encoding string) (io.Reader, func(), error) {
	var closers []func()
	closeAll := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	encodings := strings.Split(strings.ToLower(encoding), ",")
	if len(encodings) > 4 {
		return nil, nil, errors.New("too many encodings")
	}
	for i := len(encodings) - 1; i >= 0; i-- {
		var err error
		switch strings.TrimSpace(encodings[i]) {
		case "", "identity":
			continue
		case "gzip", "x-gzip":
			var z *gzip.Reader
			z, err = gzip.NewReader(r)
			if err == nil {
				r = z
				closers = append(closers, func() { _ = z.Close() })
			}
		case "zstd":
			var z *zstd.Decoder
			z, err = zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxDecompressPeek))
			if err == nil {
				r = z
				closers = append(closers, z.Close)
			}
		case "br":
			r = brotli.NewReader(r)
		case "deflate":
			// Test the zlib wrapper without consuming bytes needed by raw DEFLATE.
			buf := bufio.NewReader(r)
			var head []byte
			head, err = buf.Peek(2)
			if err != nil {
				break
			}
			var z io.ReadCloser
			if head[0]&15 == 8 && head[0]>>4 <= 7 && (int(head[0])*256+int(head[1]))%31 == 0 {
				z, err = zlib.NewReader(buf)
			} else {
				z = flate.NewReader(buf)
			}
			if err == nil {
				r = z
				closers = append(closers, func() { _ = z.Close() })
			}
		default:
			err = errors.New("unsupported stream encoding")
		}
		if err != nil {
			closeAll()
			return nil, nil, err
		}
	}
	return r, closeAll, nil
}

// A short compressed reply may already be entirely available in the first
// socket read. Check it for a late model change without discarding the original
// encoding of quiet replies. Never wait for a second read for this optimization.
func (p *Proxy) forwardBufferedSSE(w http.ResponseWriter, resp *http.Response, ce string, rec TurnRecord) bool {
	if resp.ContentLength <= 0 || resp.ContentLength > 32<<10 {
		return false
	}
	src := bufio.NewReaderSize(resp.Body, int(resp.ContentLength))
	resp.Body = io.NopCloser(src)
	if _, err := src.Peek(1); err != nil || src.Buffered() != int(resp.ContentLength) {
		return false
	}
	raw, _ := src.Peek(src.Buffered())
	body, closeFn, err := openDecompressedReader(bytes.NewReader(raw), ce)
	if err != nil {
		return false
	}
	defer closeFn()
	sn := &sseLineSniffer{res: sseMetadataResult{Record: rec, LooksLikeSSE: true}}
	n, err := io.Copy(sn, io.LimitReader(body, maxSSELineBytes+1))
	if err != nil || n > maxSSELineBytes || !sn.res.TerminalSeen || sn.res.Failed || sn.res.ToolStep {
		return false
	}
	rec = sn.res.Record
	rec.OutputTokens, rec.ReasoningTokens = sn.res.OutputTokens, sn.res.ReasoningTokens
	if !p.store.recordIfSilent(rec) {
		return false
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
	return true
}

// Return a decoded reader only after seeing a usable stream. Otherwise put
// every consumed byte back in front of the source (including compressed JSON
// and invalid compression headers). The caller closes the original body.
func prepareSSE(resp *http.Response, ce string, declared bool) (io.Reader, func(), bool, bool) {
	if ce == "" || strings.EqualFold(ce, "identity") {
		if declared {
			return resp.Body, nil, true, false
		}
		buf := bufio.NewReader(resp.Body)
		stream, object := sniffReply(buf)
		if stream {
			return buf, nil, true, false
		}
		resp.Body = io.NopCloser(buf)
		return nil, nil, false, object
	}
	var object bool
	var prefix bytes.Buffer
	src := &capturePrefix{src: resp.Body, buf: &prefix}
	dec, closeFn, err := openDecompressedReader(src, ce)
	if err == nil {
		buf := bufio.NewReader(dec)
		if _, err = buf.Peek(1); err == nil {
			stream := declared
			if !declared {
				stream, object = sniffReply(buf)
			}
			if stream {
				src.buf = nil
				return buf, closeFn, true, false
			}
		}
		closeFn()
	}
	resp.Body = io.NopCloser(io.MultiReader(&prefix, resp.Body))
	return nil, nil, false, object
}

func clearBodyHeaders(h http.Header) {
	for _, key := range []string{"Content-Encoding", "Content-Length", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest", "ETag"} {
		h.Del(key)
	}
}

// A JSON Responses envelope can carry a plain final answer. Only change its
// final output_text string, never structured model output or tool arguments.
// Keep the original wire representation unless a notice is actually added.
func (p *Proxy) forwardJSONReply(w http.ResponseWriter, resp *http.Response, ce string, rec TurnRecord) bool {
	if resp.ContentLength > maxJSONFallbackBytes {
		return false
	}
	wire, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONFallbackBytes+1))
	if len(wire) > maxJSONFallbackBytes {
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(wire), resp.Body))
		return false
	}
	if err == nil {
		if decoded, ok := decompressPayload(wire, ce, maxJSONFallbackBytes); ok {
			if updated := p.appendJSONNotice(decoded, rec); updated != nil {
				clearBodyHeaders(w.Header())
				wire = updated
			}
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(wire)
	return true
}

func (p *Proxy) appendJSONNotice(raw []byte, rec TurnRecord) []byte {
	meta := sseMetadataResult{Record: rec}
	meta.observeJSON(raw)
	rec, ok := meta.completedJSON()
	if !ok || p.store.recordIfSilent(rec) {
		return nil
	}
	root := gjson.ParseBytes(raw)
	target, ok := finalMessage(root)
	slot := target.text
	// Check byte offsets before committing an alert. A conflicting summary
	// or machine-readable output must reach the caller unmodified.
	end := slot.Index + len(slot.Raw)
	if !ok || !root.Get("output").IsArray() || root.Get("output_text").Exists() ||
		slot.Index < 0 || end > len(raw) || len(slot.Raw) < 2 || string(raw[slot.Index:end]) != slot.Raw {
		p.store.finishReply(rec, false)
		return nil
	}
	reply := slot.String()
	notice := p.store.finishTextReply(rec, canAppendNotice(reply), reply)
	if notice == nil {
		return nil
	}
	encoded, _ := json.Marshal(notice.text)
	return patchClosing(raw, slot, encoded[1:len(encoded)-1], 0)
}
