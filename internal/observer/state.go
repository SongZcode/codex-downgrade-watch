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

	MaxRecordedTurns = 100
	MissChainTTL     = 24 * time.Hour
	StaleAfter       = 24 * time.Hour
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

// TurnRecord captures one passively observed Codex turn (zero extra upstream calls).
type TurnRecord struct {
	Timestamp              string  `json:"timestamp"`
	Transport              string  `json:"transport"` // "http_sse", "http_json", "websocket"
	Upstream               string  `json:"upstream"`
	Path                   string  `json:"path"`
	RequestedModel         string  `json:"requested_model"`
	ResponseModel          string  `json:"response_model,omitempty"`
	FrontierModel          bool    `json:"frontier_model"`
	MetadataObserved       bool    `json:"metadata_observed"`
	CodexHeadersObserved   bool    `json:"codex_headers_observed"`
	SafetyBufferingEnabled bool    `json:"safety_buffering_enabled"`
	FasterModel            string  `json:"faster_model,omitempty"`
	PlanType               string  `json:"plan_type,omitempty"`
	Quota5hPercent         string  `json:"quota_5h_percent,omitempty"`
	Quota7dPercent         string  `json:"quota_7d_percent,omitempty"`
	OutputTokens           int     `json:"output_tokens,omitempty"`
	ReasoningTokens        int     `json:"reasoning_tokens,omitempty"`
	HTTPStatus             int     `json:"http_status,omitempty"`
	Verdict                Verdict `json:"verdict"`
	Note                   string  `json:"note,omitempty"`
}

