package observer

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Exact prefixes of inline alert footers injected by codex-downgrade-watch.
// We strip these from outgoing assistant history messages before forwarding
// requests upstream so injected alerts consume 0 follow-up context tokens and
// models never echo or hallucinate alert banners.
var alertBlockPrefixes = []string{
	"\n\n> ⚠️ **【信号提醒】** ",
	"\n\n> ⚠️ **【信号提醒·演练】** ",
	"\n\n> 🟢 **【信号恢复】** ",
	"\n\n> 🟢 **【信号恢复·演练】** ",
	"\n\n> ⚠️ **【模型名称不一致】** ",
	"\n\n> ℹ️ **【检测信息不足】** ",
	"\n\n---\n> 🚨 **【降智警报",
	"\n\n> 🔴 *仍处于降智状态（已持续 ",
	"\n\n---\n> 🔴 **【仍未恢复",
	"\n\n---\n> 🎉 **【已恢复正常",
	"\n\n> 🛡️ *Codex 降智检测已生效",
	"\n\n---\n> ℹ️ **【降智检测提示】",
	"\n\n> ⚠️ *刚才这轮疑似命中了中转池里的降智号",
}

// Fast-path ASCII/UTF-8 byte needles to avoid JSON parsing on 99.9% of requests
// that contain no injected alerts.
var alertByteNeedles = [][]byte{
	[]byte("【信号提醒"), []byte("【信号恢复"), []byte("【模型名称不一致】"), []byte("【检测信息不足】"),
	[]byte("【降智警报"),
	[]byte("仍处于降智状态（已持续 "),
	[]byte("【仍未恢复"),
	[]byte("【已恢复正常"),
	[]byte("Codex 降智检测已生效"),
	[]byte("【降智检测提示】"),
	[]byte("刚才这轮疑似命中了中转池里的降智号"),
}

func mayContainInjectedAlert(raw []byte) bool {
	for _, needle := range alertByteNeedles {
		if bytes.Contains(raw, needle) {
			return true
		}
	}
	return false
}

// StripInjectedAlertSuffix removes any trailing codex-downgrade-watch inline
// alert block appended to an assistant message, preserving all real model output.
func StripInjectedAlertSuffix(text string) (string, bool) {
	if text == "" {
		return text, false
	}
	changed := false
	cur := text
	for {
		trimmed := false
		for _, prefix := range alertBlockPrefixes {
			idx := strings.LastIndex(cur, prefix)
			if idx < 0 {
				continue
			}
			// Only strip when the marker begins the trailing alert footer (no
			// unrelated multi-paragraph prose after it).
			tail := cur[idx+len(prefix):]
			if !strings.Contains(tail, "\n\n") {
				cur = cur[:idx]
				changed = true
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	return cur, changed
}

// StripAlertsFromRequestJSON strips previously injected inline alert tails from
// assistant messages inside an outgoing OpenAI Responses / Chat request payload.
// Fast-paths with zero allocations when no alert marker bytes exist.
func StripAlertsFromRequestJSON(raw []byte) ([]byte, bool) {
	if len(raw) == 0 || !mayContainInjectedAlert(raw) {
		return raw, false
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || !json.Valid(raw) {
		return raw, false
	}
	modified := false
	if input, ok := doc["input"].([]any); ok {
		if stripAlertsFromItems(input) {
			modified = true
		}
	}
	if msgs, ok := doc["messages"].([]any); ok {
		if stripAlertsFromItems(msgs) {
			modified = true
		}
	}
	if !modified {
		return raw, false
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw, false
	}
	return out, true
}

func stripAlertsFromItems(items []any) bool {
	modified := false
	for _, elem := range items {
		obj, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		role, _ := obj["role"].(string)
		// Only scrub assistant messages (never alter a user's own message if they
		// manually pasted an alert banner to ask about it!).
		if role != "" && !strings.EqualFold(role, "assistant") {
			continue
		}
		if s, ok := obj["content"].(string); ok {
			if cleaned, ch := StripInjectedAlertSuffix(s); ch {
				obj["content"] = cleaned
				modified = true
			}
			continue
		}
		parts, ok := obj["content"].([]any)
		if !ok {
			continue
		}
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			pt, _ := pm["type"].(string)
			if role == "" && pt != "output_text" {
				continue
			}
			if txt, ok := pm["text"].(string); ok {
				if cleaned, ch := StripInjectedAlertSuffix(txt); ch {
					pm["text"] = cleaned
					modified = true
				}
			}
		}
	}
	return modified
}
