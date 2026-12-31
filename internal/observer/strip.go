package observer

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// Exact prefixes of inline alert footers injected by codex-downgrade-watch.
// We strip these from outgoing assistant history messages before forwarding
// requests upstream so injected alerts consume 0 follow-up context tokens and
// models never echo or hallucinate alert banners.
var alertBlockPrefixes = []string{
	"\n\n> ⚠️ *降智已持续 ",
	"\n\n> ⚠️ *仍疑似降智，已持续 ",
	"\n\n> ⚠️ **【信号提醒】** ",
	"\n\n> ⚠️ **【信号提醒·演练】** ",
	"\n\n> 🟢 **【信号恢复】** ",
	"\n\n> 🟢 **【信号恢复·演练】** ",
	"\n\n> ⚠️ **【模型名称不一致】** ",
	"\n\n> ℹ️ **【检测信息不足】** ",
	"\n\n---\n> 🚨 **【降智警报",
	"\n\n> 🔴 *仍处于降智状态（已持续 ",
	"\n\n> ⚠️ *仍未观察到安全缓冲（已持续 ",
	"\n\n---\n> 🔴 **【仍未恢复",
	"\n\n---\n> 🎉 **【已恢复正常",
	"\n\n> 🛡️ *Codex 降智检测已生效",
	"\n\n---\n> ℹ️ **【降智检测提示】",
	"\n\n> ⚠️ *刚才这轮疑似命中了中转池里的降智号",
}

// Only strip exact notices, including those in conversations started before v1.7.4.
// Legacy text is input-only. It must never be used to compose a new alert.
var alertSuffixes = [...]string{
	downgradeFooter, recoveredFooter,
	simMissingFooter, simStillFooter, simRecoveredFooter,
	"\n\n> ⚠️ **已检测到降智** · 连续两轮异常。",
	"\n\n> ⚠️ **已检测到降智** · 返回型号低于所选型号。",
	"\n\n> ✅ **已恢复正常**",
	"\n\n> ⚠️ **疑似降智** · 已连续两轮检测到异常。",
	"\n\n> ⚠️ **疑似降智** · 返回的模型可能低于所选型号。",
	"\n\n> ✅ **暂未发现降智** · 本轮已恢复正常。",
	"\n\n> ⚠️ **疑似降智（演练）** · 这只是提醒预览。",
	"\n\n> ⚠️ **仍疑似降智（演练）** · 这只是提醒预览。",
	"\n\n> ✅ **暂未发现降智（演练）** · 这只是提醒预览。",
}

// New notices are plain Markdown. Older versions used quoted lines. JSON
// encoders may escape either symbol, line breaks or the quote marker.
func mayContainInjectedAlert(raw []byte) bool {
	if bytes.IndexByte(raw, '\\') < 0 {
		return false
	}
	if bytes.Contains(raw, []byte(`\n\n⚠`)) || bytes.Contains(raw, []byte(`\n\n✅`)) || bytes.Contains(raw, []byte(`\n\n>`)) || bytes.Contains(raw, []byte(`---\n>`)) {
		return true
	}
	return bytes.Contains(raw, []byte(`\u2705`)) || bytes.Contains(raw, []byte(`\u26a0`)) || bytes.Contains(raw, []byte(`\u26A0`)) ||
		bytes.Contains(raw, []byte(`\u003`)) || bytes.Contains(raw, []byte(`\u000`))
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
		for _, footer := range alertSuffixes {
			if before, ok := strings.CutSuffix(cur, footer); ok {
				cur = before
				changed = true
				trimmed = true
				break
			}
		}
		if trimmed {
			continue
		}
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
	var out []byte
	cursor := 0
	replace := func(quoted []byte, start int) {
		if len(quoted) == 0 || quoted[0] != '"' || !mayContainInjectedAlert(quoted) {
			return
		}
		var text string
		if json.Unmarshal(quoted, &text) != nil {
			return
		}
		plain, changed := StripInjectedAlertSuffix(text)
		if !changed {
			return
		}
		encoded, err := json.Marshal(plain)
		if err != nil {
			return
		}
		if out == nil {
			out = make([]byte, 0, len(raw))
		}
		out = append(out, raw[cursor:start]...)
		out = append(out, encoded...)
		cursor = start + len(quoted)
	}
	jsonChildren(raw, func(key string, items []byte, offset int) {
		if (key != "input" && key != "messages") || items[0] != '[' {
			return
		}
		jsonChildren(items, func(_ string, item []byte, idx int) {
			if item[0] != '{' || !mayContainInjectedAlert(item) {
				return
			}
			var content []byte
			var pos int
			var assistant, hasRole, ambiguous bool
			jsonChildren(item, func(k string, v []byte, i int) {
				switch k {
				case "role":
					ambiguous = ambiguous || hasRole
					hasRole = true
					assistant = strings.EqualFold(requestString(v), "assistant")
				case "content":
					ambiguous = ambiguous || content != nil
					content = v
					pos = offset + idx + i
				}
			})
			if ambiguous || (hasRole && !assistant) || len(content) == 0 {
				return
			}
			if content[0] == '"' && assistant {
				replace(content, pos)
				return
			}
			if content[0] != '[' {
				return
			}
			jsonChildren(content, func(_ string, part []byte, partAt int) {
				if part[0] != '{' || !mayContainInjectedAlert(part) {
					return
				}
				var value []byte
				var at int
				var typ string
				jsonChildren(part, func(k string, v []byte, i int) {
					switch k {
					case "type":
						typ = requestString(v)
					case "text":
						value = v
						at = pos + partAt + i
					}
				})
				if typ == "output_text" || (assistant && (typ == "text" || typ == "")) {
					replace(value, at)
				}
			})
		})
	})
	// Preserve formatting, numeric lexemes and escaping outside edited fields.
	if out == nil || !gjson.ValidBytes(raw) {
		return raw, false
	}
	return append(out, raw[cursor:]...), true
}
