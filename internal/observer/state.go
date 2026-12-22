package observer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	HeaderSafetyBufferingEnabled     = "x-codex-safety-buffering-enabled"
	HeaderSafetyBufferingFasterModel = "x-codex-safety-buffering-faster-model"
	HeaderPlanType                   = "x-codex-plan-type"
	HeaderPrimaryUsedPercent         = "x-codex-primary-used-percent"
	HeaderSecondaryUsedPercent       = "x-codex-secondary-used-percent"

	MaxRecordedTurns     = 100
	MissChainTTL         = 24 * time.Hour
	StaleAfter           = 24 * time.Hour
	DowngradeAlertRepeat = 24 * time.Hour
)

// Verdict represents the downgrade assessment for a turn or overall state.
type Verdict string

const (
	VerdictNormal              Verdict = "normal"
	VerdictSuspect             Verdict = "suspect"
	VerdictDowngraded          Verdict = "downgraded"
	VerdictUnverifiedRelay     Verdict = "unverified_relay"
	VerdictUnsupportedEndpoint Verdict = "unsupported_endpoint"
	VerdictSkipped             Verdict = "skipped"
	VerdictNoData              Verdict = "no_data"
)

// AlertKind classifies an inline alert injected into a Codex reply.
type AlertKind string

const (
	AlertNone       AlertKind = ""
	AlertDowngraded AlertKind = "downgraded"
	AlertStillDown  AlertKind = "still_downgraded"
	AlertRecovered  AlertKind = "recovered"
	AlertSimulated  AlertKind = "simulated"
)

// TurnRecord captures one passively observed Codex turn (zero extra upstream calls).
type TurnRecord struct {
	Timestamp              string    `json:"timestamp"`
	Transport              string    `json:"transport"` // "http_sse", "http_json", "websocket"
	Upstream               string    `json:"upstream"`
	Path                   string    `json:"path"`
	RequestedModel         string    `json:"requested_model"`
	ResponseModel          string    `json:"response_model,omitempty"`
	FrontierModel          bool      `json:"frontier_model"`
	MetadataObserved       bool      `json:"metadata_observed"`
	CodexHeadersObserved   bool      `json:"codex_headers_observed"`
	SafetyBufferingEnabled bool      `json:"safety_buffering_enabled"`
	FasterModel            string    `json:"faster_model,omitempty"`
	PlanType               string    `json:"plan_type,omitempty"`
	Quota5hPercent         string    `json:"quota_5h_percent,omitempty"`
	Quota7dPercent         string    `json:"quota_7d_percent,omitempty"`
	OutputTokens           int       `json:"output_tokens,omitempty"`
	ReasoningTokens        int       `json:"reasoning_tokens,omitempty"`
	HTTPStatus             int       `json:"http_status,omitempty"`
	Verdict                Verdict   `json:"verdict"`
	AlertKind              AlertKind `json:"alert_kind,omitempty"`
	Note                   string    `json:"note,omitempty"`
}

// StateSnapshot is persisted to disk so CLI and local status share it.
type StateSnapshot struct {
	Version                 int             `json:"version"`
	UpdatedAt               string          `json:"updated_at"`
	ListenAddr              string          `json:"listen_addr,omitempty"`
	UpstreamURL             string          `json:"upstream_url,omitempty"`
	OverallVerdict          Verdict         `json:"overall_verdict"`
	OverallSummary          string          `json:"overall_summary"`
	ConsecutiveMisses       int             `json:"consecutive_misses"`
	TotalObservedTurns      int             `json:"total_observed_turns"`
	FrontierTurns           int             `json:"frontier_turns"`
	FrontierNormalTurns     int             `json:"frontier_normal_turns"`
	FrontierMissingTurns    int             `json:"frontier_missing_turns"`
	FrontierUnverifiedTurns int             `json:"frontier_unverified_turns"`
	LastNormalAt            string          `json:"last_normal_at,omitempty"`
	LastMissingAt           string          `json:"last_missing_at,omitempty"`
	LastCheckedAt           string          `json:"last_checked_at,omitempty"`
	LastModel               string          `json:"last_model,omitempty"`
	DowngradeSince          string          `json:"downgrade_since,omitempty"`
	RecoveredAt             string          `json:"recovered_at,omitempty"`
	LastDowngradeSince      string          `json:"last_downgrade_since,omitempty"`
	LastAlertedAt           string          `json:"last_alerted_at,omitempty"`
	LastAlertKind           AlertKind       `json:"last_alert_kind,omitempty"`
	Retesting               bool            `json:"retesting,omitempty"`
	RetestRequestedAt       string          `json:"retest_requested_at,omitempty"`
	PendingSimulation       string          `json:"pending_simulation,omitempty"` // "", "downgraded", "still", "recovered"
	InlineAlertsDisabled    bool            `json:"inline_alerts_disabled,omitempty"`
	MixedPoolWarning        string          `json:"mixed_pool_warning,omitempty"`
	Stale                   bool            `json:"stale,omitempty"`
	VerifiedUpstreams       map[string]bool `json:"verified_upstreams,omitempty"`
	RecentTurns             []TurnRecord    `json:"recent_turns"`
}

