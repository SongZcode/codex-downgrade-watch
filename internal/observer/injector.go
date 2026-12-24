package observer

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

// turnAlertInjector appends a one-line inline alert banner to the end of an
// assistant's final output_text message across both WebSocket v2 frames and
// HTTP SSE events while keeping sequence_number strictly monotonic and leaving
// tool-call turns completely untouched.
type turnAlertInjector struct {
	kind             AlertKind
	text             string
	injected         bool
	injectedItemID   string
	injectedOutIdx   int
	injectedContIdx  int
	seqOffset        int
	commentaryItems  map[string]bool
	commentaryOutIdx map[int]bool
}

func newTurnAlertInjector(kind AlertKind, text string) *turnAlertInjector {
	if kind == AlertNone || text == "" {
		return nil
	}
	return &turnAlertInjector{
		kind:             kind,
		text:             text,
		commentaryItems:  map[string]bool{},
		commentaryOutIdx: map[int]bool{},
	}
}

// MarkCommentary records a message item whose phase is "commentary" (intermediate
// narration before a tool call) so only final answers receive notices.
func (inj *turnAlertInjector) MarkCommentary(itemID string, outIdx int) {
	if inj == nil {
		return
	}
	if itemID != "" {
		if inj.commentaryItems == nil {
			inj.commentaryItems = map[string]bool{}
		}
		inj.commentaryItems[itemID] = true
	}
	if outIdx >= 0 {
		if inj.commentaryOutIdx == nil {
			inj.commentaryOutIdx = map[int]bool{}
		}
		inj.commentaryOutIdx[outIdx] = true
	}
}

func (inj *turnAlertInjector) isCommentary(itemID string, outIdx int) bool {
	if inj == nil {
		return false
	}
	if itemID != "" && inj.commentaryItems[itemID] {
		return true
	}
	return inj.commentaryOutIdx[outIdx]
}

func (inj *turnAlertInjector) Injected() bool {
	return inj != nil && inj.injected
}

