package main

import (
	"fmt"
	"strconv"
	"strings"
)

// Spec-accurate, comment-preserving TOML helpers for surgical edits of ~/.codex/config.toml.
// Supports basic ("...") and literal ('...') strings, quoted table headers
// (e.g. [model_providers."my-relay"]), inline # comments outside quotes, and [[array]] tables.

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

// parseTOMLTableHeader parses `[a.b."c"]` or `[[a.b]]` (ignoring trailing comments).
func parseTOMLTableHeader(line string) (segments []string, isArray bool, ok bool) {
	s := strings.TrimSpace(stripTOMLComment(line))
	if len(s) < 3 || s[0] != '[' {
		return nil, false, false
	}
	inner := ""
	if strings.HasPrefix(s, "[[") && strings.HasSuffix(s, "]]") {
		isArray = true
		inner = strings.TrimSpace(s[2 : len(s)-2])
	} else if strings.HasSuffix(s, "]") {
		inner = strings.TrimSpace(s[1 : len(s)-1])
	} else {
		return nil, false, false
	}
	if inner == "" {
		return nil, false, false
	}
	segs, parseOK := parseTOMLDottedKey(inner)
	if !parseOK || len(segs) == 0 {
		return nil, false, false
	}
	return segs, isArray, true
}

func parseTOMLDottedKey(raw string) ([]string, bool) {
	var segs []string
	i := 0
	n := len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		var seg string
		switch raw[i] {
		case '"':
			end := i + 1
			escaped := false
			for end < n {
				if escaped {
					escaped = false
					end++
					continue
				}
				if raw[end] == '\\' {
					escaped = true
					end++
					continue
				}
				if raw[end] == '"' {
					break
				}
				end++
			}
			if end >= n || raw[end] != '"' {
				return nil, false
			}
			u, err := strconv.Unquote(raw[i : end+1])
			if err != nil {
				return nil, false
			}
			seg = u
			i = end + 1
		case '\'':
			end := strings.IndexByte(raw[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			seg = raw[i+1 : i+1+end]
			i = i + 1 + end + 1
		default:
			start := i
			for i < n && raw[i] != '.' && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			seg = raw[start:i]
		}
		segs = append(segs, seg)
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i < n {
			if raw[i] != '.' {
				return nil, false
			}
			i++
		}
	}
	return segs, len(segs) > 0
}

func formatTOMLKeySegment(seg string) string {
	if seg == "" {
		return `""`
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isBare := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !isBare {
			return strconv.Quote(seg)
		}
	}
	return seg
}

// parseTOMLKV splits a non-table line into key and raw value (after stripping comments).
func parseTOMLKV(line string) (key, rawVal string, ok bool) {
	cleaned := strings.TrimSpace(stripTOMLComment(line))
	if cleaned == "" || cleaned[0] == '[' {
		return "", "", false
	}
	inDouble, inSingle, escaped := false, false, false
	eqIdx := -1
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if c == '"' {
			inDouble = true
		} else if c == '\'' {
			inSingle = true
		} else if c == '=' {
			eqIdx = i
			break
		}
	}
	if eqIdx <= 0 {
		return "", "", false
	}
	keyPart := strings.TrimSpace(cleaned[:eqIdx])
	segs, segOK := parseTOMLDottedKey(keyPart)
	if !segOK || len(segs) != 1 {
		return "", "", false
	}
	return segs[0], strings.TrimSpace(cleaned[eqIdx+1:]), true
}

func parseTOMLStringValue(rawVal string) (string, bool) {
	v := strings.TrimSpace(rawVal)
	if len(v) < 2 {
		return "", false
	}
	if v[0] == '"' && v[len(v)-1] == '"' {
		u, err := strconv.Unquote(v)
		if err != nil {
			return "", false
		}
		return u, true
	}
	if v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1], true
	}
	return "", false
}

func normalizeLines(tomlText string) []string {
	return strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
}