// IsOfficialChatGPTHost reports whether host is an official ChatGPT Codex backend.
func IsOfficialChatGPTHost(host string) bool {
	h := normalizeHost(host)
	return h == "chatgpt.com" || h == "chat.openai.com" || h == "chatgpt-staging.com" ||
		strings.HasSuffix(h, ".chatgpt.com")
}

// IsOpenAIAPIKeyHost reports whether host is the standard pay-as-you-go OpenAI Developer API.
func IsOpenAIAPIKeyHost(host string) bool {
	h := normalizeHost(host)
	return h == "api.openai.com"
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if idx := strings.LastIndex(h, ":"); idx > 0 && !strings.Contains(h[idx:], "]") {
		h = h[:idx]
	}
	return strings.Trim(h, "[]")
}

// IsFrontierSafetyBufferedModel reports whether model is an OpenAI frontier Codex model
// expected to emit x-codex-safety-buffering-enabled: true when NOT downgraded.
func IsFrontierSafetyBufferedModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	for _, excluded := range []string{
		"luna",
		"mini",
		"nano",
		"spark",
		"fast",
		"lite",
		"flash",
		"micro",
		"tiny",
		"small",
		"image",
		"audio",
		"whisper",
		"tts",
		"transcribe",
		"realtime",
		"embed",
		"moderation",
		"auto-review",
		"reserve",
	} {
		if strings.Contains(m, excluded) {
			return false
		}
	}
	if strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "gpt-7") {
		return true
	}
	if extra := strings.TrimSpace(os.Getenv("CODEX_DOWNGRADE_FRONTIER_PREFIXES")); extra != "" {
		for _, p := range strings.Split(extra, ",") {
			p = strings.ToLower(strings.TrimSpace(p))
			if p != "" && strings.HasPrefix(m, p) {
				return true
			}
		}
	}
	return false
}

// FormatHumanDuration renders a duration in plain Chinese (e.g. "3 天 2 小时", "4 小时", "18 分钟", "不到 1 分钟").
func FormatHumanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return "不到 1 分钟"
	}
	days := int(d / (24 * time.Hour))
	hours := int((d % (24 * time.Hour)) / time.Hour)
	mins := int((d % time.Hour) / time.Minute)
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case days > 0:
		return fmt.Sprintf("%d 天", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%d 小时", hours)
	default:
		return fmt.Sprintf("%d 分钟", mins)
	}
}

func formatLocalShortTime(t time.Time) string {
	lt := t.In(time.Local)
	now := time.Now().In(time.Local)
	if lt.Year() == now.Year() && lt.YearDay() == now.YearDay() {
		return "今天 " + lt.Format("15:04")
	}
	return lt.Format("01-02 15:04")
}

// StateStore manages thread-safe passive turn history persisted as atomic JSON.
type StateStore struct {
	mu       sync.Mutex
	path     string
	nowFn    func() time.Time
	snapshot StateSnapshot
}

func NewStateStore(path, listenAddr, upstreamURL string) (*StateStore, error) {
	s := &StateStore{
		path:  path,
		nowFn: time.Now,
		snapshot: StateSnapshot{
			Version:           4,
			ListenAddr:        listenAddr,
			UpstreamURL:       upstreamURL,
			OverallVerdict:    VerdictNoData,
			OverallSummary:    "还没有检测记录。正常跟 Codex 聊一句话，平时隐身不打扰，降智会自动报警。",
			VerifiedUpstreams: map[string]bool{},
			RecentTurns:       []TurnRecord{},
		},
	}
	if existing, err := LoadSnapshot(path); err == nil && existing != nil {
		s.snapshot = *existing
		s.snapshot.Version = 4
		if s.snapshot.VerifiedUpstreams == nil {
			s.snapshot.VerifiedUpstreams = map[string]bool{}
		}
		if listenAddr != "" {
			s.snapshot.ListenAddr = listenAddr
		}
		if upstreamURL != "" {
			s.snapshot.UpstreamURL = upstreamURL
		}
		s.recomputeLocked()
	}
	_ = s.persistLocked()
	return s, nil
}

