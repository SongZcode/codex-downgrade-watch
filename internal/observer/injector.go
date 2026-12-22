package observer

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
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
// narration before a tool call) so repeated AlertStillDown tags wait for the
// final answer instead of spamming every step of a multi-tool coding loop.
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
		if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "item.phase").String()), "commentary") {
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
		if err := json.Unmarshal(payload, &obj); err != nil {
			return nil, payload
		}
		itemID, _ := obj["item_id"].(string)
		outIdx := jsonInt(obj["output_index"])
		contIdx := jsonInt(obj["content_index"])

		// Skip repeating the compact red footer on intermediate "commentary"
		// narration bubbles during multi-step tool loops (initial 🚨 alarm still
		// fires immediately so the user can abort right away!).
		if inj.kind == AlertStillDown && inj.isCommentary(itemID, outIdx) {
			return nil, inj.bumpSeqOnly(payload)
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
		if err := json.Unmarshal(payload, &obj); err != nil {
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
		if err := json.Unmarshal(payload, &obj); err != nil {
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
		if err := json.Unmarshal(payload, &obj); err != nil {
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
	if err := json.Unmarshal(payload, &obj); err != nil {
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

func jsonInt(v any) int {
	switch n := v.(type) {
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
		return r, func() {}, nil
	}
}

// streamHTTPAlertSSE streams an SSE response event-by-event while injecting an
// inline alert right before response.output_text.done (preserving event:/data:
// pairing and flushing every event immediately).
func streamHTTPAlertSSE(w http.ResponseWriter, src io.Reader, sniffer *sseLineSniffer, inj *turnAlertInjector) error {
	flusher, canFlush := w.(http.Flusher)
	br := bufio.NewReaderSize(src, 64*1024)
	var eventLines [][]byte

	flushBlock := func() error {
		if len(eventLines) == 0 {
			return nil
		}
		var dataLines [][]byte
		var otherLines [][]byte
		for _, ln := range eventLines {
			trimmed := bytes.TrimRight(ln, "\r\n")
			if bytes.HasPrefix(trimmed, []byte("data:")) {
				payload := bytes.TrimSpace(trimmed[len("data:"):])
				dataLines = append(dataLines, payload)
			} else {
				otherLines = append(otherLines, ln)
			}
		}
		eventLines = eventLines[:0]

		if len(dataLines) == 0 {
			for _, ln := range otherLines {
				if _, err := w.Write(ln); err != nil {
					return err
				}
			}
			_, err := w.Write([]byte("\n"))
			if err == nil && canFlush {
				flusher.Flush()
			}
			return err
		}

		joinedPayload := bytes.Join(dataLines, []byte("\n"))
		extraFrames, outPayload := inj.ProcessEvent(joinedPayload)
		for _, ef := range extraFrames {
			if _, err := w.Write([]byte("event: response.output_text.delta\ndata: ")); err != nil {
				return err
			}
			if _, err := w.Write(ef); err != nil {
				return err
			}
			if _, err := w.Write([]byte("\n\n")); err != nil {
				return err
			}
		}
		for _, ln := range otherLines {
			if _, err := w.Write(ln); err != nil {
				return err
			}
		}
		if _, err := w.Write([]byte("data: ")); err != nil {
			return err
		}
		if _, err := w.Write(outPayload); err != nil {
			return err
		}
		if _, err := w.Write([]byte("\n\n")); err != nil {
			return err
		}
		if canFlush {
			flusher.Flush()
		}
		return nil
	}

	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			if sniffer != nil {
				_, _ = sniffer.Write(line)
			}
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(trimmed) == 0 {
				if err := flushBlock(); err != nil {
					return err
				}
			} else {
				cp := make([]byte, len(line))
				copy(cp, line)
				eventLines = append(eventLines, cp)
			}
		}
		if readErr != nil {
			if len(eventLines) > 0 {
				_ = flushBlock()
			}
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}