// StateSnapshot is persisted to disk so CLI, MCP, and browser status all share it.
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
	LastModel               string          `json:"last_model,omitempty"`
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
			Version:           2,
			ListenAddr:        listenAddr,
			UpstreamURL:       upstreamURL,
			OverallVerdict:    VerdictNoData,
			OverallSummary:    "尚未观测到经旁路代理的前沿模型对话，正常发一轮 Codex 对话即可零消耗自动检测。",
			VerifiedUpstreams: map[string]bool{},
			RecentTurns:       []TurnRecord{},
		},
	}
	if existing, err := LoadSnapshot(path); err == nil && existing != nil {
		s.snapshot = *existing
		s.snapshot.Version = 2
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
			rec.Note = "非前沿安全缓冲模型（如 luna/mini/fast/生图），跳过降智判定"
		}
	case IsOpenAIAPIKeyHost(upHost) && !rec.SafetyBufferingEnabled:
		rec.Verdict = VerdictUnsupportedEndpoint
		if rec.Note == "" {
			rec.Note = "当前上游为 api.openai.com（API Key 按量接口），不走 ChatGPT OAuth 安全缓冲机制，无法用该响应头判定降智"
		}
	case rec.SafetyBufferingEnabled:
		rec.Verdict = VerdictNormal
		if rec.Note == "" {
			rec.Note = "返回 x-codex-safety-buffering-enabled: true，确认落在真实旗舰大模型"
		}
	case !rec.MetadataObserved || !relayVerified:
		rec.Verdict = VerdictUnverifiedRelay
		if rec.Note == "" {
			if rec.Transport == "websocket" && !rec.MetadataObserved {
				rec.Note = "WebSocket 未收到 codex.response.metadata 元数据帧：中转站可能未透传该事件，无法判定是否降智"
			} else {
				rec.Note = "未观测到任何 x-codex-* 协议响应头：中转站可能默认剥离了自定义头（无法确认是中转站剥离还是账号降智）"
			}
		}
	default:
		rec.Verdict = VerdictDowngraded
		if rec.Note == "" {
			rec.Note = "前沿模型缺失 x-codex-safety-buffering-enabled: true，疑似被静默路由到小模型"
		}
	}

	s.snapshot.RecentTurns = append(s.snapshot.RecentTurns, rec)
	if len(s.snapshot.RecentTurns) > MaxRecordedTurns {
		s.snapshot.RecentTurns = s.snapshot.RecentTurns[len(s.snapshot.RecentTurns)-MaxRecordedTurns:]
	}
	s.snapshot.UpdatedAt = rec.Timestamp
	s.recomputeLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) Clear() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.RecentTurns = []TurnRecord{}
	s.snapshot.VerifiedUpstreams = map[string]bool{}
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	s.recomputeLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recomputeStaleLocked()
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
	lastTS := snap.LastNormalAt
	if snap.LastMissingAt > lastTS {
		lastTS = snap.LastMissingAt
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
	snap.LastModel = ""
	snap.MixedPoolWarning = ""
	snap.Stale = false

	// First pass: capture any upstream confirmed to emit safety-buffering headers.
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
		if t.RequestedModel != "" {
			snap.LastModel = t.RequestedModel
		} else if t.ResponseModel != "" {
			snap.LastModel = t.ResponseModel
		}
		if !t.FrontierModel {
			continue
		}
		upHost := normalizeHost(t.Upstream)
		if IsOpenAIAPIKeyHost(upHost) && !t.SafetyBufferingEnabled {
			unsupportedEndpointTurns++
			continue
		}
		if t.Verdict == VerdictUnverifiedRelay {
			snap.FrontierUnverifiedTurns++
			continue
		}
		if !t.MetadataObserved {
			snap.FrontierUnverifiedTurns++
			continue
		}

		snap.FrontierTurns++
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
				// Gap exceeds TTL: start a fresh consecutive-miss chain.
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

	// Check for mixed-pool behavior in the latest 10 evaluated frontier turns.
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
			snap.MixedPoolWarning = "最近 10 轮前沿模型观测中同时出现正常与缺失信号：当前多号轮询池可能混有部分降智账号，单次正常回复重置了连续缺失计数。"
		}
	}

	switch {
	case snap.FrontierTurns == 0 && unsupportedEndpointTurns > 0:
		snap.OverallVerdict = VerdictUnsupportedEndpoint
		snap.OverallSummary = "当前指向 api.openai.com（API Key 按量计费接口），该接口不经过 ChatGPT OAuth 安全缓冲层，不适用 x-codex-safety-buffering-enabled 降智判定。"
	case snap.FrontierTurns == 0 && snap.FrontierUnverifiedTurns > 0:
		snap.OverallVerdict = VerdictUnverifiedRelay
		snap.OverallSummary = "已观测到前沿模型对话，但上游未返回任何 x-codex-* 响应头或 WS codex.response.metadata 帧：当前中转站很可能默认剥离了自定义响应头（无法确认是否降智，请确认中转站已放行 x-codex-safety-buffering-enabled）。"
	case snap.FrontierTurns == 0:
		snap.OverallVerdict = VerdictNoData
		snap.OverallSummary = "尚未观测到经旁路代理的前沿模型对话（如 gpt-6.3-astra / gpt-6.2-sol）。正常发一轮 Codex 消息即可零消耗自动检测。"
	case snap.ConsecutiveMisses == 0:
		snap.OverallVerdict = VerdictNormal
		snap.OverallSummary = "正常：最近前沿模型回合均返回 x-codex-safety-buffering-enabled: true，未发生隐性降智路由。"
	case snap.ConsecutiveMisses == 1:
		snap.OverallVerdict = VerdictSuspect
		snap.OverallSummary = "疑似降智（1/2）：最近 1 次前沿模型回合缺失 x-codex-safety-buffering-enabled: true，建议再观察 1 轮确认。"
	default:
		snap.OverallVerdict = VerdictDowngraded
		snap.OverallSummary = "已确认降智：前沿模型连续多次缺失 x-codex-safety-buffering-enabled: true，当前账号/线路很可能被静默路由至小模型。"
	}

	s.recomputeStaleLocked()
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