func (s *StateStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func LoadSnapshot(path string) (*StateSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snap StateSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	if snap.RecentTurns == nil {
		snap.RecentTurns = []TurnRecord{}
	}
	if snap.VerifiedUpstreams == nil {
		snap.VerifiedUpstreams = map[string]bool{}
	}
	return &snap, nil
}

// SetSimulation arms a one-shot simulated inline alert for end-to-end visual testing
// inside Codex ("downgraded", "still", "recovered", or "" / "off" to disarm).
func (s *StateStore) SetSimulation(mode string) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case "downgrade", "downgraded":
		s.snapshot.PendingSimulation = "downgraded"
	case "still", "still_downgraded":
		s.snapshot.PendingSimulation = "still"
	case "recover", "recovered":
		s.snapshot.PendingSimulation = "recovered"
	default:
		s.snapshot.PendingSimulation = ""
	}
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	_ = s.persistLocked()
	return s.cloneLocked()
}

// PeekAlertForTurn decides BEFORE the final response text finishes whether this
// turn should append an inline alert banner inside Codex (0 extra tokens).
func (s *StateStore) PeekAlertForTurn(model, upstreamHost string, metadataObserved, codexHeadersObserved, safetyBufferingEnabled bool) (AlertKind, string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.snapshot.InlineAlertsDisabled {
		return AlertNone, ""
	}
	now := s.now()

	// 1. One-shot E2E simulation mode (for testing alert rendering inside Codex).
	if sim := s.snapshot.PendingSimulation; sim != "" {
		// Only inject on frontier models (or unknown model before response.created) so
		// background auto-review / luna helper calls don't steal the simulation!
		if model != "" && !IsFrontierSafetyBufferedModel(model) {
			return AlertNone, ""
		}
		switch sim {
		case "downgraded":
			return AlertSimulated, fmt.Sprintf(
				"\n\n---\n> 🚨 **【降智警报·演练】当前账号已被偷偷切到小模型**（发现于 %s）。刚才这条回答未命中真实旗舰大模型，建议先换号或停用；过几天随便聊一句会自动检测是否恢复。",
				formatLocalShortTime(now),
			)
		case "still":
			return AlertSimulated, "\n\n---\n> 🔴 **【仍未恢复·演练】当前账号已持续降智 3 天 2 小时**。刚才复测仍落在小模型上，建议继续等几天再试。"
		case "recovered":
			return AlertSimulated, "\n\n---\n> 🎉 **【已恢复正常·演练】当前账号已恢复为真实旗舰大模型！**（此前降智共持续 3 天 2 小时，现在可以放心使用了。）"
		}
	}

	// 2. Real zero-token pure-code detection.
	if !IsFrontierSafetyBufferedModel(model) {
		return AlertNone, ""
	}
	upHost := normalizeHost(upstreamHost)
	if IsOpenAIAPIKeyHost(upHost) && !safetyBufferingEnabled {
		return AlertNone, ""
	}

	// Case A: Account just RECOVERED from a previously confirmed downgrade!
	if safetyBufferingEnabled {
		if s.snapshot.DowngradeSince != "" {
			durText := ""
			if ts, err := time.Parse(time.RFC3339, s.snapshot.DowngradeSince); err == nil {
				durText = fmt.Sprintf("（此前降智共持续 %s）", FormatHumanDuration(now.Sub(ts)))
			}
			return AlertRecovered, fmt.Sprintf(
				"\n\n---\n> 🎉 **【已恢复正常】当前账号已恢复为真实旗舰大模型！**%s现在可以放心正常使用了。",
				durText,
			)
		}
		// Normal healthy turn -> 100% silent, zero modification!
		return AlertNone, ""
	}

	// Case B: Missing safety-buffering header on a frontier model.
	relayVerified := s.snapshot.VerifiedUpstreams[upHost] || codexHeadersObserved || IsOfficialChatGPTHost(upHost)
	if !metadataObserved || !relayVerified {
		// Unverified relay: never false-alarm inside Codex chat.
		return AlertNone, ""
	}

	// Compute projected consecutive misses (respecting 24h TTL).
	projectedMisses := s.snapshot.ConsecutiveMisses
	if projectedMisses > 0 && s.snapshot.LastMissingAt != "" {
		if lastT, err := time.Parse(time.RFC3339, s.snapshot.LastMissingAt); err == nil && now.Sub(lastT) > MissChainTTL {
			projectedMisses = 0
		}
	}
	projectedMisses++

	// Case B1: Already known downgraded AND initial alarm was already displayed before ->
	// remind at most once per 24h (or when in explicit Retesting mode).
	if s.snapshot.DowngradeSince != "" && s.snapshot.LastAlertedAt != "" {
		shouldRemind := s.snapshot.Retesting
		if !shouldRemind {
			if lastAlert, err := time.Parse(time.RFC3339, s.snapshot.LastAlertedAt); err == nil && now.Sub(lastAlert) >= DowngradeAlertRepeat {
				shouldRemind = true
			}
		}
		if !shouldRemind {
			return AlertNone, ""
		}
		dur := ""
		sinceLabel := ""
		if ts, err := time.Parse(time.RFC3339, s.snapshot.DowngradeSince); err == nil {
			dur = FormatHumanDuration(now.Sub(ts))
			sinceLabel = formatLocalShortTime(ts)
		}
		return AlertStillDown, fmt.Sprintf(
			"\n\n---\n> 🔴 **【仍未恢复】当前账号已持续降智 %s**（自 %s 起）。刚才复测仍落在小模型上，建议继续观察。",
			firstNonEmpty(dur, "一段时间"),
			firstNonEmpty(sinceLabel, s.snapshot.DowngradeSince),
		)
	}

	// Case B2: Newly confirmed downgrade (reaches 2 consecutive misses, or deferred from a tool-call turn)!
	if projectedMisses >= 2 || s.snapshot.DowngradeSince != "" {
		sinceTime := now
		if s.snapshot.DowngradeSince != "" {
			if ts, err := time.Parse(time.RFC3339, s.snapshot.DowngradeSince); err == nil {
				sinceTime = ts
			}
		}
		return AlertDowngraded, fmt.Sprintf(
			"\n\n---\n> 🚨 **【降智警报】当前账号已被偷偷切到小模型**（发现于 %s）。刚才这条回答未命中真实旗舰大模型，建议先换号或停用；过几天随便发一句会自动检测是否恢复。",
			formatLocalShortTime(sinceTime),
		)
	}

	// Single 1st miss (suspect) -> wait for 2nd miss before alerting (zero false alarms).
	return AlertNone, ""
}

