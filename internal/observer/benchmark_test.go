package observer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Use the same drivers on old and new code. Neither the upstream nor the
// browser is timed here: measure only the observer's own work.
type benchmarkWriter struct {
	h      http.Header
	n      int
	status int
}

func (w *benchmarkWriter) Header() http.Header               { return w.h }
func (w *benchmarkWriter) WriteHeader(status int)            { w.status = status }
func (w *benchmarkWriter) Write(p []byte) (int, error)       { w.n += len(p); return len(p), nil }
func (w *benchmarkWriter) WriteString(p string) (int, error) { w.n += len(p); return len(p), nil }
func (w *benchmarkWriter) Flush()                            {}

func benchmarkRecord(account int) TurnRecord {
	return TurnRecord{
		AccountKey: fmt.Sprintf("acct_%010x", account), Transport: "websocket",
		RequestedModel: "gpt-6.3", ResponseModel: "gpt-6.3", ReasoningEffort: "disabled",
		Upstream: "chatgpt.com", Path: "/backend-api/codex/responses", HTTPStatus: 101,
		MetadataObserved: true, MetadataFrames: 2, Signal: SignalOn, SignalValues: 1,
		TurnStateObserved: true, PlanType: "team", Quota5hPercent: "34", Quota7dPercent: "51",
		OutputTokens: 1507, ReasoningTokens: 328,
	}
}

func benchmarkStore(b *testing.B, accounts int, disk bool) *StateStore {
	b.Helper()
	s, err := NewStateStore("", "127.0.0.1:18765", "https://chatgpt.com/backend-api/codex")
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < accounts; i++ {
		r := benchmarkRecord(i)
		if accounts == 1 {
			r.AccountKey = DefaultAccountKey
		}
		for j := 0; j < MaxRecordedTurns; j++ {
			r.Timestamp = time.Now().UTC().Add(time.Duration(j-100) * time.Minute).Format(time.RFC3339)
			s.finishReply(r, false)
		}
	}
	if disk {
		s.path = filepath.Join(b.TempDir(), "state.json")
	}
	if closer, ok := any(s).(io.Closer); ok {
		b.Cleanup(func() { _ = closer.Close() })
	}
	s.SetAppVersion("benchmark")
	return s
}

func BenchmarkCommit(b *testing.B) {
	for _, n := range []int{1, 32} {
		b.Run(fmt.Sprintf("accounts=%d", n), func(b *testing.B) {
			s := benchmarkStore(b, n, true)
			rec := benchmarkRecord(n - 1)
			if n == 1 {
				rec.AccountKey = DefaultAccountKey
			}
			b.ReportAllocs()
			for b.Loop() {
				s.finishReply(rec, true)
			}
			if _, err := LoadSnapshot(s.path); err != nil {
				b.Fatal(err)
			}
		})
	}
}

func BenchmarkControl(b *testing.B) {
	for _, n := range []int{1, 32} {
		b.Run(fmt.Sprintf("accounts=%d", n), func(b *testing.B) {
			s := benchmarkStore(b, n, false)
			p, err := NewProxy(s.snapshot.UpstreamURL, s)
			if err != nil {
				b.Fatal(err)
			}
			for _, op := range []string{"health", "status", "dashboard", "poll"} {
				b.Run(op, func(b *testing.B) {
					target := "status"
					if op == "health" {
						target = "health"
					}
					if op == "poll" {
						target = "status?format=json&view=dashboard"
					}
					r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18765"+ControlPrefix+target, nil)
					if op == "dashboard" {
						r.Header.Set("Accept", "text/html")
					}
					// net/http implicitly writes 200 on the first Write.
					w := &benchmarkWriter{h: make(http.Header), status: http.StatusOK}
					p.ServeHTTP(w, r)
					if w.status != 200 || w.n == 0 {
						b.Fatalf("empty %d", w.status)
					}
					if op == "poll" && w.h.Get("ETag") != "" {
						r.Header.Set("If-None-Match", w.h.Get("ETag"))
					}
					b.ReportAllocs()
					for b.Loop() {
						clear(w.h)
						w.n = 0
						p.ServeHTTP(w, r)
					}
					if w.status != 200 && w.status != 304 {
						b.Fatal(w.status)
					}
					b.ReportMetric(float64(w.n), "body-B/op")
				})
			}
		})
	}
}

func BenchmarkSSE(b *testing.B) {
	var stream bytes.Buffer
	for i := 0; i < 2048; i++ {
		fmt.Fprintf(&stream, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":%d,\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"继续\"}\n\n", i)
	}
	stream.WriteString("event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"item_id\":\"msg_1\",\"text\":\"正常回复\"}\n\n")
	stream.WriteString("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"gpt-6.3\",\"usage\":{\"output_tokens\":2048}}}\n\n")
	rec := benchmarkRecord(0)
	rec.Transport = "http_sse"
	w := &benchmarkWriter{h: make(http.Header)}
	s, _ := NewStateStore("", "", "")
	b.SetBytes(int64(stream.Len()))
	b.ReportAllocs()
	for b.Loop() {
		w.n = 0
		sn := &sseLineSniffer{res: sseMetadataResult{Record: rec, LooksLikeSSE: true}}
		if err := streamHTTPAlertSSE(w, bytes.NewReader(stream.Bytes()), sn, s); err != nil {
			b.Fatal(err)
		}
		if w.n != stream.Len() || !sn.res.TerminalSeen || sn.res.OutputTokens != 2048 {
			b.Fatal("stream changed")
		}
	}
}

func BenchmarkRequest(b *testing.B) {
	for _, banner := range []bool{false, true} {
		b.Run(fmt.Sprintf("footer=%t", banner), func(b *testing.B) {
			var items []map[string]string
			for i := 0; i < 128; i++ {
				t := strings.Repeat("本地测试 Example line 123.\n", 300)
				if banner && i == 31 {
					t += "\n\n> ⚠️ **【信号提醒】** 连续多轮未收到安全缓冲字段，可能与路由或转发有关，尚不能确认模型切换。"
				}
				items = append(items, map[string]string{"role": "assistant", "content": t})
			}
			raw, err := json.Marshal(map[string]any{"model": "gpt-6.3", "input": items, "reasoning": map[string]string{"effort": "disabled"}, "stream": true})
			if err != nil {
				b.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/responses", bytes.NewReader(raw))
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				r.Body = io.NopCloser(bytes.NewReader(raw))
				info, _, n, changed, e := inspectAndSanitizeRequest(r, maxModelPeekBytes)
				if e != nil || info.model != "gpt-6.3" || info.effort != "disabled" || changed != banner || n <= 0 {
					b.Fatal("request changed incorrectly")
				}
			}
		})
	}
}
