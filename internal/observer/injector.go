package observer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

type turnAlertInjector struct {
	kind AlertKind
	text string
}

type replyEvent struct {
	raw, data []byte // same slice on WebSocket, original block and JSON on SSE
}

// Keep only closing events, never the token stream. A later delta supersedes
// a previous segment. Failures, tools and cancellations release the bytes as-is.
type replyTail struct {
	pending   []replyEvent
	size      int
	openID    string
	openIndex int
	blocked   bool
}

func (t *replyTail) release() []replyEvent {
	out := t.pending
	t.pending = nil
	t.size = 0
	return out
}

func (t *replyTail) reset() { *t = replyTail{} }

func assistantMessage(item gjson.Result) bool {
	if item.Get("type").String() != "message" {
		return false
	}
	role, phase := item.Get("role").String(), item.Get("phase").String()
	return (role == "" || role == "assistant") && (phase == "" || phase == "final_answer")
}

func (t *replyTail) push(event replyEvent, typ string, allow bool) []replyEvent {
	closing := false
	switch typ {
	case "response.output_item.added":
		item := gjson.GetBytes(event.data, "item")
		t.blocked = !assistantMessage(item)
		t.openID = item.Get("id").String()
		t.openIndex = int(gjson.GetBytes(event.data, "output_index").Int())
		return append(t.release(), event)
	case "response.output_text.delta", "response.content_part.added":
		return append(t.release(), event)
	case "response.output_item.done":
		item := gjson.GetBytes(event.data, "item")
		if !assistantMessage(item) {
			t.blocked = true
		}
		closing = true
	case "response.output_text.done", "response.content_part.done", "response.completed", "response.done":
		closing = true
	}
	if !allow || t.blocked || len(t.pending) >= 32 || t.size+len(event.raw) > maxSSELineBytes {
		// Never start again halfway through a segment already sent to the client.
		if closing || len(t.pending) > 0 {
			t.blocked = true
		}
		return append(t.release(), event)
	}
	if !closing && len(t.pending) == 0 {
		return []replyEvent{event}
	}
	t.pending = append(t.pending, event)
	t.size += len(event.raw)
	return nil
}

type replyText struct {
	id        string
	out, part int
	text      gjson.Result
	item      gjson.Result
}

// Prefer the last text in the final assistant message. Do not infer an
// assistant role from a tool result, a user message or an intermediate phase.
func messageText(item gjson.Result, out int) (replyText, bool) {
	var target replyText
	if !assistantMessage(item) || !successfulStatus(item.Get("status").String()) || !item.Get("content").IsArray() {
		return target, false
	}
	target = replyText{id: item.Get("id").String(), out: out, item: item}
	i := 0
	item.Get("content").ForEach(func(_, part gjson.Result) bool {
		if part.Get("type").String() == "output_text" {
			target.text, target.part = part.Get("text"), i
		} else {
			target.text = gjson.Result{}
		}
		i++
		return true
	})
	return target, target.text.Type == gjson.String
}

func finalMessage(resp gjson.Result) (replyText, bool) {
	var target replyText
	var ok bool
	index := 0
	resp.Get("output").ForEach(func(_, item gjson.Result) bool {
		if item.Get("type").String() == "message" {
			target, ok = messageText(item, index)
		}
		index++
		return true
	})
	return target, ok
}

func endsInNotice(trimmed, notice string) bool {
	return trimmed == notice || strings.HasSuffix(trimmed, "\n"+notice)
}

func canAppendNotice(text string) bool {
	v := strings.TrimSpace(text)
	if v == "" || json.Valid([]byte(v)) {
		return false
	}
	if endsInNotice(v, DowngradeNotice) || endsInNotice(v, RecoveryNotice) {
		return false
	}
	// An unterminated Markdown block would absorb the footer as literal code.
	if strings.Contains(v, "\x60\x60\x60") || strings.Contains(v, "~~~") {
		var fence string
		for line := range strings.SplitSeq(v, "\n") {
			line = strings.TrimSpace(line)
			if fence != "" {
				if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
					fence = ""
				}
			} else if strings.HasPrefix(line, "\x60\x60\x60") || strings.HasPrefix(line, "~~~") {
				fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
			}
		}
		if fence != "" {
			return false
		}
	}
	_, exists := StripInjectedAlertSuffix(text)
	return !exists
}

// Codex renders streamed deltas, but saves output_item.done as its final
// message. Relays may omit text.done, part.done, or even item.done. Validate
// every representation before adding the notice, then patch them
// consistently. A mismatched or ambiguous tail stays byte-for-byte intact.
type noticePlan struct {
	target      replyText
	slots       []gjson.Result
	restoreItem bool
}