// MarkAlertDisplayed records that an inline alert was visibly appended to an
// assistant text reply (disarming one-shot simulation and updating anti-spam clock).
func (s *StateStore) MarkAlertDisplayed(kind AlertKind) {
	if kind == AlertNone {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == AlertSimulated {
		s.snapshot.PendingSimulation = ""
		s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
		_ = s.persistLocked()
		return
	}
	s.snapshot.LastAlertedAt = s.now().Format(time.RFC3339)
	s.snapshot.LastAlertKind = kind
	_ = s.persistLocked()
}

func (s *StateStore) Record(rec TurnRecord) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	if rec.Timestamp == "" {
		rec.Timestamp = s.now().Format(time.RFC3339)
	}
	if rec.SafetyBufferingEnabled {
		rec.CodexHeadersObserved = true
		rec.MetadataObserved = true
		if h := normalizeHost(rec.Upstream); h != "" {
			if s.snapshot.VerifiedUpstreams == nil {
				s.snapshot.VerifiedUpstreams = map[string]bool{}
			}
			s.snapshot.VerifiedUpstreams[h] = true
		}
	}

	modelForCheck := rec.RequestedModel
	if modelForCheck == "" {
		modelForCheck = rec.ResponseModel
	}
	rec.FrontierModel = IsFrontierSafetyBufferedModel(modelForCheck)
	upHost := normalizeHost(rec.Upstream)
	relayVerified := s.snapshot.VerifiedUpstreams[upHost] || rec.CodexHeadersObserved || IsOfficialChatGPTHost(upHost)

	switch {
	case !rec.FrontierModel:
		rec.Verdict = VerdictSkipped
		if rec.Note == "" {
			rec.Note = "系统辅助/小模型调用，不参与降智判断"
		}
	case IsOpenAIAPIKeyHost(upHost) && !rec.SafetyBufferingEnabled:
		rec.Verdict = VerdictUnsupportedEndpoint
		if rec.Note == "" {
			rec.Note = "API Key 按量接口，不适用降智检测"
		}
	case rec.SafetyBufferingEnabled:
		rec.Verdict = VerdictNormal
		if rec.Note == "" {
			rec.Note = "正常，使用的是真实旗舰大模型"
		}
	case !rec.MetadataObserved || !relayVerified:
		rec.Verdict = VerdictUnverifiedRelay
		if rec.Note == "" {
			rec.Note = "中转站未透传检测信号，无法判断是否降智"
		}
	default:
		rec.Verdict = VerdictDowngraded
		if rec.Note == "" {
			rec.Note = "疑似被偷偷切到小模型"
		}
	}

	s.snapshot.RecentTurns = append(s.snapshot.RecentTurns, rec)
	if len(s.snapshot.RecentTurns) > MaxRecordedTurns {
		s.snapshot.RecentTurns = s.snapshot.RecentTurns[len(s.snapshot.RecentTurns)-MaxRecordedTurns:]
	}
	s.snapshot.UpdatedAt = rec.Timestamp

	if rec.FrontierModel && (rec.Verdict == VerdictNormal || rec.Verdict == VerdictDowngraded) {
		s.snapshot.Retesting = false
		s.snapshot.RetestRequestedAt = ""
	}
	if rec.AlertKind == AlertSimulated {
		s.snapshot.PendingSimulation = ""
	} else if rec.AlertKind != AlertNone {
		s.snapshot.LastAlertedAt = rec.Timestamp
		s.snapshot.LastAlertKind = rec.AlertKind
	}

	prevDowngradeSince := s.snapshot.DowngradeSince
	s.recomputeLocked()

	if s.snapshot.OverallVerdict == VerdictDowngraded {
		if s.snapshot.DowngradeSince == "" {
			s.snapshot.DowngradeSince = firstNonEmpty(s.snapshot.LastMissingAt, rec.Timestamp)
		}
		s.snapshot.RecoveredAt = ""
	} else if s.snapshot.OverallVerdict == VerdictNormal && prevDowngradeSince != "" {
		s.snapshot.LastDowngradeSince = prevDowngradeSince
		s.snapshot.RecoveredAt = firstNonEmpty(s.snapshot.LastNormalAt, rec.Timestamp)
		s.snapshot.DowngradeSince = ""
		s.snapshot.LastAlertedAt = ""
		s.snapshot.LastAlertKind = AlertNone
		s.buildHumanSummaryLocked()
	} else if s.snapshot.OverallVerdict == VerdictSuspect && prevDowngradeSince != "" {
		s.snapshot.DowngradeSince = prevDowngradeSince
		s.buildHumanSummaryLocked()
	}

	_ = s.persistLocked()
	return s.cloneLocked()
}

