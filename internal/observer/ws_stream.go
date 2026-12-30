package observer

import (
	"bytes"
	"io"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

// Small events dominate response streams. Read into a connection-local buffer
// rather than allocating an io.ReadAll result for every token. A closing frame
// retained by replyTail must own its bytes until the terminal event.
func readEvent(c *websocket.Conn, buf []byte) (int, []byte, error) {
	typ, r, err := c.NextReader()
	if err != nil {
		return 0, nil, err
	}
	n, err := io.ReadFull(r, buf)
	switch err {
	case io.ErrUnexpectedEOF, io.EOF:
		return typ, buf[:n], nil
	case nil:
		var rest bytes.Buffer
		rest.Grow(2 * len(buf))
		rest.Write(buf)
		_, err = rest.ReadFrom(r)
		return typ, rest.Bytes(), err
	default:
		return 0, nil, err
	}
}

// There is one data writer per direction. gorilla permits WriteControl and
// Close concurrently; a blocked data write should not stall shutdown forever.
func writeEvent(c *websocket.Conn, typ int, p []byte) error {
	if err := c.SetWriteDeadline(time.Now().Add(90 * time.Second)); err != nil {
		return err
	}
	return c.WriteMessage(typ, p)
}

func relayClose(err error) []byte {
	if e, ok := err.(*websocket.CloseError); ok {
		switch e.Code {
		case websocket.CloseAbnormalClosure, websocket.CloseTLSHandshake:
		default:
			return websocket.FormatCloseMessage(e.Code, e.Text)
		}
	}
	return websocket.FormatCloseMessage(websocket.CloseGoingAway, "")
}

// Late terminal frames for an explicitly cancelled response can arrive
// after the next response.create. Match IDs if supplied and otherwise retain
// compatibility with relays that omit them. IDs stay in memory only.
type wsResponseIDs struct {
	active    string
	cancelled string
}

func (ids *wsResponseIDs) cancel() {
	if ids.active != "" {
		ids.cancelled = ids.active
	}
	ids.active = ""
}

func (ids *wsResponseIDs) unrelated(typ string, p []byte) bool {
	var id string
	switch typ {
	case "response.created", "response.done", "response.completed", "response.incomplete",
		"response.failed", "response.cancelled", "response.canceled", "codex.response.metadata", "response.metadata", "error":
		id = gjson.GetBytes(p, "response.id").String()
		if id == "" {
			id = gjson.GetBytes(p, "response_id").String()
		}
	default:
		return false
	}
	if id == "" || len(id) > 512 {
		return false
	}
	if typ == "response.created" {
		ids.active = id
		if id == ids.cancelled {
			ids.cancelled = ""
		}
		return false
	}
	return id == ids.cancelled || (ids.active != "" && id != ids.active)
}
