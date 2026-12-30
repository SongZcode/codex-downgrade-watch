package observer

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Signal is the value on the wire, not an assertion about inference hardware.
type Signal string

const (
	SignalMissing  Signal = "missing"
	SignalOn       Signal = "true"
	SignalOff      Signal = "false"
	SignalInvalid  Signal = "invalid"
	SignalConflict Signal = "conflict"
)

type requestInfo struct {
	model, turnKey, effort string
	warmup, structured     bool
}

func (r *TurnRecord) absorbValue(key, v string) {
	v = strings.TrimSpace(v)
	switch strings.ToLower(key) {
	case HeaderSafetyBufferingEnabled:
		next := SignalInvalid
		switch strings.ToLower(v) {
		case "true":
			next = SignalOn
		case "false":
			next = SignalOff
		}
		if r.SignalValues > 0 && r.Signal != next {
			next = SignalConflict
		}
		r.SignalValues++
		r.Signal = next
		r.SafetyBufferingEnabled = next == SignalOn
	case HeaderSafetyBufferingFasterModel:
		if v != "" {
			r.FasterModel = v
		}
	case "openai-model", "x-openai-model":
		if v != "" {
			r.ServerModel = v
		}
	case "x-codex-turn-state":
		if v != "" {
			r.TurnStateObserved = true
		}
	}
	if strings.HasPrefix(strings.ToLower(key), "x-codex-") {
		r.CodexHeadersObserved = true
	}
}

func (r *TurnRecord) absorbHTTP(h http.Header) {
	// Ordinary HTTP headers alone carry no comparable per-turn evidence,
	// including on the direct ChatGPT route.
	for k, vals := range h {
		for _, v := range vals {
			r.absorbValue(k, v)
		}
	}
	r.MetadataObserved = r.MetadataObserved || r.TurnStateObserved || r.SignalValues > 0 || r.FasterModel != ""
}

// Unrelated WebSocket events must never erase a value from earlier in the same response.
// Keep counts and allowlisted fields only. Never persist the raw frame or turn-state.
func (r *TurnRecord) absorbHeaders(h gjson.Result) {
	h.ForEach(func(k, v gjson.Result) bool {
		key := strings.ToLower(strings.TrimSpace(k.String()))
		if v.IsArray() {
			if len(v.Array()) == 0 {
				r.absorbValue(key, "")
			}
			v.ForEach(func(_, val gjson.Result) bool { r.absorbValue(key, val.String()); return true })
		} else {
			r.absorbValue(key, v.String())
		}
		return true
	})
}

func (r *TurnRecord) absorbEvent(data []byte, typ string) {
	switch typ {
	case "codex.response.metadata", "response.metadata":
		r.MetadataFrames++
		before := r.SignalValues
		headers := false
		for _, path := range []string{"headers", "response.headers"} {
			if h := gjson.GetBytes(data, path); h.IsObject() {
				headers = true
				r.MetadataObserved = true
				r.absorbHeaders(h)
			}
		}
		if headers && before > 0 && before == r.SignalValues {
			r.UnrelatedFrames++
		}
	case "response.created", "response.completed", "response.done":
		if h := gjson.GetBytes(data, "headers"); h.IsObject() {
			r.MetadataObserved = true
			r.absorbHeaders(h)
		}
		if h := gjson.GetBytes(data, "response.headers"); h.IsObject() {
			r.MetadataObserved = true
			r.absorbHeaders(h)
		}
		if m := gjson.GetBytes(data, "response.model").String(); m != "" {
			r.ResponseModel = m
		}
	}
}

// Read only an explicit GPT release number. Unknown aliases, provider
// prefixes and changes such as "-sol" vs "-astra" are not evidence of a
// downgrade. Exact names remain visible in the diagnostic view.
func releaseNumber(name string) (major, minor int, ok bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	base, ok := strings.CutPrefix(name, "gpt-")
	if !ok || len(base) > 96 {
		return 0, 0, false
	}
	version, _, _ := strings.Cut(base, "-")
	first, second, hasMinor := strings.Cut(version, ".")
	a, err := strconv.ParseUint(first, 10, 16)
	if err != nil || a == 0 {
		return 0, 0, false
	}
	if !hasMinor {
		return int(a), -1, true
	}
	b, err := strconv.ParseUint(second, 10, 16)
	if err != nil {
		return 0, 0, false
	}
	return int(a), int(b), true
}

func (r TurnRecord) lowerReportedModel() bool {
	reported := firstNonEmpty(r.ServerModel, r.ResponseModel)
	wanted, wm, ok := releaseNumber(r.RequestedModel)
	got, gm, known := releaseNumber(reported)
	if !ok || !known {
		return false
	}
	if got != wanted {
		return got < wanted
	}
	if gm >= 0 && wm >= 0 && gm != wm {
		return gm < wm
	}
	for _, part := range strings.Split(strings.ToLower(reported), "-") {
		switch part {
		case "mini", "nano", "lite", "luna", "micro", "tiny", "small":
			return true
		}
	}
	return false
}

func (r TurnRecord) modelMismatch() bool {
	m := strings.ToLower(strings.TrimSpace(r.RequestedModel))
	other := strings.ToLower(strings.TrimSpace(firstNonEmpty(r.ServerModel, r.ResponseModel)))
	if m == "" || other == "" || other == m {
		return false
	}
	// A dated snapshot of the requested model is not a different family.
	if suffix, ok := strings.CutPrefix(other, m+"-"); ok {
		if _, err := time.Parse("2006-01-02", suffix); err == nil {
			return false
		}
	}
	return true
}