// ProcessEvent inspects a single OpenAI Responses event JSON payload.
// It returns optional synthetic frames to emit BEFORE outPayload (specifically
// a response.output_text.delta carrying the alert text right before
// response.output_text.done) and the possibly patched outPayload.
func (inj *turnAlertInjector) ProcessEvent(payload []byte) (extraFrames [][]byte, outPayload []byte) {
	if inj == nil || inj.text == "" || len(payload) == 0 {
		return nil, payload
	}
	et := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
	if et == "" {
		return nil, payload
	}

	switch et {
	case "response.output_item.added":
		if gjson.GetBytes(payload, "item.phase").String() == "commentary" {
			itemID := strings.TrimSpace(gjson.GetBytes(payload, "item.id").String())
			outIdx := -1
			if oi := gjson.GetBytes(payload, "output_index"); oi.Exists() {
				outIdx = int(oi.Int())
			}
			inj.MarkCommentary(itemID, outIdx)
		}
		if inj.injected && inj.seqOffset > 0 {
			return nil, inj.bumpSeqOnly(payload)
		}
		return nil, payload

	case "response.output_text.done":
		if inj.injected {
			return nil, inj.bumpSeqOnly(payload)
		}
		var obj map[string]any
		if err := decodeEvent(payload, &obj); err != nil {
			return nil, payload
		}
		itemID, _ := obj["item_id"].(string)
		outIdx := jsonInt(obj["output_index"])
		contIdx := jsonInt(obj["content_index"])

		// Never append prose to commentary, JSON, or a structured result.
		if inj.isCommentary(itemID, outIdx) {
			return nil, payload
		}
		if !canAppendNotice(payload) {
			return nil, payload
		}
		deltaObj := map[string]any{
			"type":          "response.output_text.delta",
			"item_id":       itemID,
			"output_index":  outIdx,
			"content_index": contIdx,
			"delta":         inj.text,
		}
		if seqVal, hasSeq := obj["sequence_number"]; hasSeq {
			seq := jsonInt(seqVal)
			deltaObj["sequence_number"] = seq + inj.seqOffset
			inj.seqOffset++
			obj["sequence_number"] = seq + inj.seqOffset
		}
		if origText, ok := obj["text"].(string); ok {
			obj["text"] = origText + inj.text
		}

		deltaBytes, err1 := json.Marshal(deltaObj)
		doneBytes, err2 := json.Marshal(obj)
		if err1 != nil || err2 != nil {
			return nil, payload
		}
		inj.injected = true
		inj.injectedItemID = itemID
		inj.injectedOutIdx = outIdx
		inj.injectedContIdx = contIdx
		return [][]byte{deltaBytes}, doneBytes

	case "response.content_part.done":
		if !inj.injected {
			return nil, payload
		}
		var obj map[string]any
		if err := decodeEvent(payload, &obj); err != nil {
			return nil, payload
		}
		bumpSeqInMap(obj, inj.seqOffset)
		if jsonInt(obj["output_index"]) == inj.injectedOutIdx && jsonInt(obj["content_index"]) == inj.injectedContIdx {
			if part, ok := obj["part"].(map[string]any); ok {
				if pt, _ := part["type"].(string); pt == "output_text" {
					if orig, ok := part["text"].(string); ok {
						part["text"] = orig + inj.text
					}
				}
			}
		}
		patched, err := json.Marshal(obj)
		if err != nil {
			return nil, payload
		}
		return nil, patched

	case "response.output_item.done":
		if !inj.injected {
			return nil, payload
		}
		var obj map[string]any
		if err := decodeEvent(payload, &obj); err != nil {
			return nil, payload
		}
		bumpSeqInMap(obj, inj.seqOffset)
		if jsonInt(obj["output_index"]) == inj.injectedOutIdx {
			if item, ok := obj["item"].(map[string]any); ok {
				appendAlertToMessageItem(item, inj.injectedContIdx, inj.text)
			}
		}
		patched, err := json.Marshal(obj)
		if err != nil {
			return nil, payload
		}
		return nil, patched

	case "response.completed", "response.incomplete", "response.done":
		if !inj.injected {
			return nil, payload
		}
		var obj map[string]any
		if err := decodeEvent(payload, &obj); err != nil {
			return nil, payload
		}
		bumpSeqInMap(obj, inj.seqOffset)
		if respObj, ok := obj["response"].(map[string]any); ok {
			appendAlertToResponseObject(respObj, inj.injectedItemID, inj.injectedOutIdx, inj.injectedContIdx, inj.text)
		}
		patched, err := json.Marshal(obj)
		if err != nil {
			return nil, payload
		}
		return nil, patched

	default:
		if inj.injected && inj.seqOffset > 0 {
			return nil, inj.bumpSeqOnly(payload)
		}
		return nil, payload
	}
}

func (inj *turnAlertInjector) bumpSeqOnly(payload []byte) []byte {
	if inj.seqOffset == 0 || !gjson.GetBytes(payload, "sequence_number").Exists() {
		return payload
	}
	var obj map[string]any
	if err := decodeEvent(payload, &obj); err != nil {
		return payload
	}
	bumpSeqInMap(obj, inj.seqOffset)
	patched, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return patched
}

func bumpSeqInMap(obj map[string]any, offset int) {
	if offset == 0 {
		return
	}
	if seqVal, exists := obj["sequence_number"]; exists {
		obj["sequence_number"] = jsonInt(seqVal) + offset
	}
}

func decodeEvent(payload []byte, obj *map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	return dec.Decode(obj)
}

