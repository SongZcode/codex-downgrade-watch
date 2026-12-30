package observer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const sampleFooter = "\n\n> ⚠️ **【信号提醒】** 连续多轮未收到安全缓冲字段，可能与路由或转发有关，尚不能确认模型切换。"

func TestRequestSplicingAndEscapes(t *testing.T) {
	f, _ := json.Marshal("完成" + sampleFooter)
	original := strings.ReplaceAll(` { "input" : [
		{"role":"user","content":@},
		{"role":"user","role":"assistant","content":@},
		{"content":@},
		{"role":"assistant","content":[{"type":"input_text","text":@},{"type":"output_text","text":@}]},
		{"content":@,"role":"assistant"}],
		"messages":[{"role":"assistant","content":@}],
		"previous_response_id":"large", "some_number":1000000000000000001234.00,
		"\u006dodel":"gpt-6.3", "reasoning":{"effort":"disabled"}, "text":{"format":{"type":"json_schema"}}
	} `, "@", string(f))
	info := inspectRequest([]byte(original), "")
	if info.model != "gpt-6.3" || info.effort != "disabled" || !info.structured {
		t.Fatal(info)
	}
	got, ok := StripAlertsFromRequestJSON([]byte(original))
	if !ok || !json.Valid(got) || !bytes.Contains(got, []byte(`"some_number":1000000000000000001234.00`)) || bytes.Count(got, f) != 4 {
		t.Fatal("unexpected changes", string(got))
	}
	for _, key := range []string{"input.3.content.1.text", "input.4.content", "messages.0.content"} {
		if gjson.GetBytes(got, key).String() != "完成" {
			t.Fatal("not stripped", key)
		}
	}
	if _, modified := StripAlertsFromRequestJSON(got); modified {
		t.Fatal("scrubbing must be idempotent")
	}
	for _, malformed := range []string{original + " extra", original + "{}", original[:len(original)-5]} {
		raw, ok := StripAlertsFromRequestJSON([]byte(malformed))
		if ok || string(raw) != malformed {
			t.Fatal("modified malformed request")
		}
	}
}

func TestRequestUnknownLengthAndZstdWorkspace(t *testing.T) {
	for _, ce := range []string{"", "zstd", "gzip", "br", "deflate"} {
		for _, withFooter := range []bool{false, true} {
			text := strings.Repeat("你好 \"\\\" []\n", 1800)
			if withFooter {
				text += sampleFooter
			}
			q, _ := json.Marshal(text)
			raw := []byte(`{"input":[{"role":"assistant","content":` + string(q) + `}],"model":"gpt-6.3","client_metadata":{"turn_id":"never-persist"},"response_format":"text"}`)
			if ce != "" {
				raw = encoded(t, raw, ce)
			}
			r := httptest.NewRequest(http.MethodPost, "http://localhost/responses", bytes.NewReader(raw))
			r.ContentLength = -1
			r.Header.Set("Content-Encoding", ce)
			info, body, n, changed, err := inspectAndSanitizeRequest(r, maxModelPeekBytes)
			if err != nil || info.model != "gpt-6.3" || info.structured || info.turnKey == "" || changed != withFooter {
				t.Fatal(ce, info, err)
			}
			sent, _ := io.ReadAll(body)
			if int64(len(sent)) != n || (!changed && !bytes.Equal(raw, sent)) || changed && gjson.GetBytes(sent, "input.0.content").String() != strings.TrimSuffix(text, sampleFooter) {
				t.Fatal("corrupt outgoing body", ce)
			}
		}
	}
	r := httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(strings.Repeat("x", 2000)))
	r.ContentLength = -1
	_, replay, _, changed, err := inspectAndSanitizeRequest(r, 500)
	raw, _ := io.ReadAll(replay)
	if changed || err != nil || len(raw) != 2000 {
		t.Fatal("truncated chunked request")
	}
}

func FuzzAssistantHistory(f *testing.F) {
	for _, seed := range []string{"", "你好", "a\\\\b\"e", "}]\\\"input\"", "\r\n> ✅", "📝\n\n> example"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 64<<10 {
			return
		}
		body, err := json.Marshal(map[string]any{
			"input": []any{map[string]string{"role": "user", "content": text + sampleFooter}, map[string]string{"role": "assistant", "content": text + sampleFooter}},
			"model": "gpt-6.3", "reasoning": map[string]string{"effort": "high"},
			"client_metadata": map[string]string{"turn_id": "turn"},
		})
		if err != nil {
			t.Fatal(err)
		}
		info := inspectRequest(body, "")
		if info.model != "gpt-6.3" || info.effort != "high" || info.structured || info.turnKey == "" {
			t.Fatal("input changed the top-level attributes")
		}
		clean, changed := StripAlertsFromRequestJSON(body)
		if !changed || !json.Valid(clean) {
			t.Fatal("history invalid")
		}
		if gjson.GetBytes(clean, "input.0.content").String() != gjson.GetBytes(body, "input.0.content").String() {
			t.Fatal("user text changed")
		}
		want, _ := StripInjectedAlertSuffix(gjson.GetBytes(body, "input.1.content").String())
		if gjson.GetBytes(clean, "input.1.content").String() != want {
			t.Fatal("incorrect assistant text")
		}
		// Arbitrary damaged input is always forwarded untouched.
		raw := []byte(text)
		if !json.Valid(raw) {
			if got, changed := StripAlertsFromRequestJSON(raw); changed || !bytes.Equal(got, raw) {
				t.Fatal("rewrote broken document")
			}
		}
	})
}