func (r *TurnRecord) normalizeSignal() {
	if r.Signal == "" {
		r.Signal = SignalMissing
		if r.SafetyBufferingEnabled {
			r.Signal = SignalOn
		}
	}
	r.SafetyBufferingEnabled = r.Signal == SignalOn
	if r.Signal != SignalMissing {
		r.CodexHeadersObserved = true
		r.MetadataObserved = true
	}
}

func (s *StateStore) classifyLocked(r *TurnRecord) {
	r.normalizeSignal()
	model := firstNonEmpty(r.RequestedModel, r.ResponseModel)
	r.FrontierModel = s.isFrontierModelLocked(model) || r.SafetyBufferingEnabled && !IsExcludedNonFrontierModel(model)
	switch {
	case !r.FrontierModel:
		r.Verdict = VerdictSkipped
		r.Note = "辅助模型或未识别的型号"
	case IsOpenAIAPIKeyHost(r.Upstream):
		r.Verdict = VerdictUnsupportedEndpoint
		r.Note = "官方 API 不适用此信号"
	case r.modelMismatch():
		r.Verdict = VerdictModelMismatch
		r.Note = "上游报告的模型名与请求不同，请核对别名与路由"
	case r.Signal == SignalOn:
		r.Verdict = VerdictNormal
		r.Note = "观察到安全缓冲开启"
	case r.Signal == SignalOff:
		r.Verdict = VerdictDisabled
		r.Note = "上游明确返回 false，不能据此推断模型"
	case r.Signal == SignalInvalid || r.Signal == SignalConflict:
		r.Verdict = VerdictUnverifiedRelay
		r.Note = "安全缓冲字段无效或相互矛盾"
	case !r.MetadataObserved || (!IsOfficialChatGPTHost(r.Upstream) && !r.TurnStateObserved):
		// Quota headers alone and past positive observations cannot establish
		// that a relay still forwards the relevant per-turn metadata.
		r.Verdict = VerdictUnverifiedRelay
		r.Note = "缺少可核对的请求元数据"
	default:
		r.Verdict = VerdictSuspect
		r.Note = "本次未观察到安全缓冲字段"
	}
}

func successfulStatus(s string) bool { return s == "" || s == "completed" }

func isPendingToolCall(item gjson.Result) bool {
	t := item.Get("type").String()
	switch t {
	case "web_search_call", "file_search_call", "code_interpreter_call", "image_generation_call":
		// Server-executed built-in tools complete within the same Responses turn
		// and are normally followed by a final assistant message.
		return false
	}
	return strings.HasSuffix(t, "_call") || t == "mcp_list_tools" || t == "mcp_approval_request"
}

func isCommentaryItem(item gjson.Result) bool {
	return item.Get("type").String() == "message" && item.Get("phase").String() == "commentary"
}

// isIntermediateOnlyResponse reports whether a completed response contains only
// intermediate steps (client tool calls or commentary without a final assistant
// message) and should therefore not be counted as a user-facing final turn.
func isIntermediateOnlyResponse(response gjson.Result) bool {
	hasPendingTool := false
	hasCommentary := false
	hasFinalMessage := false
	response.Get("output").ForEach(func(_, item gjson.Result) bool {
		if isPendingToolCall(item) {
			hasPendingTool = true
		}
		if item.Get("type").String() == "message" {
			if item.Get("phase").String() == "commentary" {
				hasCommentary = true
			} else {
				hasFinalMessage = true
			}
		}
		return true
	})
	if hasPendingTool {
		return true
	}
	return hasCommentary && !hasFinalMessage
}

func hasToolStep(response gjson.Result) bool {
	return isIntermediateOnlyResponse(response)
}

// A rejected reasoning parameter is a request compatibility error. In
// particular, metadata can arrive before a WebSocket validation failure.
// Persist only allowlisted labels, never upstream error text or body content.
func (s *StateStore) observeEffortError(r TurnRecord, payload []byte) {
	if r.ReasoningEffort != "disabled" && r.ReasoningEffort != "persistent" {
		return
	}
	e := gjson.ParseBytes(payload)
	if nested := e.Get("response.error"); nested.IsObject() {
		e = nested
	} else if nested := e.Get("error"); nested.IsObject() {
		e = nested
	}
	msg := strings.ToLower(e.Get("message").String())
	param := strings.ToLower(e.Get("param").String())
	if param != "reasoning.effort" && !(strings.Contains(msg, "reasoning.effort") && strings.Contains(msg, r.ReasoningEffort)) {
		return
	}
	code := e.Get("code").String()
	if code != "invalid_value" && code != "unsupported_value" && code != "invalid_enum_value" &&
		!strings.Contains(msg, "invalid") && !strings.Contains(msg, "not supported") && !strings.Contains(msg, "unsupported") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.routeID != s.routeID {
		return
	}
	acct := s.getOrCreateAccountLocked(r.AccountKey)
	acct.EffortIssue = "上游拒绝了 reasoning.effort=" + r.ReasoningEffort + "。本次请求未完成，未计入检测。"
	if r.ReasoningEffort == "persistent" {
		acct.EffortIssue += " Codex 0.179.0 的持续模式实际发送 disabled。"
	}
	acct.UpdatedAt = s.now().Format(time.RFC3339)
	s.snapshot.ActiveAccountKey = acct.AccountKey
	s.snapshot.UpdatedAt = acct.UpdatedAt
	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
}
