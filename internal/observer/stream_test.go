package observer

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func TestSSEFragmentsIncompleteAndMultiData(t *testing.T) {
	const meta = "data: {\"type\":\"response.metadata\",\r\ndata: \"headers\":{\"x-codex-safety-buffering-enabled\":\"true\"}}\r\n\r\n"
	ok := "\xef\xbb\xbf: ready\r\n\r\n" + meta + strings.ReplaceAll(buildSampleSSETurn("abc", false), "\n", "\r\n")
	for _, tc := range []struct {
		name, raw string
		count     int
	}{
		{"single_byte", ok, 1},
		{"unterminated", strings.TrimSuffix(ok, "\r\n"), 0},
		{"partial", ok[:len(ok)-28] + "\r\n\r\n", 0},
		{"terminal_error", strings.ReplaceAll(ok, `"usage":`, `"error":{"code":"failed"},"usage":`), 0},
		{"empty_terminal", "data: {\"type\":\"response.completed\"}\n\n", 0},
		{"duplicate", ok + ok, 1},
		{"event_cancelled", "event: response.cancelled\n\n" + ok, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, inline := range []bool{true, false} {
				s, _ := NewStateStore("", "", "")
				rec := TurnRecord{RequestedModel: "gpt-6.3-astra", Upstream: "chatgpt.com", Transport: "http_sse"}
				if inline {
					sn := &sseLineSniffer{res: sseMetadataResult{Record: rec, LooksLikeSSE: true}}
					w := httptest.NewRecorder()
					err := streamHTTPAlertSSE(w, iotest.OneByteReader(strings.NewReader(tc.raw)), sn, s)
					if err != nil || w.Body.String() != tc.raw {
						t.Fatalf("fragment forwarding: %v", err)
					}
				} else {
					sn := newResponseStreamSniffer("", true, rec, s)
					for i := range len(tc.raw) {
						sn.WriteChunk([]byte{tc.raw[i]})
					}
					sn.Finish()
				}
				got := s.Snapshot()
				if got.TotalObservedTurns != tc.count || tc.count == 1 && got.OverallVerdict != VerdictNormal {
					t.Fatalf("inline=%t count=%d verdict=%s", inline, got.TotalObservedTurns, got.OverallVerdict)
				}
			}
		})
	}
}

func TestLongUnterminatedLineStaysBounded(t *testing.T) {
	var framer sseFramer
	var got, maxRetained int
	buf := bytes.Repeat([]byte("a"), 32<<10)
	const chunks = 400
	for range chunks {
		_ = framer.feed(buf, func(block []byte, whole, deltas bool) error {
			if whole {
				t.Fatal("invalid frame marked complete")
			}
			got += len(block)
			return nil
		})
		maxRetained = max(maxRetained, len(framer.partial))
	}
	if maxRetained > maxSSELineBytes || got != len(buf)*chunks {
		t.Fatal(maxRetained, got)
	}
}

