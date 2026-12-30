package observer

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// Two real loopback HTTP hops, request inspection, stream forwarding and
// on-disk history. Upstream sends a burst; no model or Internet is involved.
func BenchmarkLoopback(b *testing.B) {
	for _, count := range []int{1, 2048} {
		b.Run(fmt.Sprintf("deltas=%d", count), func(b *testing.B) {
			var events bytes.Buffer
			for i := 0; i < count; i++ {
				fmt.Fprintf(&events, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":%d,\"item_id\":\"m\",\"output_index\":0,\"content_index\":0,\"delta\":\"sample\"}\n\n", i)
			}
			fmt.Fprintf(&events, "data: {\"type\":\"response.output_text.done\",\"item_id\":\"m\",\"text\":\"%s\"}\n\n", strings.Repeat("sample", count))
			fmt.Fprintf(&events, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3\",\"status\":\"completed\",\"usage\":{\"output_tokens\":%d}}}\n\n", count)
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set(HeaderSafetyBufferingEnabled, "true")
				w.Write(events.Bytes())
			}))
			defer up.Close()
			s := benchmarkStore(b, 1, true)
			px, err := NewProxy(up.URL, s)
			if err != nil {
				b.Fatal(err)
			}
			front := httptest.NewServer(px)
			defer front.Close()
			defer px.httpClient.CloseIdleConnections()
			c := front.Client()
			req := []byte(`{"model":"gpt-6.3","input":[{"role":"user","content":"` + strings.Repeat("local sample ", 5000) + `"}],"stream":true,"reasoning":{"effort":"disabled"}}`)
			b.ReportAllocs()
			for b.Loop() {
				resp, err := c.Post(front.URL+"/responses", "application/json", bytes.NewReader(req))
				if err != nil {
					b.Fatal(err)
				}
				got, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || !bytes.Equal(got, events.Bytes()) {
					b.Fatal("relay changed the response", err)
				}
			}
			snap, loadErr := LoadSnapshot(s.path)
			if loadErr != nil || snap.OverallVerdict != VerdictNormal || snap.RecentTurns[len(snap.RecentTurns)-1].OutputTokens != count || calls.Load() != int64(b.N) {
				b.Fatal("incorrect number of upstream calls or records")
			}
		})
	}
}

func BenchmarkZstdRequest(b *testing.B) {
	raw := []byte(`{"model":"gpt-6.3","input":[{"role":"user","content":"` + strings.Repeat("local sample ", 90000) + `"}],"stream":true,"reasoning":{"effort":"disabled"}}`)
	encoder, _ := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	input := encoder.EncodeAll(raw, nil)
	encoder.Close()
	r := httptest.NewRequest("POST", "http://127.0.0.1/responses", bytes.NewReader(input))
	r.Header.Set("Content-Encoding", "zstd")
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		r.Body = io.NopCloser(bytes.NewReader(input))
		info, _, n, modified, e := inspectAndSanitizeRequest(r, maxModelPeekBytes)
		if e != nil || modified || info.model != "gpt-6.3" || info.effort != "disabled" || n != int64(len(input)) {
			b.Fatal("invalid compressed request")
		}
	}
}