// StartRetest prepares a fresh recovery check while preserving DowngradeSince
// and VerifiedUpstreams so the user can check days later whether they recovered.
func (s *StateStore) StartRetest() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(time.RFC3339)
	s.snapshot.RecentTurns = []TurnRecord{}
	s.snapshot.Retesting = true
	s.snapshot.RetestRequestedAt = nowStr
	s.snapshot.UpdatedAt = nowStr
	s.recomputeLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

// Clear wipes everything (for switching to a different account or relay).
func (s *StateStore) Clear() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.RecentTurns = []TurnRecord{}
	s.snapshot.VerifiedUpstreams = map[string]bool{}
	s.snapshot.DowngradeSince = ""
	s.snapshot.RecoveredAt = ""
	s.snapshot.LastDowngradeSince = ""
	s.snapshot.LastAlertedAt = ""
	s.snapshot.LastAlertKind = AlertNone
	s.snapshot.Retesting = false
	s.snapshot.RetestRequestedAt = ""
	s.snapshot.PendingSimulation = ""
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	s.recomputeLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recomputeStaleLocked()
	s.buildHumanSummaryLocked()
	return s.cloneLocked()
}

func (s *StateStore) cloneLocked() StateSnapshot {
	cp := s.snapshot
	cp.RecentTurns = append([]TurnRecord(nil), s.snapshot.RecentTurns...)
	if s.snapshot.VerifiedUpstreams != nil {
		cp.VerifiedUpstreams = make(map[string]bool, len(s.snapshot.VerifiedUpstreams))
		for k, v := range s.snapshot.VerifiedUpstreams {
			cp.VerifiedUpstreams[k] = v
		}
	}
	return cp
}