func jsonInt(v any) int {
	switch n := v.(type) {
	case json.Number:
		value, _ := n.Int64()
		return int(value)
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func appendAlertToMessageItem(item map[string]any, contIdx int, alertText string) bool {
	contents, ok := item["content"].([]any)
	if !ok || len(contents) == 0 {
		return false
	}
	if contIdx >= 0 && contIdx < len(contents) {
		if part, ok := contents[contIdx].(map[string]any); ok {
			if pt, _ := part["type"].(string); pt == "output_text" {
				if orig, ok := part["text"].(string); ok {
					part["text"] = orig + alertText
					return true
				}
			}
		}
	}
	for i := len(contents) - 1; i >= 0; i-- {
		if part, ok := contents[i].(map[string]any); ok {
			if pt, _ := part["type"].(string); pt == "output_text" {
				if orig, ok := part["text"].(string); ok {
					part["text"] = orig + alertText
					return true
				}
			}
		}
	}
	return false
}

func appendAlertToResponseObject(respObj map[string]any, itemID string, outIdx, contIdx int, alertText string) bool {
	outputs, ok := respObj["output"].([]any)
	if !ok || len(outputs) == 0 {
		return false
	}
	if outIdx >= 0 && outIdx < len(outputs) {
		if item, ok := outputs[outIdx].(map[string]any); ok {
			if id, _ := item["id"].(string); itemID == "" || id == itemID {
				if appendAlertToMessageItem(item, contIdx, alertText) {
					return true
				}
			}
		}
	}
	for i := len(outputs) - 1; i >= 0; i-- {
		item, ok := outputs[i].(map[string]any)
		if !ok {
			continue
		}
		if itemID != "" {
			if id, _ := item["id"].(string); id != itemID {
				continue
			}
		}
		if typ, _ := item["type"].(string); typ == "message" {
			if appendAlertToMessageItem(item, contIdx, alertText) {
				return true
			}
		}
	}
	return false
}

// openDecompressedReader wraps r in a streaming decompressor when contentEncoding
// is gzip, zstd, br, or deflate. Returns a cleanup func (always safe to call).
func openDecompressedReader(r io.Reader, contentEncoding string) (io.Reader, func(), error) {
	enc := strings.ToLower(strings.TrimSpace(contentEncoding))
	if idx := strings.LastIndex(enc, ","); idx >= 0 {
		enc = strings.TrimSpace(enc[idx+1:])
	}
	switch enc {
	case "", "identity":
		return r, func() {}, nil
	case "gzip", "x-gzip":
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, func() {}, err
		}
		return gz, func() { _ = gz.Close() }, nil
	case "zstd":
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, func() {}, err
		}
		return zr, func() { zr.Close() }, nil
	case "br":
		return brotli.NewReader(r), func() {}, nil
	case "deflate":
		head := make([]byte, 2)
		n, err := io.ReadFull(r, head)
		if n == 0 && err != nil {
			return nil, func() {}, err
		}
		combined := io.MultiReader(bytes.NewReader(head[:n]), r)
		if zr, zErr := zlib.NewReader(combined); zErr == nil {
			return zr, func() { _ = zr.Close() }, nil
		}
		fr := flate.NewReader(io.MultiReader(bytes.NewReader(head[:n]), r))
		return fr, func() { _ = fr.Close() }, nil
	default:
		return nil, func() {}, fmt.Errorf("unsupported content encoding %q", enc)
	}
}

// Hold only the closing events after the last text delta. The terminal event
// may still report a tool call, a failure or a previously absent header.
// Pass oversized tails through without a notice. Never hold token deltas.
type replyEvent struct {
	raw, data []byte // same slice on WebSocket, original block and JSON on SSE
}

type replyTail struct {
	pending          []replyEvent
	size             int
	commentaryItems  map[string]bool
	commentaryOutIdx map[int]bool
}

func (t *replyTail) markCommentary(itemID string, outIdx int) {
	if itemID != "" {
		if t.commentaryItems == nil {
			t.commentaryItems = map[string]bool{}
		}
		t.commentaryItems[itemID] = true
	}
	if outIdx >= 0 {
		if t.commentaryOutIdx == nil {
			t.commentaryOutIdx = map[int]bool{}
		}
		t.commentaryOutIdx[outIdx] = true
	}
}

func (t *replyTail) isCommentaryEvent(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	itemID := strings.TrimSpace(gjson.GetBytes(data, "item_id").String())
	if itemID != "" && t.commentaryItems[itemID] {
		return true
	}
	if oi := gjson.GetBytes(data, "output_index"); oi.Exists() && t.commentaryOutIdx[int(oi.Int())] {
		return true
	}
	return false
}

func (t *replyTail) applyCommentaryTo(inj *turnAlertInjector) {
	if inj == nil {
		return
	}
	for id := range t.commentaryItems {
		inj.MarkCommentary(id, -1)
	}
	for idx := range t.commentaryOutIdx {
		inj.MarkCommentary("", idx)
	}
}