func detectTopLevelString(tomlText, key string) string {
	for _, line := range normalizeLines(tomlText) {
		if _, _, isTbl := parseTOMLTableHeader(line); isTbl {
			break
		}
		if k, rv, ok := parseTOMLKV(line); ok && k == key {
			if s, sOK := parseTOMLStringValue(rv); sOK {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func replaceTOMLValue(line, raw, value, fallback string) string {
	i := strings.LastIndex(stripTOMLComment(line), raw)
	if i < 0 || raw == "" {
		return fallback
	}
	replacement := strconv.Quote(value)
	if raw[0] == '\'' && !strings.ContainsAny(value, "'\n\r") {
		replacement = "'" + value + "'"
	}
	return line[:i] + replacement + line[i+len(raw):]
}

func setTopLevelString(tomlText, key, value string) string {
	lines := normalizeLines(tomlText)
	kvLine := fmt.Sprintf(`%s = %q`, key, value)
	firstSection := len(lines)
	for i, line := range lines {
		if _, _, isTbl := parseTOMLTableHeader(line); isTbl {
			firstSection = i
			break
		}
		if k, rv, ok := parseTOMLKV(line); ok && k == key {
			lines[i] = replaceTOMLValue(line, rv, value, kvLine)
			return strings.Join(lines, "\n")
		}
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:firstSection]...)
	out = append(out, kvLine)
	out = append(out, lines[firstSection:]...)
	return strings.Join(out, "\n")
}

func removeTopLevelKey(tomlText, key string) string {
	lines := normalizeLines(tomlText)
	out := make([]string, 0, len(lines))
	inSection := false
	for _, line := range lines {
		if _, _, isTbl := parseTOMLTableHeader(line); isTbl {
			inSection = true
		}
		if !inSection {
			if k, _, ok := parseTOMLKV(line); ok && k == key {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func isProviderSection(segs []string, provider string) bool {
	return len(segs) == 2 && segs[0] == "model_providers" && segs[1] == provider
}

func detectProviderBaseURL(tomlText, provider string) string {
	inTarget := false
	for _, line := range normalizeLines(tomlText) {
		if segs, isArr, isTbl := parseTOMLTableHeader(line); isTbl {
			inTarget = !isArr && isProviderSection(segs, provider)
			continue
		}
		if inTarget {
			if k, rv, ok := parseTOMLKV(line); ok && k == "base_url" {
				if s, sOK := parseTOMLStringValue(rv); sOK {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

func removeProviderBaseURL(tomlText, provider string) string {
	lines := normalizeLines(tomlText)
	inTarget := false
	for i, line := range lines {
		if segs, arr, tbl := parseTOMLTableHeader(line); tbl {
			inTarget = !arr && isProviderSection(segs, provider)
		} else if inTarget {
			if k, _, ok := parseTOMLKV(line); ok && k == "base_url" {
				return strings.Join(append(lines[:i], lines[i+1:]...), "\n")
			}
		}
	}
	return tomlText
}

func rewriteProviderBaseURL(tomlText, provider, newURL string) string {
	lines := normalizeLines(tomlText)
	inTarget := false
	targetHeaderLine := -1
	for i, line := range lines {
		if segs, isArr, isTbl := parseTOMLTableHeader(line); isTbl {
			inTarget = !isArr && isProviderSection(segs, provider)
			if inTarget {
				targetHeaderLine = i
			}
			continue
		}
		if inTarget {
			if k, rv, ok := parseTOMLKV(line); ok && k == "base_url" {
				lines[i] = replaceTOMLValue(line, rv, newURL, fmt.Sprintf(`base_url = %q`, newURL))
				return strings.Join(lines, "\n")
			}
		}
	}
	// If the provider table already exists without a base_url key, insert right under its header
	// instead of creating a duplicate [model_providers.<provider>] table!
	if targetHeaderLine >= 0 {
		out := make([]string, 0, len(lines)+1)
		out = append(out, lines[:targetHeaderLine+1]...)
		out = append(out, fmt.Sprintf(`base_url = %q`, newURL))
		out = append(out, lines[targetHeaderLine+1:]...)
		return strings.Join(out, "\n")
	}
	lines = append(lines, "", fmt.Sprintf("[model_providers.%s]", formatTOMLKeySegment(provider)), fmt.Sprintf(`base_url = %q`, newURL))
	return strings.Join(lines, "\n")
}

// detectProfileProviders reports profile names that override model_provider.
func detectProfileProviders(tomlText string) []string {
	var found []string
	curProfile := ""
	for _, line := range normalizeLines(tomlText) {
		if segs, isArr, isTbl := parseTOMLTableHeader(line); isTbl {
			if !isArr && len(segs) == 2 && segs[0] == "profiles" {
				curProfile = segs[1]
			} else {
				curProfile = ""
			}
			continue
		}
		if curProfile != "" {
			if k, rv, ok := parseTOMLKV(line); ok && k == "model_provider" {
				if p, pOK := parseTOMLStringValue(rv); pOK && strings.TrimSpace(p) != "" {
					found = append(found, fmt.Sprintf("%s -> %s", curProfile, strings.TrimSpace(p)))
				}
			}
		}
	}
	return found
}

func upsertMCPBlock(tomlText, binPath, codexHome string) string {
	cleaned := strings.TrimRight(removeMCPBlock(tomlText), "\r\n")
	block := fmt.Sprintf(
		"\n\n[mcp_servers.codex_downgrade_watch]\ncommand = %q\nargs = [\"mcp\", \"--codex-home\", %q]\nenabled = true\nstartup_timeout_sec = 15\ntool_timeout_sec = 30\n",
		binPath, codexHome,
	)
	if cleaned == "" {
		return strings.TrimLeft(block, "\n")
	}
	return cleaned + block
}

func removeMCPBlock(tomlText string) string {
	lines := normalizeLines(tomlText)
	out := make([]string, 0, len(lines))
	skip := false
	for _, line := range lines {
		if segs, _, isTbl := parseTOMLTableHeader(line); isTbl {
			if len(segs) >= 2 && segs[0] == "mcp_servers" && segs[1] == "codex_downgrade_watch" {
				skip = true
				continue
			}
			skip = false
		}
		if !skip {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func upsertPluginBlocks(tomlText, marketplaceDir string) string {
	cleaned := strings.TrimRight(removePluginBlocks(tomlText), "\r\n")
	block := fmt.Sprintf(
		"\n\n[marketplaces.%s]\nsource_type = \"local\"\nsource = %q\n\n[plugins.%q]\nenabled = true\n",
		pluginMarketplaceName, marketplaceDir, pluginFullID,
	)
	if cleaned == "" {
		return strings.TrimLeft(block, "\n")
	}
	return cleaned + block
}

func removePluginBlocks(tomlText string) string {
	lines := normalizeLines(tomlText)
	out := make([]string, 0, len(lines))
	skip := false
	for _, line := range lines {
		if segs, _, isTbl := parseTOMLTableHeader(line); isTbl {
			isOurMarketplace := len(segs) >= 2 && segs[0] == "marketplaces" && segs[1] == pluginMarketplaceName
			isOurPlugin := len(segs) >= 2 && segs[0] == "plugins" && segs[1] == pluginFullID
			if isOurMarketplace || isOurPlugin {
				skip = true
				continue
			}
			skip = false
		}
		if !skip {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