func (s *StateStore) recomputeStaleLocked() {
	snap := &s.snapshot
	snap.Stale = false
	if snap.FrontierTurns == 0 {
		return
	}
	lastTS := snap.LastCheckedAt
	if lastTS == "" {
		lastTS = snap.LastNormalAt
		if snap.LastMissingAt > lastTS {
			lastTS = snap.LastMissingAt
		}
	}
	if lastTS == "" {
		return
	}
	if ts, err := time.Parse(time.RFC3339, lastTS); err == nil {
		if s.now().Sub(ts) > StaleAfter {
			snap.Stale = true
		}
	}
}

func (s *StateStore) recomputeLocked() {
	snap := &s.snapshot
	if snap.VerifiedUpstreams == nil {
		snap.VerifiedUpstreams = map[string]bool{}
	}
	snap.TotalObservedTurns = len(snap.RecentTurns)
	snap.FrontierTurns = 0
	snap.FrontierNormalTurns = 0
	snap.FrontierMissingTurns = 0
	snap.FrontierUnverifiedTurns = 0
	snap.ConsecutiveMisses = 0
	snap.LastNormalAt = ""
	snap.LastMissingAt = ""
	snap.LastCheckedAt = ""
	snap.LastModel = ""
	snap.MixedPoolWarning = ""
	snap.Stale = false

	for _, t := range snap.RecentTurns {
		if t.SafetyBufferingEnabled {
			if h := normalizeHost(t.Upstream); h != "" {
				snap.VerifiedUpstreams[h] = true
			}
		}
	}

	var lastMissTime time.Time
	var unsupportedEndpointTurns int
	type recentFrontierOutcome struct {
		normal bool
	}
	recentEvaluated := make([]recentFrontierOutcome, 0, 12)

	for _, t := range snap.RecentTurns {
		if !t.FrontierModel {
			continue
		}
		if t.RequestedModel != "" {
			snap.LastModel = t.RequestedModel
		} else if t.ResponseModel != "" {
			snap.LastModel = t.ResponseModel
		}
		upHost := normalizeHost(t.Upstream)
		if IsOpenAIAPIKeyHost(upHost) && !t.SafetyBufferingEnabled {
			unsupportedEndpointTurns++
			snap.LastCheckedAt = t.Timestamp
			continue
		}
		if t.Verdict == VerdictUnverifiedRelay || !t.MetadataObserved {
			snap.FrontierUnverifiedTurns++
			snap.LastCheckedAt = t.Timestamp
			continue
		}

		snap.FrontierTurns++
		snap.LastCheckedAt = t.Timestamp
		if t.SafetyBufferingEnabled {
			snap.FrontierNormalTurns++
			snap.ConsecutiveMisses = 0
			lastMissTime = time.Time{}
			snap.LastNormalAt = t.Timestamp
			recentEvaluated = append(recentEvaluated, recentFrontierOutcome{normal: true})
		} else {
			snap.FrontierMissingTurns++
			turnTime, parseErr := time.Parse(time.RFC3339, t.Timestamp)
			if parseErr == nil && !lastMissTime.IsZero() && turnTime.Sub(lastMissTime) > MissChainTTL {
				snap.ConsecutiveMisses = 1
			} else {
				snap.ConsecutiveMisses++
			}
			if parseErr == nil {
				lastMissTime = turnTime
			}
			snap.LastMissingAt = t.Timestamp
			recentEvaluated = append(recentEvaluated, recentFrontierOutcome{normal: false})
		}
	}

	if len(recentEvaluated) >= 2 {
		window := recentEvaluated
		if len(window) > 10 {
			window = window[len(window)-10:]
		}
		hasNormal, hasMiss := false, false
		for _, o := range window {
			if o.normal {
				hasNormal = true
			} else {
				hasMiss = true
			}
		}
		if hasNormal && hasMiss && snap.ConsecutiveMisses == 0 {
			snap.MixedPoolWarning = "你连的可能是多号中转池：刚才正常，但最近几次里夹杂过降智号。"
		}
	}

	switch {
	case snap.FrontierTurns == 0 && unsupportedEndpointTurns > 0:
		snap.OverallVerdict = VerdictUnsupportedEndpoint
	case snap.FrontierTurns == 0 && snap.FrontierUnverifiedTurns > 0:
		snap.OverallVerdict = VerdictUnverifiedRelay
	case snap.FrontierTurns == 0:
		snap.OverallVerdict = VerdictNoData
	case snap.ConsecutiveMisses == 0:
		snap.OverallVerdict = VerdictNormal
	case snap.ConsecutiveMisses == 1:
		snap.OverallVerdict = VerdictSuspect
	default:
		snap.OverallVerdict = VerdictDowngraded
	}

	s.recomputeStaleLocked()
	s.buildHumanSummaryLocked()
}