func canAppendNotice(data []byte) bool {
	text := gjson.GetBytes(data, "text")
	if text.Type != gjson.String {
		return false
	}
	v := strings.TrimSpace(text.String())
	return v != "" && !json.Valid([]byte(v)) && !strings.HasPrefix(v, "\x60\x60\x60") && !strings.HasPrefix(v, "~~~")
}

func (t *replyTail) release() []replyEvent {
	out := t.pending
	t.pending = nil
	t.size = 0
	return out
}

func (t *replyTail) reset() {
	*t = replyTail{}
}

func (t *replyTail) push(event replyEvent, typ string, allow bool) []replyEvent {
	if typ == "response.output_item.added" && gjson.GetBytes(event.data, "item.phase").String() == "commentary" {
		itemID := strings.TrimSpace(gjson.GetBytes(event.data, "item.id").String())
		outIdx := -1
		if oi := gjson.GetBytes(event.data, "output_index"); oi.Exists() {
			outIdx = int(oi.Int())
		}
		t.markCommentary(itemID, outIdx)
	}
	if !allow || typ == "response.output_text.delta" || typ == "response.output_item.added" ||
		len(t.pending) >= 32 || t.size+len(event.raw) > maxSSELineBytes {
		return append(t.release(), event)
	}
	if len(t.pending) == 0 && (typ != "response.output_text.done" || t.isCommentaryEvent(event.data) || !canAppendNotice(event.data)) {
		return []replyEvent{event}
	}
	t.pending = append(t.pending, event)
	t.size += len(event.raw)
	return nil
}

// Original SSE blocks (including id, comments and CRLF) are forwarded verbatim
// unless we actually patch a JSON data field.
func emitSSE(w http.ResponseWriter, events []replyEvent, inj *turnAlertInjector) error {
	for _, ev := range events {
		raw := ev.raw
		if inj != nil && len(ev.data) > 0 {
			extra, out := inj.ProcessEvent(ev.data)
			for _, ef := range extra {
				if _, err := w.Write(append(append([]byte("event: response.output_text.delta\ndata: "), ef...), '\n', '\n')); err != nil {
					return err
				}
			}
			if !bytes.Equal(ev.data, out) {
				raw = bytes.Replace(raw, ev.data, out, 1)
			}
		}
		if _, err := w.Write(raw); err != nil {
			return err
		}
	}
	if f, ok := w.(http.Flusher); ok && len(events) > 0 {
		f.Flush()
	}
	return nil
}

func streamHTTPAlertSSE(w http.ResponseWriter, src io.Reader, sniffer *sseLineSniffer, store *StateStore) error {
	br := bufio.NewReaderSize(src, 64*1024)
	var tail replyTail
	var block, data []byte
	var multiple, committed, passthrough bool
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = sniffer.Write(line)
			part := bytes.TrimRight(line, "\r\n")
			block = append(block, line...)
			if bytes.HasPrefix(part, []byte("data:")) {
				if data != nil {
					multiple = true
				}
				data = bytes.TrimSpace(part[len("data:"):])
			}
			if len(block) > maxSSELineBytes {
				passthrough = true
			}
			if len(part) == 0 || passthrough {
				result := &sniffer.res
				typ := gjson.GetBytes(data, "type").String()
				allowed := !result.ToolStep && !result.Failed && !multiple && !committed && !passthrough
				out := tail.push(replyEvent{block, data}, typ, allowed)
				var inj *turnAlertInjector
				if result.TerminalSeen && !committed {
					committed = true
					if !result.Failed && !result.ToolStep {
						rec := result.Record
						rec.OutputTokens, rec.ReasoningTokens = result.OutputTokens, result.ReasoningTokens
						inj = store.finishReply(rec, len(tail.pending) > 0)
						tail.applyCommentaryTo(inj)
					}
					out = append(out, tail.release()...)
				}
				if e := emitSSE(w, out, inj); e != nil {
					return e
				}
				block, data, multiple = nil, nil, false
				if len(part) == 0 {
					passthrough = false
				}
			}
		}
		if err != nil {
			// Incomplete blocks are not committed as a successful response.
			left := tail.release()
			if len(block) > 0 {
				left = append(left, replyEvent{raw: block})
			}
			if e := emitSSE(w, left, nil); e != nil {
				return e
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
