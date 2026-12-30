package observer

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/tidwall/gjson"
)

// Bytes belong to the caller until the next read. Most SSE blocks live in a
// single read. Only fragmented blocks and a small reply tail require a copy.
var streamBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

type sseFramer struct {
	partial  []byte
	lineLen  int
	crOnly   bool
	overflow bool
}

// A blank line, not an individual data: line or HTTP EOF, commits an event.
// Pass oversized blocks through incrementally even if no newline ever arrives.
func (f *sseFramer) feed(p []byte, emit func([]byte, bool, bool) error) error {
	start := 0
	// A run of ordinary deltas already present in this read can be passed
	// through with one Write. Never wait on the next network read to batch.
	run := -1
	for pos := 0; pos < len(p); {
		n := bytes.IndexByte(p[pos:], '\n')
		size := n
		if size < 0 {
			size = len(p) - pos
		}
		if size > 0 {
			f.crOnly = f.lineLen == 0 && size == 1 && p[pos] == '\r'
			f.lineLen += size
		}
		if n < 0 {
			break
		}
		pos += n + 1
		blank := f.lineLen == 0 || f.crOnly
		f.lineLen = 0
		f.crOnly = false
		if !blank {
			continue
		}
		block := p[start:pos]
		if !f.overflow && len(f.partial) == 0 && isDeltaBlock(block) {
			if run < 0 {
				run = start
			}
			start = pos
			continue
		}
		if run >= 0 {
			if err := emit(p[run:start], true, true); err != nil {
				return err
			}
			run = -1
		}
		if len(f.partial) > 0 {
			block = append(f.partial, block...)
			f.partial = block[:0]
		}
		if err := emit(block, !f.overflow && len(block) <= maxSSELineBytes, false); err != nil {
			return err
		}
		f.overflow = false
		start = pos
	}
	if run >= 0 {
		if err := emit(p[run:start], true, true); err != nil {
			return err
		}
	}
	if rest := p[start:]; len(rest) > 0 {
		if !f.overflow && len(f.partial)+len(rest) <= maxSSELineBytes {
			f.partial = append(f.partial, rest...)
			return nil
		}
		f.overflow = true
		if len(f.partial) > 0 {
			if err := emit(f.partial, false, false); err != nil {
				return err
			}
			f.partial = nil
		}
		return emit(rest, false, false)
	}
	return nil
}

// The fast path only matches a top-level type at the start of the JSON
// object. Arbitrary ordering, extra SSE fields and CRLF use the same parser.
func eventType(data []byte) string {
	const delta = "response.output_text.delta"
	if bytes.HasPrefix(data, []byte(`{"type":"response.output_text.delta"`)) {
		return delta
	}
	return strings.TrimSpace(gjson.GetBytes(data, "type").String())
}

func isDeltaBlock(block []byte) bool {
	const event = "event: response.output_text.delta\n"
	if bytes.HasPrefix(block, []byte(event)) {
		block = block[len(event):]
	}
	const prefix = `data: {"type":"response.output_text.delta"`
	return len(block) >= len(prefix)+2 && bytes.HasPrefix(block, []byte(prefix)) &&
		bytes.IndexByte(block[len(prefix):], '\n') == len(block)-len(prefix)-2
}

func (s *sseLineSniffer) parseBlock(block []byte) (data []byte, typ string, multi bool) {
	block = bytes.TrimPrefix(block, []byte("\xef\xbb\xbf"))
	var parts []byte
	var hasData bool
	for len(block) > 0 {
		var field []byte
		field, block, _ = bytes.Cut(block, []byte{'\n'})
		field = bytes.TrimSpace(field)
		switch {
		case bytes.HasPrefix(field, []byte("event:")):
			s.res.LooksLikeSSE = true
			switch string(bytes.TrimSpace(field[6:])) {
			case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
				s.res.Failed = true
			}
		case bytes.HasPrefix(field, []byte("data:")):
			s.res.LooksLikeSSE = true
			part := bytes.TrimSpace(field[5:])
			if hasData {
				if !multi {
					parts = append(parts, data...)
				}
				parts = append(append(parts, '\n'), part...)
				multi = true
			} else {
				data = part
				hasData = true
			}
		}
	}
	if multi {
		data = parts
	}
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil, "", multi
	}
	typ = eventType(data)
	s.observeEvent(data, typ)
	return
}

