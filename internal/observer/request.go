package observer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// Iterate only the direct children of a JSON object or array. Large input
// histories frequently precede the small request attributes. Skip complete
// strings with IndexByte instead of repeatedly scanning one document per key.
// This is a boundary finder, not a validator: any rewritten payload must also
// pass a full JSON validation. All byte slices are borrowed, never stored.
func jsonChildren(raw []byte, visit func(key string, value []byte, offset int)) bool {
	i := skipSpace(raw, 0)
	if i == len(raw) || (raw[i] != '{' && raw[i] != '[') {
		return false
	}
	object := raw[i] == '{'
	end := byte(']')
	if object {
		end = '}'
	}
	for i = skipSpace(raw, i+1); i < len(raw); i = skipSpace(raw, i+1) {
		if raw[i] == end {
			return skipSpace(raw, i+1) == len(raw)
		}
		var key string
		if object {
			if raw[i] != '"' {
				return false
			}
			stop := stringEnd(raw, i)
			if stop < 0 {
				return false
			}
			if bytes.IndexByte(raw[i+1:stop-1], '\\') < 0 {
				key = string(raw[i+1 : stop-1])
			} else if json.Unmarshal(raw[i:stop], &key) != nil {
				return false
			}
			i = skipSpace(raw, stop)
			if i == len(raw) || raw[i] != ':' {
				return false
			}
			i = skipSpace(raw, i+1)
		}
		start := i
		i = valueEnd(raw, i)
		if i <= start {
			return false
		}
		visit(key, raw[start:i], start)
		i = skipSpace(raw, i)
		if i == len(raw) {
			return false
		}
		if raw[i] == end {
			return skipSpace(raw, i+1) == len(raw)
		}
		if raw[i] != ',' {
			return false
		}
	}
	return false
}

func skipSpace(raw []byte, i int) int {
	for i < len(raw) && raw[i] <= ' ' {
		i++
	}
	return i
}

// Return the exclusive end of a quoted string, accounting for both escaped
// quotes and even-length runs of backslashes before a closing quote.
func stringEnd(raw []byte, i int) int {
	for i++; i < len(raw); {
		n := bytes.IndexByte(raw[i:], '"')
		if n < 0 {
			return -1
		}
		i += n
		j := i - 1
		for j >= 0 && raw[j] == '\\' {
			j--
		}
		if (i-j)%2 == 1 {
			return i + 1
		}
		i++
	}
	return -1
}

func valueEnd(raw []byte, i int) int {
	if i >= len(raw) {
		return -1
	}
	switch raw[i] {
	case '"':
		return stringEnd(raw, i)
	case '[', '{':
		depth := 1
		for i++; i < len(raw); i++ {
			switch raw[i] {
			case '"':
				i = stringEnd(raw, i) - 1
				if i < 0 {
					return -1
				}
			case '[', '{':
				depth++
			case ']', '}':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return -1
	default:
		for i < len(raw) && raw[i] != ',' && raw[i] != '}' && raw[i] != ']' && raw[i] > ' ' {
			i++
		}
		return i
	}
}

// Only small allowlisted fields may escape the request buffer.
func requestString(raw []byte) string {
	if len(raw) < 2 || len(raw) > 1024 || raw[0] != '"' {
		return ""
	}
	if bytes.IndexByte(raw, '\\') < 0 {
		return string(raw[1 : len(raw)-1])
	}
	return gjson.ParseBytes(raw).String()
}

func inspectRequest(data []byte, headerMeta string) requestInfo {
	var info requestInfo
	var id string
	complete := jsonChildren(data, func(key string, v []byte, _ int) {
		switch key {
		case "model":
			info.model = strings.TrimSpace(requestString(v))
		case "reasoning":
			switch effort := gjson.GetBytes(v, "effort").String(); effort {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent", "disabled":
				info.effort = effort
			}
		case "generate":
			info.warmup = bytes.Equal(v, []byte("false"))
		case "text", "response_format":
			var format string
			switch {
			case key == "text":
				format = gjson.GetBytes(v, "format.type").String()
			case v[0] == '"':
				format = requestString(v)
			default:
				format = gjson.GetBytes(v, "type").String()
			}
			if format != "" && format != "text" {
				info.structured = true
			}
		case "client_metadata":
			id = gjson.GetBytes(v, "turn_id").String()
			if id == "" {
				meta := gjson.GetBytes(v, "x-codex-turn-metadata")
				id = gjson.Get(meta.String(), "turn_id").String()
			}
		}
	})
	if !complete {
		info.structured = true
	}
	if id == "" && headerMeta != "" {
		id = gjson.Get(headerMeta, "turn_id").String()
	}
	if id != "" {
		digest := sha256.Sum256([]byte("cdw-turn:" + id))
		info.turnKey = hex.EncodeToString(digest[:10])
	}
	return info
}