func (t *replyTail) plan() (noticePlan, bool) {
	var plan noticePlan
	if t.blocked || len(t.pending) == 0 {
		return noticePlan{}, false
	}
	plan.slots = make([]gjson.Result, len(t.pending))
	seenItem := false
	for i, e := range t.pending {
		typ := eventType(e.data)
		var target replyText
		var ok bool
		switch typ {
		case "response.output_text.done", "response.content_part.done":
			target = replyText{id: gjson.GetBytes(e.data, "item_id").String(), out: int(gjson.GetBytes(e.data, "output_index").Int()), part: int(gjson.GetBytes(e.data, "content_index").Int())}
			if typ == "response.output_text.done" {
				target.text = gjson.GetBytes(e.data, "text")
			} else if gjson.GetBytes(e.data, "part.type").String() == "output_text" {
				target.text = gjson.GetBytes(e.data, "part.text")
			}
			ok = target.text.Type == gjson.String
		case "response.output_item.done":
			target, ok = messageText(gjson.GetBytes(e.data, "item"), int(gjson.GetBytes(e.data, "output_index").Int()))
			if seenItem {
				return noticePlan{}, false
			}
			seenItem = true
		case "response.completed", "response.done":
			resp := gjson.GetBytes(e.data, "response")
			if resp.Get("output.0").Exists() {
				target, ok = finalMessage(resp)
				plan.restoreItem = !seenItem && t.openID != "" && t.openID == target.id && t.openIndex == target.out
			} else {
				continue
			}
		default:
			continue
		}
		if !ok || !gjson.ValidBytes(e.data) || target.out < 0 || target.part < 0 ||
			(t.openID != "" && target.id != "" && t.openID != target.id) {
			return noticePlan{}, false
		}
		if prev := plan.target; prev.text.Exists() {
			if prev.text.String() != target.text.String() || prev.part != target.part ||
				(prev.id != "" && target.id != "" && prev.id != target.id) ||
				(prev.out != target.out && (prev.id == "" || prev.id != target.id)) {
				return noticePlan{}, false
			}
			target.id = firstNonEmpty(target.id, prev.id)
			target.out = prev.out
		}
		plan.slots[i] = target.text
		plan.target = target
	}
	plan.target.id = firstNonEmpty(plan.target.id, t.openID)
	return plan, canAppendNotice(plan.target.text.String())
}

// Change just the selected JSON string and the top-level sequence number.
// Keep original escaping, numeric lexemes and unrelated fields intact.
func patchClosing(data []byte, slot gjson.Result, suffix []byte, offset int) []byte {
	seq := gjson.GetBytes(data, "sequence_number")
	bump := offset != 0 && seq.Type == gjson.Number
	add := slot.Type == gjson.String
	if !bump && !add {
		return data
	}
	at := slot.Index + len(slot.Raw) - 1
	dst := make([]byte, 0, len(data)+len(suffix)+2)
	start := 0
	patchSeq := func() {
		dst = append(dst, data[start:seq.Index]...)
		dst = strconv.AppendInt(dst, seq.Int()+int64(offset), 10)
		start = seq.Index + len(seq.Raw)
	}
	if bump && (!add || seq.Index < at) {
		patchSeq()
	}
	if add {
		dst = append(dst, data[start:at]...)
		dst = append(dst, suffix...)
		start = at
	}
	if bump && add && seq.Index > at {
		patchSeq()
	}
	return append(dst, data[start:]...)
}

func makeExtra(typ string, fields map[string]any, seq gjson.Result, offset int, sse bool) replyEvent {
	fields["type"] = typ
	if seq.Type == gjson.Number {
		fields["sequence_number"] = seq.Int() + int64(offset)
	}
	data, _ := json.Marshal(fields)
	raw := data
	if sse {
		raw = append([]byte("event: "+typ+"\ndata: "), data...)
		raw = append(raw, '\n', '\n')
	}
	return replyEvent{raw, data}
}

func (plan noticePlan) render(pending []replyEvent, text string, sse bool) []replyEvent {
	target := plan.target
	out := make([]replyEvent, 0, len(pending)+2)
	encoded, _ := json.Marshal(text)
	suffix := encoded[1 : len(encoded)-1]
	offset := 0
	for i, e := range pending {
		slot := plan.slots[i]
		if slot.Exists() && offset == 0 {
			out = append(out, makeExtra("response.output_text.delta", map[string]any{
				"item_id": target.id, "output_index": target.out, "content_index": target.part, "delta": text,
			}, gjson.GetBytes(e.data, "sequence_number"), offset, sse))
			offset++
		}
		if plan.restoreItem && i == len(pending)-1 {
			// Only restore a missing closing event for an already opened,
			// matching message with a complete item in response.output.
			part := slot
			part.Index -= target.item.Index
			item := patchClosing([]byte(target.item.Raw), part, suffix, 0)
			out = append(out, makeExtra("response.output_item.done", map[string]any{
				"item": json.RawMessage(item), "output_index": target.out,
			}, gjson.GetBytes(e.data, "sequence_number"), offset, sse))
			offset++
		}
		data := patchClosing(e.data, slot, suffix, offset)
		if !bytes.Equal(data, e.data) {
			if sse {
				e.raw = bytes.Replace(e.raw, e.data, data, 1)
			} else {
				e.raw = data
			}
			e.data = data
		}
		out = append(out, e)
	}
	return out
}

func (t *replyTail) finish(store *StateStore, rec TurnRecord) []replyEvent {
	if len(t.pending) == 0 {
		store.finishReply(rec, false)
		return nil
	}
	if store.recordIfSilent(rec) {
		return t.release()
	}
	plan, ok := t.plan()
	notice := store.finishTextReply(rec, ok, plan.target.text.String())
	if notice == nil {
		return t.release()
	}
	return plan.render(t.release(), notice.text, rec.Transport == "http_sse")
}

func emitSSE(w http.ResponseWriter, events []replyEvent) error {
	for _, ev := range events {
		if _, err := w.Write(ev.raw); err != nil {
			return err
		}
	}
	if f, ok := w.(http.Flusher); ok && len(events) > 0 {
		f.Flush()
	}
	return nil
}