func (s *StateStore) buildHumanSummaryLocked() {
	snap := &s.snapshot
	now := s.now()

	switch snap.OverallVerdict {
	case VerdictUnsupportedEndpoint:
		snap.OverallSummary = "当前是按量付费 API Key 接口（api.openai.com），不存在 ChatGPT 账号降智问题，无需检测。"
	case VerdictUnverifiedRelay:
		snap.OverallSummary = "你连的中转站过滤掉了检测信号，所以暂时没法判断是否降智（不是说你降智了）。"
	case VerdictNoData:
		if snap.Retesting && snap.DowngradeSince != "" {
			dur := ""
			if ts, err := time.Parse(time.RFC3339, snap.DowngradeSince); err == nil {
				dur = "（已降智 " + FormatHumanDuration(now.Sub(ts)) + "）"
			}
			snap.OverallSummary = "正在等待复测" + dur + "：去 Codex 随便发一句话，回复末尾会自动提示有没有恢复。"
		} else if snap.Retesting {
			snap.OverallSummary = "正在等待重新检测：去 Codex 随便发一句话即可。"
		} else {
			snap.OverallSummary = "还没有检测记录。平时正常用 Codex 就行，正常时完全隐身，一降智会自动在回复底部报警。"
		}
	case VerdictNormal:
		if snap.RecoveredAt != "" && snap.LastDowngradeSince != "" {
			durText := ""
			tStart, err1 := time.Parse(time.RFC3339, snap.LastDowngradeSince)
			tEnd, err2 := time.Parse(time.RFC3339, snap.RecoveredAt)
			if err1 == nil && err2 == nil && tEnd.After(tStart) {
				durText = "（此前降智持续了 " + FormatHumanDuration(tEnd.Sub(tStart)) + "）"
			}
			snap.OverallSummary = "已恢复正常！" + durText + "现在用的是真实的旗舰大模型，放心使用。"
		} else {
			snap.OverallSummary = "当前没有降智，正在使用真实的旗舰大模型，可以放心用。"
		}
	case VerdictSuspect:
		if snap.DowngradeSince != "" {
			dur := ""
			if ts, err := time.Parse(time.RFC3339, snap.DowngradeSince); err == nil {
				dur = "（自首次发现起已持续 " + FormatHumanDuration(now.Sub(ts)) + "）"
			}
			snap.OverallSummary = "刚刚复测仍异常，大概率还没恢复" + dur + "，再聊一句即可最终确认。"
		} else {
			snap.OverallSummary = "刚刚有 1 次疑似降智，请再跟 Codex 聊一句即可确认。"
		}
	case VerdictDowngraded:
		dur := ""
		if snap.DowngradeSince != "" {
			if ts, err := time.Parse(time.RFC3339, snap.DowngradeSince); err == nil {
				dur = "已持续 " + FormatHumanDuration(now.Sub(ts)) + "。"
			}
		}
		snap.OverallSummary = "确认已被降智（被偷偷切到小模型了）。" + dur + "建议先停用此号，过几天随便发一句会自动提示有没有恢复。"
	}
}

func (s *StateStore) persistLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.snapshot, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", s.path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	var lastErr error
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = 5
	}
	for i := 0; i < attempts; i++ {
		if err := os.Rename(tmp, s.path); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = os.Remove(tmp)
	return lastErr
}
