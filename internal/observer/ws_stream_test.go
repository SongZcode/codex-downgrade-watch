package observer

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

func TestWebSocketCancelledLateResponseAndLargeFrame(t *testing.T) {
	const first = `{"type":"response.created","response":{"id":"cancelled","model":"gpt-6.3"}}`
	var frames = []string{
		`{"type":"response.created","response":{"id":"current","model":"gpt-6.3"}}`,
		`{"type":"response.metadata","response_id":"cancelled","headers":{"x-codex-safety-buffering-enabled":"false"}}`,
		`{"type":"response.completed","response":{"id":"cancelled","model":"gpt-5.6","status":"completed"}}`,
		`{"type":"response.metadata","response_id":"current","headers":{"x-codex-safety-buffering-enabled":"true"}}`,
		`{"type":"response.output_text.delta","delta":"` + strings.Repeat("a", 65536) + `"}`,
		`{"type":"response.output_text.done","text":"ok","item_id":"m1","sequence_number":11}`,
		`{"type":"response.completed","sequence_number":12,"response":{"id":"current","model":"gpt-6.3","output":[{"type":"message","id":"m1","content":[{"type":"output_text","text":"ok"}]}],"status":"completed"}}`,
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		if _, _, err = c.ReadMessage(); err != nil {
			return
		}
		if err = c.WriteMessage(websocket.TextMessage, []byte(first)); err != nil {
			return
		}
		for range 2 {
			if _, _, err = c.ReadMessage(); err != nil {
				return
			}
		}
		for _, f := range frames {
			if err = c.WriteMessage(websocket.TextMessage, []byte(f)); err != nil {
				return
			}
		}
		_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "restart"), time.Now().Add(time.Second))
	}))
	defer up.Close()
	s, _ := NewStateStore("", "", "")
	s.SetSimulation("downgraded")
	p, _ := NewProxy(up.URL, s)
	front := httptest.NewServer(p)
	defer front.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(front.URL, "http")+"/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(6 * time.Second))
	create := `{"type":"response.create","model":"gpt-6.3"}`
	send := func(payload string) {
		if err = c.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		_, data, err := c.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	send(create)
	if read() != first {
		t.Fatal("mangled created event")
	}
	send(`{"type":"response.cancel","response_id":"cancelled"}`)
	send(create)
	for i, f := range frames[:5] {
		if read() != f {
			t.Fatal("changed frame", i)
		}
	}
	for i := 11; i <= 13; i++ {
		frame := read()
		if int(gjson.Get(frame, "sequence_number").Int()) != i || !strings.Contains(frame, "演练") {
			t.Fatal("invalid closing frame", frame)
		}
	}
	if _, _, err = c.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseGoingAway) {
		t.Fatal("lost close code", err)
	}
	got := s.Snapshot()
	if got.TotalObservedTurns != 1 || got.OverallVerdict != VerdictNormal || got.RecentTurns[0].SignalValues != 1 || got.PendingSimulation != "" {
		t.Fatalf("cancelled frame contaminated new turn: %+v", got)
	}
}
