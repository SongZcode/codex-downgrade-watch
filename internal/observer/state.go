package observer

import (
	"encoding/json"
	"os"
	"path/filepath"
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
)

// Verdict represents the downgrade assessment for a turn or overall state.
type Verdict string

const (
	VerdictNormal     Verdict = "normal"
	VerdictSuspect    Verdict = "suspect"
	VerdictDowngraded Verdict = "downgraded"
	VerdictSkipped    Verdict = "skipped"
	VerdictNoData     Verdict = "no_data"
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
	Version              int          `json:"version"`
	UpdatedAt            string       `json:"updated_at"`
	ListenAddr           string       `json:"listen_addr,omitempty"`
	UpstreamURL          string       `json:"upstream_url,omitempty"`
	OverallVerdict       Verdict      `json:"overall_verdict"`
	OverallSummary       string       `json:"overall_summary"`
	ConsecutiveMisses    int          `json:"consecutive_misses"`
	TotalObservedTurns   int          `json:"total_observed_turns"`
	FrontierTurns        int          `json:"frontier_turns"`
	FrontierNormalTurns  int          `json:"frontier_normal_turns"`
	FrontierMissingTurns int          `json:"frontier_missing_turns"`
	LastNormalAt         string       `json:"last_normal_at,omitempty"`
	LastMissingAt        string       `json:"last_missing_at,omitempty"`
	LastModel            string       `json:"last_model,omitempty"`
	RecentTurns          []TurnRecord `json:"recent_turns"`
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
	return strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "gpt-7")
}

// StateStore manages thread-safe passive turn history persisted as atomic JSON.
type StateStore struct {
	mu       sync.Mutex
	path     string
	snapshot StateSnapshot
}

func NewStateStore(path, listenAddr, upstreamURL string) (*StateStore, error) {
	s := &StateStore{
		path: path,
		snapshot: StateSnapshot{
			Version:        1,
			ListenAddr:     listenAddr,
			UpstreamURL:    upstreamURL,
			OverallVerdict: VerdictNoData,
			OverallSummary: "尚未观测到经旁路代理的前沿模型对话，正常发一轮 Codex 对话即可零消耗自动检测。",
			RecentTurns:    []TurnRecord{},
		},
	}
	if existing, err := LoadSnapshot(path); err == nil && existing != nil {
		s.snapshot = *existing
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
	return &snap, nil
}

func (s *StateStore) Record(rec TurnRecord) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	modelForCheck := rec.RequestedModel
	if modelForCheck == "" {
		modelForCheck = rec.ResponseModel
	}
	rec.FrontierModel = IsFrontierSafetyBufferedModel(modelForCheck)
	if !rec.FrontierModel {
		rec.Verdict = VerdictSkipped
		if rec.Note == "" {
			rec.Note = "非前沿安全缓冲模型（如 luna/mini/生图），跳过降智判定"
		}
	} else if !rec.MetadataObserved {
		rec.Verdict = VerdictSkipped
		if rec.Note == "" {
			rec.Note = "未观测到完整响应元数据帧，不计为缺失"
		}
	} else if rec.SafetyBufferingEnabled {
		rec.Verdict = VerdictNormal
		if rec.Note == "" {
			rec.Note = "返回 x-codex-safety-buffering-enabled: true，确认落在真实旗舰大模型"
		}
	} else {
		rec.Verdict = VerdictDowngraded
		if rec.Note == "" {
			rec.Note = "前沿模型缺失 x-codex-safety-buffering-enabled: true，疑似被路由到小模型"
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
	s.snapshot.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	s.recomputeLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cloneLocked()
}

func (s *StateStore) cloneLocked() StateSnapshot {
	cp := s.snapshot
	cp.RecentTurns = append([]TurnRecord(nil), s.snapshot.RecentTurns...)
	return cp
}

func (s *StateStore) recomputeLocked() {
	snap := &s.snapshot
	snap.TotalObservedTurns = len(snap.RecentTurns)
	snap.FrontierTurns = 0
	snap.FrontierNormalTurns = 0
	snap.FrontierMissingTurns = 0
	snap.ConsecutiveMisses = 0
	snap.LastNormalAt = ""
	snap.LastMissingAt = ""
	snap.LastModel = ""

	for _, t := range snap.RecentTurns {
		if t.RequestedModel != "" {
			snap.LastModel = t.RequestedModel
		} else if t.ResponseModel != "" {
			snap.LastModel = t.ResponseModel
		}
		if !t.FrontierModel || !t.MetadataObserved {
			continue
		}
		snap.FrontierTurns++
		if t.SafetyBufferingEnabled {
			snap.FrontierNormalTurns++
			snap.ConsecutiveMisses = 0
			snap.LastNormalAt = t.Timestamp
		} else {
			snap.FrontierMissingTurns++
			snap.ConsecutiveMisses++
			snap.LastMissingAt = t.Timestamp
		}
	}

	switch {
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
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