func (s *sseLineSniffer) observeEvent(data []byte, typ string) {
	switch typ {
	case "codex.response.metadata", "response.metadata", "response.created":
		if !gjson.ValidBytes(data) {
			s.res.Failed = true
			return
		}
		s.res.Record.absorbEvent(data, typ)
		s.res.ResponseModel = s.res.Record.ResponseModel
	case "response.output_item.added", "response.output_item.done":
		if isPendingToolCall(gjson.GetBytes(data, "item")) {
			s.res.ToolStep = true
		}
	case "response.incomplete", "response.cancelled", "response.canceled":
		s.res.Failed = true
	case "response.completed", "response.done":
		if s.res.TerminalSeen {
			return
		}
		s.res.TerminalSeen = true
		resp := gjson.GetBytes(data, "response")
		if !validCompletion(data, resp) {
			s.res.Failed = true
			return
		}
		s.res.Record.absorbEvent(data, typ)
		s.res.ResponseModel = s.res.Record.ResponseModel
		s.res.ToolStep = s.res.ToolStep || hasToolStep(resp)
		usage := resp.Get("usage")
		s.res.OutputTokens = int(usage.Get("output_tokens").Int())
		s.res.ReasoningTokens = int(usage.Get("output_tokens_details.reasoning_tokens").Int())
		if s.onTerminal != nil {
			s.onTerminal(s.res)
			s.onTerminal = nil
		}
	case "response.failed", "error":
		s.res.Failed = true
		if s.onRejection != nil {
			s.onRejection(s.res.Record, data)
		}
	}
}

func validCompletion(data []byte, resp gjson.Result) bool {
	return resp.IsObject() && gjson.ValidBytes(data) && successfulStatus(resp.Get("status").String()) &&
		resp.Get("error").Type == gjson.Null && gjson.GetBytes(data, "error").Type == gjson.Null
}

func streamHTTPAlertSSE(w http.ResponseWriter, src io.Reader, sniffer *sseLineSniffer, store *StateStore) error {
	buffer := streamBuffers.Get().(*[32 << 10]byte)
	defer streamBuffers.Put(buffer)
	var tail replyTail
	var committed bool
	flusher, _ := w.(http.Flusher)
	// Coalesce only events already delivered together in a single Read.
	// Flush before any blocking read or commit, never wait for another token.
	dirty := false
	flush := func() {
		if dirty && flusher != nil {
			flusher.Flush()
		}
		dirty = false
	}
	emit := func(block []byte, whole, deltas bool) error {
		if !whole {
			sniffer.res.Failed = true
		}
		// Do not delay a text delta or the keep-alive following a terminal event.
		if deltas && len(tail.pending) > 0 {
			// A new text segment supersedes the pending end of the previous one.
			if err := emitSSE(w, tail.release()); err != nil {
				return err
			}
		}
		if len(tail.pending) == 0 && (committed || !whole || deltas) {
			if _, err := w.Write(block); err != nil {
				return err
			}
			dirty = true
			return nil
		}
		flush()
		var data []byte
		var typ string
		var multi bool
		if whole {
			data, typ, multi = sniffer.parseBlock(block)
		}
		result := &sniffer.res
		allow := whole && !result.ToolStep && !result.Failed && !multi && !committed
		out := tail.push(replyEvent{block, data}, typ, allow)
		if result.TerminalSeen && !committed {
			committed = true
			if !result.Failed && !result.ToolStep {
				rec := result.Record
				rec.Transport = "http_sse"
				rec.OutputTokens, rec.ReasoningTokens = result.OutputTokens, result.ReasoningTokens
				out = append(out, tail.finish(store, rec)...)
			}
			out = append(out, tail.release()...)
		} else if len(out) == 0 && len(tail.pending) > 0 {
			// The read buffer and the fragment scratch space are both reused.
			ev := &tail.pending[len(tail.pending)-1]
			ev.raw = bytes.Clone(block)
			if len(data) > 0 {
				i := bytes.Index(block, data)
				ev.data = ev.raw[i : i+len(data)]
			}
		}
		return emitSSE(w, out)
	}
	for {
		n, err := src.Read(buffer[:])
		if n > 0 {
			if e := sniffer.framer.feed(buffer[:n], emit); e != nil {
				return e
			}
			flush()
		}
		if err != nil {
			left := tail.release()
			if len(sniffer.framer.partial) > 0 {
				left = append(left, replyEvent{raw: sniffer.framer.partial})
			}
			if e := emitSSE(w, left); e != nil {
				return e
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