func TestShortTextPlainHeartbeatDeliveredBeforeEnd(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, ": ping\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	local := httptest.NewServer(p)
	defer local.Close()
	defer close(release)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post(local.URL+"/responses", "application/json", strings.NewReader(`{"model":"gpt-6"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b := make([]byte, 8)
	if _, err = io.ReadFull(resp.Body, b); err != nil || string(b) != ": ping\n\n" {
		t.Fatal("heartbeat stalled", err)
	}
}

func TestDeltaFlushDoesNotWaitForTheNextRead(t *testing.T) {
	const first = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"first\"}\n\n"
	ready := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(HeaderSafetyBufferingEnabled, "true")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"gpt-6.3\"}}\n\n")
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	p, _ := NewProxy(up.URL, s)
	front := httptest.NewServer(p)
	defer front.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(front.URL+"/responses", "application/json", strings.NewReader("{\"model\":\"gpt-6.3\"}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	chunk := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, chunk); err != nil || string(chunk) != first {
		t.Fatal("lost or stalled first delta", err)
	}
	if s.Snapshot().TotalObservedTurns != 0 {
		t.Fatal("early commit")
	}
	close(ready)
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || s.Snapshot().TotalObservedTurns != 1 {
		t.Fatal("missing completion", err)
	}
}

func encoded(t *testing.T, raw []byte, enc string) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.WriteCloser
	switch enc {
	case "gzip":
		w = gzip.NewWriter(&b)
	case "deflate":
		w, _ = flate.NewWriter(&b, flate.BestSpeed)
	case "zlib":
		w = zlib.NewWriter(&b)
	case "br":
		w = brotli.NewWriter(&b)
	case "zstd":
		w, _ = zstd.NewWriter(&b, zstd.WithEncoderConcurrency(1))
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestCompressedPlainAndInvalidStreams(t *testing.T) {
	for _, enc := range []string{"gzip", "deflate", "zlib", "br", "zstd", "gzip, br"} {
		t.Run(enc, func(t *testing.T) {
			contentEncoding := enc
			if enc == "zlib" {
				contentEncoding = "deflate"
			}
			compress := func(raw []byte) []byte {
				for _, part := range strings.Split(enc, ", ") {
					raw = encoded(t, raw, part)
				}
				return raw
			}
			for _, in := range []string{buildSampleSSETurn("hello", false), `{"model":"gpt-6.3-astra","status":"completed"}`, "broken"} {
				body := []byte(in)
				if in != "broken" {
					body = compress(body)
				}
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/plain; charset=utf-8")
					w.Header().Set("Content-Encoding", contentEncoding)
					w.Header().Set("X-Codex-Turn-State", "present")
					w.Write(body)
				}))
				s, _ := NewStateStore("", "", "")
				s.SetSimulation("downgraded")
				p, _ := NewProxy(up.URL, s)
				w := httptest.NewRecorder()
				p.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(`{"model":"gpt-6.3-astra"}`)))
				up.Close()
				if strings.HasPrefix(in, "event:") {
					if !strings.Contains(w.Body.String(), "已检测到降智（演练）") || w.Header().Get("Content-Encoding") != "" || s.Snapshot().TotalObservedTurns != 1 {
						t.Fatal("missed compressed text/plain SSE")
					}
				} else if !bytes.Equal(body, w.Body.Bytes()) || w.Header().Get("Content-Encoding") != contentEncoding || s.Snapshot().PendingSimulation == "" {
					t.Fatal("lost raw body")
				}
			}
		})
	}
}

func TestSSEInlineOneByteReaderDoesNotAliasClosingFrames(t *testing.T) {
	s, _ := NewStateStore("", "", "")
	s.SetSimulation("downgraded")
	sn := &sseLineSniffer{res: sseMetadataResult{Record: benchmarkRecord(1), LooksLikeSSE: true}}
	w := httptest.NewRecorder()
	if err := streamHTTPAlertSSE(w, iotest.OneByteReader(strings.NewReader(buildSampleSSETurn("done", false))), sn, s); err != nil {
		t.Fatal(err)
	}
	deltas := assertMonotonicSSE(t, w.Body.String())
	if len(deltas) != 2 || !strings.Contains(deltas[1], "演练") {
		t.Fatal(deltas)
	}
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if strings.HasPrefix(line, "data: ") && !json.Valid([]byte(line[6:])) {
			t.Fatalf("corrupt JSON %q", line)
		}
	}
}

func TestNonStreamingTextEveryReply(t *testing.T) {
	const request = `{"model":"gpt-5.4","stream":false}`
	const structured = `{"model":"gpt-5.4","text":{"format":{"type":"json_schema"}}}`
	const lower = `{"model":"gpt-5.4-mini","status":"completed","custom":12345678901234567890.00,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}]}`
	const expected = `Hello\n\n⚠️ **已检测到降智**`
	for _, tc := range []struct {
		name, request, response string
		alert                   bool
	}{
		{"text", request, lower, true},
		{"whitespace", request, "\n  " + lower + "\n", true},
		{"normal", request, strings.Replace(lower, "gpt-5.4-mini", "gpt-5.4", 1), false},
		{"schema", structured, lower, false},
		{"json-answer", request, strings.Replace(lower, "Hello", `{\"ok\":true}`, 1), false},
		{"code", request, strings.Replace(lower, "Hello", "~~~go", 1), false},
		{"duplicate", request, strings.Replace(lower, "Hello", expected, 1), false},
		{"partial", request, strings.Replace(lower, "completed", "incomplete", 1), false},
		{"user-text", request, strings.Replace(lower, "assistant", "user", 1), false},
		{"commentary", request, strings.Replace(lower, `"role":`, `"phase":"commentary","role":`, 1), false},
		{"tool", request, strings.Replace(lower, `"message"`, `"function_call"`, 1), false},
		{"truncated", request, lower[:len(lower)-2], false},
		{"oversize", request, strings.Replace(lower, "Hello", strings.Repeat("x", maxJSONFallbackBytes), 1), false},
	} {
		for _, encoding := range []string{"", "gzip", "zstd"} {
			t.Run(tc.name+"_"+encoding, func(t *testing.T) {
				wire := []byte(tc.response)
				if encoding != "" {
					wire = encoded(t, wire, encoding)
				}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("ETag", "original")
					w.Header().Set(HeaderSafetyBufferingEnabled, "true")
					if encoding != "" {
						w.Header().Set("Content-Encoding", encoding)
					}
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					_, _ = w.Write(wire)
				}))
				defer upstream.Close()
				s, _ := NewStateStore("", "", "")
				defer s.Close()
				p, _ := NewProxy(upstream.URL, s)
				for i := 0; i < 3; i++ {
					req := httptest.NewRequest("POST", "http://localhost/responses", strings.NewReader(tc.request))
					if encoding != "" {
						req.Header.Set("Accept-Encoding", encoding)
					}
					w := httptest.NewRecorder()
					p.ServeHTTP(w, req)
					body := w.Body.Bytes()
					if tc.alert {
						if string(body) != strings.Replace(tc.response, "Hello", expected, 1) || w.Header().Get("ETag") != "" || w.Header().Get("Content-Encoding") != "" || s.Snapshot().TotalObservedTurns != i+1 {
							t.Fatalf("turn %d: inconsistent envelope, headers or history (%d bytes)", i+1, len(body))
						}
					} else if !bytes.Equal(wire, body) || w.Header().Get("ETag") != "original" || w.Header().Get("Content-Encoding") != encoding {
						t.Fatalf("turn %d: modified a protected response (%d bytes)", i+1, len(body))
					}
				}
			})
		}
	}
}
