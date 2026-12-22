package observer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

const (
	HeaderSafetyBufferingEnabled     = "x-codex-safety-buffering-enabled"
	HeaderSafetyBufferingFasterModel = "x-codex-safety-buffering-faster-model"
	HeaderPlanType                   = "x-codex-plan-type"
	HeaderPrimaryUsedPercent         = "x-codex-primary-used-percent"
	HeaderSecondaryUsedPercent       = "x-codex-secondary-used-percent"

	DefaultAccountKey    = "default"
	MaxRecordedTurns     = 100
	MaxTrackedAccounts   = 32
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
	AlertNone            AlertKind = ""
	AlertWelcome         AlertKind = "welcome"
	AlertDowngraded      AlertKind = "downgraded"
	AlertStillDown       AlertKind = "still_downgraded"
	AlertRecovered       AlertKind = "recovered"
	AlertUnverifiedRelay AlertKind = "unverified_relay"
	AlertMixedPoolMiss   AlertKind = "mixed_pool_miss"
	AlertSimulated       AlertKind = "simulated"
)

// TurnRecord captures one passively observed Codex turn (zero extra upstream calls).
type TurnRecord struct {
	Timestamp              string    `json:"timestamp"`
	AccountKey             string    `json:"account_key,omitempty"`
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

// AccountState isolates downgrade/recovery history per account fingerprint so
// switching accounts never mixes downgrade timers or triggers false recovery alerts.
type AccountState struct {
	AccountKey              string       `json:"account_key"`
	Label                   string       `json:"label,omitempty"`
	UpstreamHost            string       `json:"upstream_host,omitempty"`
	OverallVerdict          Verdict      `json:"overall_verdict"`
	OverallSummary          string       `json:"overall_summary"`
	ConsecutiveMisses       int          `json:"consecutive_misses"`
	TotalObservedTurns      int          `json:"total_observed_turns"`
	FrontierTurns           int          `json:"frontier_turns"`
	FrontierNormalTurns     int          `json:"frontier_normal_turns"`
	FrontierMissingTurns    int          `json:"frontier_missing_turns"`
	FrontierUnverifiedTurns int          `json:"frontier_unverified_turns"`
	LastNormalAt            string       `json:"last_normal_at,omitempty"`
	LastMissingAt           string       `json:"last_missing_at,omitempty"`
	LastCheckedAt           string       `json:"last_checked_at,omitempty"`
	LastModel               string       `json:"last_model,omitempty"`
	PlanType                string       `json:"plan_type,omitempty"`
	Quota5hPercent          string       `json:"quota_5h_percent,omitempty"`
	Quota7dPercent          string       `json:"quota_7d_percent,omitempty"`
	DowngradeSince          string       `json:"downgrade_since,omitempty"`
	RecoveredAt             string       `json:"recovered_at,omitempty"`
	LastDowngradeSince      string       `json:"last_downgrade_since,omitempty"`
	LastAlertedAt           string       `json:"last_alerted_at,omitempty"`
	LastAlertKind           AlertKind    `json:"last_alert_kind,omitempty"`
	Retesting               bool         `json:"retesting,omitempty"`
	RetestRequestedAt       string       `json:"retest_requested_at,omitempty"`
	MixedPoolWarning        string       `json:"mixed_pool_warning,omitempty"`
	MixedPoolDetected       bool         `json:"mixed_pool_detected,omitempty"`
	Stale                   bool         `json:"stale,omitempty"`
	UpdatedAt               string       `json:"updated_at,omitempty"`
	RecentTurns             []TurnRecord `json:"recent_turns"`
}

// StateSnapshot is persisted to disk so CLI and local status share it.
// Top-level fields mirror the currently active account for backward compatibility.
type StateSnapshot struct {
	Version                    int                      `json:"version"`
	AppVersion                 string                   `json:"app_version,omitempty"`
	UpdatedAt                  string                   `json:"updated_at"`
	ListenAddr                 string                   `json:"listen_addr,omitempty"`
	UpstreamURL                string                   `json:"upstream_url,omitempty"`
	ActiveAccountKey           string                   `json:"active_account_key,omitempty"`
	ActiveAccountLabel         string                   `json:"active_account_label,omitempty"`
	AccountCount               int                      `json:"account_count,omitempty"`
	OverallVerdict             Verdict                  `json:"overall_verdict"`
	OverallSummary             string                   `json:"overall_summary"`
	ConsecutiveMisses          int                      `json:"consecutive_misses"`
	TotalObservedTurns         int                      `json:"total_observed_turns"`
	FrontierTurns              int                      `json:"frontier_turns"`
	FrontierNormalTurns        int                      `json:"frontier_normal_turns"`
	FrontierMissingTurns       int                      `json:"frontier_missing_turns"`
	FrontierUnverifiedTurns    int                      `json:"frontier_unverified_turns"`
	LastNormalAt               string                   `json:"last_normal_at,omitempty"`
	LastMissingAt              string                   `json:"last_missing_at,omitempty"`
	LastCheckedAt              string                   `json:"last_checked_at,omitempty"`
	LastModel                  string                   `json:"last_model,omitempty"`
	PlanType                   string                   `json:"plan_type,omitempty"`
	Quota5hPercent             string                   `json:"quota_5h_percent,omitempty"`
	Quota7dPercent             string                   `json:"quota_7d_percent,omitempty"`
	DowngradeSince             string                   `json:"downgrade_since,omitempty"`
	RecoveredAt                string                   `json:"recovered_at,omitempty"`
	LastDowngradeSince         string                   `json:"last_downgrade_since,omitempty"`
	LastAlertedAt              string                   `json:"last_alerted_at,omitempty"`
	LastAlertKind              AlertKind                `json:"last_alert_kind,omitempty"`
	Retesting                  bool                     `json:"retesting,omitempty"`
	RetestRequestedAt          string                   `json:"retest_requested_at,omitempty"`
	PendingSimulation          string                   `json:"pending_simulation,omitempty"` // "", "downgraded", "still", "recovered"
	WelcomePending             bool                     `json:"welcome_pending,omitempty"`
	InlineAlertsDisabled       bool                     `json:"inline_alerts_disabled,omitempty"`
	MixedPoolWarning           string                   `json:"mixed_pool_warning,omitempty"`
	MixedPoolDetected          bool                     `json:"mixed_pool_detected,omitempty"`
	Stale                      bool                     `json:"stale,omitempty"`
	VerifiedUpstreams          map[string]bool          `json:"verified_upstreams,omitempty"`
	UnverifiedNoticedUpstreams map[string]bool          `json:"unverified_noticed_upstreams,omitempty"`
	LearnedFrontierModels      map[string]bool          `json:"learned_frontier_models,omitempty"`
	Accounts                   map[string]*AccountState `json:"accounts,omitempty"`
	RecentTurns                []TurnRecord             `json:"recent_turns"`
}

// AccountFingerprint derives a short irreversible account bucket identifier from
// upstream host + stable ChatGPT account/JWT subject or hashed API key.
// It NEVER returns or stores raw tokens, keys, emails, or PII.
func AccountFingerprint(upstreamHost, chatgptAccountID, authHeader string) string {
	host := normalizeHost(upstreamHost)
	acctID := strings.TrimSpace(chatgptAccountID)
	token := strings.TrimSpace(authHeader)
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}

	var identity string
	switch {
	case acctID != "":
		identity = "acct:" + host + ":" + acctID
	case token != "":
		if jwtID := extractStableJWTIdentity(token); jwtID != "" {
			identity = "jwt:" + host + ":" + jwtID
		} else {
			identity = "tok:" + host + ":" + token
		}
	default:
		return DefaultAccountKey
	}

	sum := sha256.Sum256([]byte("codex-downgrade-watch:v1:" + identity))
	return "acct_" + hex.EncodeToString(sum[:5])
}

// extractStableJWTIdentity extracts stable account/user identifiers from a JWT
// payload without storing the rotating token string itself, so OAuth token
// refreshes stay in the exact same account bucket.
func extractStableJWTIdentity(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[1] == "" {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(payload) == 0 || !gjson.ValidBytes(payload) {
		return ""
	}
	acctID := strings.TrimSpace(gjson.GetBytes(payload, `https://api\.openai\.com/auth.chatgpt_account_id`).String())
	userID := strings.TrimSpace(gjson.GetBytes(payload, `https://api\.openai\.com/auth.chatgpt_user_id`).String())
	sub := strings.TrimSpace(gjson.GetBytes(payload, "sub").String())
	if acctID != "" || userID != "" {
		return acctID + "|" + userID
	}
	if sub != "" {
		return "sub:" + sub
	}
	return ""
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

// IsExcludedNonFrontierModel reports whether model is a known helper, mini, or
// non-frontier model that must never be treated as a frontier safety-buffered model.
func IsExcludedNonFrontierModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return true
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
			return true
		}
	}
	return false
}

// IsFrontierSafetyBufferedModel reports whether model is an OpenAI frontier Codex model
// expected to emit x-codex-safety-buffering-enabled: true when NOT downgraded.
func IsFrontierSafetyBufferedModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if IsExcludedNonFrontierModel(m) {
		return false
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

func newEmptyAccountState(accountKey, label string) *AccountState {
	return &AccountState{
		AccountKey:     accountKey,
		Label:          label,
		OverallVerdict: VerdictNoData,
		OverallSummary: "还没有检测记录。平时正常用 Codex 就行，正常时完全隐身，一降智会自动在回复底部报警。",
		RecentTurns:    []TurnRecord{},
	}
}

func NewStateStore(path, listenAddr, upstreamURL string) (*StateStore, error) {
	s := &StateStore{
		path:  path,
		nowFn: time.Now,
		snapshot: StateSnapshot{
			Version:                    5,
			ListenAddr:                 listenAddr,
			UpstreamURL:                upstreamURL,
			ActiveAccountKey:           DefaultAccountKey,
			ActiveAccountLabel:         "账号 #1",
			AccountCount:               1,
			OverallVerdict:             VerdictNoData,
			OverallSummary:             "还没有检测记录。平时正常用 Codex 就行，正常时完全隐身，一降智会自动在回复底部报警。",
			VerifiedUpstreams:          map[string]bool{},
			UnverifiedNoticedUpstreams: map[string]bool{},
			LearnedFrontierModels:      map[string]bool{},
			Accounts:                   map[string]*AccountState{},
			RecentTurns:                []TurnRecord{},
		},
	}
	if existing, err := LoadSnapshot(path); err == nil && existing != nil {
		s.snapshot = *existing
		s.snapshot.Version = 5
		s.ensureMapsLocked()
		if listenAddr != "" {
			s.snapshot.ListenAddr = listenAddr
		}
		if upstreamURL != "" {
			s.snapshot.UpstreamURL = upstreamURL
		}
		s.migrateLegacyAccountLocked()
		s.recomputeAllAccountsLocked()
		s.syncTopLevelFromActiveLocked()
	} else {
		s.snapshot.Accounts[DefaultAccountKey] = newEmptyAccountState(DefaultAccountKey, "账号 #1")
		s.syncTopLevelFromActiveLocked()
	}
	_ = s.persistLocked()
	return s, nil
}

func (s *StateStore) ensureMapsLocked() {
	if s.snapshot.VerifiedUpstreams == nil {
		s.snapshot.VerifiedUpstreams = map[string]bool{}
	}
	if s.snapshot.UnverifiedNoticedUpstreams == nil {
		s.snapshot.UnverifiedNoticedUpstreams = map[string]bool{}
	}
	if s.snapshot.LearnedFrontierModels == nil {
		s.snapshot.LearnedFrontierModels = map[string]bool{}
	}
	if s.snapshot.Accounts == nil {
		s.snapshot.Accounts = map[string]*AccountState{}
	}
}

func (s *StateStore) migrateLegacyAccountLocked() {
	if len(s.snapshot.Accounts) > 0 {
		for k, acct := range s.snapshot.Accounts {
			if acct == nil {
				delete(s.snapshot.Accounts, k)
				continue
			}
			if acct.AccountKey == "" {
				acct.AccountKey = k
			}
			if acct.RecentTurns == nil {
				acct.RecentTurns = []TurnRecord{}
			}
			if acct.Label == "" {
				acct.Label = s.nextAccountLabelLocked()
			}
		}
		if s.snapshot.ActiveAccountKey == "" || s.snapshot.Accounts[s.snapshot.ActiveAccountKey] == nil {
			for k := range s.snapshot.Accounts {
				s.snapshot.ActiveAccountKey = k
				break
			}
		}
		return
	}

	acct := newEmptyAccountState(DefaultAccountKey, "账号 #1")
	acct.RecentTurns = append([]TurnRecord(nil), s.snapshot.RecentTurns...)
	acct.DowngradeSince = s.snapshot.DowngradeSince
	acct.RecoveredAt = s.snapshot.RecoveredAt
	acct.LastDowngradeSince = s.snapshot.LastDowngradeSince
	acct.LastAlertedAt = s.snapshot.LastAlertedAt
	acct.LastAlertKind = s.snapshot.LastAlertKind
	acct.Retesting = s.snapshot.Retesting
	acct.RetestRequestedAt = s.snapshot.RetestRequestedAt
	acct.UpdatedAt = s.snapshot.UpdatedAt
	s.snapshot.Accounts[DefaultAccountKey] = acct
	s.snapshot.ActiveAccountKey = DefaultAccountKey
}

func (s *StateStore) nextAccountLabelLocked() string {
	return fmt.Sprintf("账号 #%d", len(s.snapshot.Accounts)+1)
}

func (s *StateStore) normalizeAccountKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return DefaultAccountKey
	}
	return k
}

func (s *StateStore) getOrCreateAccountLocked(key string) *AccountState {
	s.ensureMapsLocked()
	k := s.normalizeAccountKey(key)
	if acct, ok := s.snapshot.Accounts[k]; ok && acct != nil {
		return acct
	}
	// If the only bucket so far is an empty placeholder "default", replace it
	// cleanly with the first real authenticated account fingerprint so single-
	// account users don't see AccountCount=2!
	if k != DefaultAccountKey && len(s.snapshot.Accounts) == 1 {
		if def, ok := s.snapshot.Accounts[DefaultAccountKey]; ok && def != nil && len(def.RecentTurns) == 0 && def.DowngradeSince == "" {
			delete(s.snapshot.Accounts, DefaultAccountKey)
		}
	}
	label := s.nextAccountLabelLocked()
	acct := newEmptyAccountState(k, label)
	s.snapshot.Accounts[k] = acct
	s.pruneOldAccountsLocked(k)
	return acct
}

func (s *StateStore) pruneOldAccountsLocked(keepKey string) {
	if len(s.snapshot.Accounts) <= MaxTrackedAccounts {
		return
	}
	type item struct {
		key string
		ts  string
	}
	var list []item
	for k, a := range s.snapshot.Accounts {
		if k == keepKey {
			continue
		}
		list = append(list, item{key: k, ts: a.UpdatedAt})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ts < list[j].ts })
	for len(s.snapshot.Accounts) > MaxTrackedAccounts && len(list) > 0 {
		delete(s.snapshot.Accounts, list[0].key)
		list = list[1:]
	}
}

func (s *StateStore) activeAccountLocked() *AccountState {
	s.ensureMapsLocked()
	k := s.normalizeAccountKey(s.snapshot.ActiveAccountKey)
	if acct, ok := s.snapshot.Accounts[k]; ok && acct != nil {
		return acct
	}
	return s.getOrCreateAccountLocked(k)
}

func (s *StateStore) isFrontierModelLocked(model string) bool {
	if IsFrontierSafetyBufferedModel(model) {
		return true
	}
	m := strings.ToLower(strings.TrimSpace(model))
	if IsExcludedNonFrontierModel(m) {
		return false
	}
	return s.snapshot.LearnedFrontierModels[m]
}

func (s *StateStore) learnFrontierModelLocked(model string) {
	m := strings.ToLower(strings.TrimSpace(model))
	if IsExcludedNonFrontierModel(m) {
		return
	}
	s.ensureMapsLocked()
	s.snapshot.LearnedFrontierModels[m] = true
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
	if snap.UnverifiedNoticedUpstreams == nil {
		snap.UnverifiedNoticedUpstreams = map[string]bool{}
	}
	if snap.LearnedFrontierModels == nil {
		snap.LearnedFrontierModels = map[string]bool{}
	}
	return &snap, nil
}

// SetAppVersion stamps the running plugin version into the snapshot for UI/diagnostics.
func (s *StateStore) SetAppVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.AppVersion = strings.TrimSpace(v)
}

// ArmWelcome enables the one-time gentle activation notice on the first normal
// frontier turn after a fresh install.
func (s *StateStore) ArmWelcome() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.WelcomePending = true
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	_ = s.persistLocked()
	return s.cloneLocked()
}

// SetInlineAlertsEnabled toggles whether inline alerts are appended to Codex replies.
func (s *StateStore) SetInlineAlertsEnabled(enabled bool) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.InlineAlertsDisabled = !enabled
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	_ = s.persistLocked()
	return s.cloneLocked()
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
func (s *StateStore) PeekAlertForTurn(accountKey, model, upstreamHost string, metadataObserved, codexHeadersObserved, safetyBufferingEnabled bool) (AlertKind, string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.snapshot.InlineAlertsDisabled {
		return AlertNone, ""
	}
	now := s.now()
	acct := s.snapshot.Accounts[s.normalizeAccountKey(accountKey)]

	// 1. One-shot E2E simulation mode (for testing alert rendering inside Codex).
	if sim := s.snapshot.PendingSimulation; sim != "" {
		// Only inject on frontier models (or unknown model before response.created) so
		// background auto-review / luna helper calls don't steal the simulation!
		if model != "" && (IsExcludedNonFrontierModel(model) || (!s.isFrontierModelLocked(model) && !safetyBufferingEnabled)) {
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

	// 2. Real zero-token pure-code detection (supports both known & self-learned frontier models).
	isFrontier := s.isFrontierModelLocked(model)
	if !isFrontier && safetyBufferingEnabled && !IsExcludedNonFrontierModel(model) {
		// Brand-new frontier model returning safety-buffering: true for the first time!
		isFrontier = true
	}
	if !isFrontier {
		return AlertNone, ""
	}
	upHost := normalizeHost(upstreamHost)
	if IsOpenAIAPIKeyHost(upHost) && !safetyBufferingEnabled {
		return AlertNone, ""
	}

	// Case A: Healthy flagship turn (safety-buffering: true).
	if safetyBufferingEnabled {
		// Subcase A1: THIS specific account just RECOVERED from a confirmed downgrade!
		if acct != nil && acct.DowngradeSince != "" {
			durText := ""
			if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
				durText = fmt.Sprintf("（此前降智共持续 %s）", FormatHumanDuration(now.Sub(ts)))
			}
			return AlertRecovered, fmt.Sprintf(
				"\n\n---\n> 🎉 **【已恢复正常】当前账号已恢复为真实旗舰大模型！**%s现在可以放心正常使用了。",
				durText,
			)
		}
		// Subcase A2: Fresh install one-time gentle activation greeting ("上岗报到").
		if s.snapshot.WelcomePending {
			return AlertWelcome, "\n\n> 🛡️ *Codex 降智检测已生效（当前为真实旗舰模型）。此后正常时将完全隐身，仅在降智或恢复时自动提醒。*"
		}
		// Normal healthy turn -> 100% silent, zero modification!
		return AlertNone, ""
	}

	// Case B: Missing safety-buffering header on a frontier model.
	relayVerified := s.snapshot.VerifiedUpstreams[upHost] || codexHeadersObserved || IsOfficialChatGPTHost(upHost)
	if !metadataObserved || !relayVerified {
		// Unverified relay: never false-alarm downgrade, but inform the user ONCE
		// after 2 unverified turns so they don't get a false sense of security.
		if upHost != "" && !s.snapshot.UnverifiedNoticedUpstreams[upHost] && acct != nil && acct.FrontierUnverifiedTurns >= 1 {
			return AlertUnverifiedRelay, "\n\n---\n> ℹ️ **【降智检测提示】当前中转站未透传检测信号**，本插件暂时无法判断是否降智（并非降智，之后不再重复提示）。"
		}
		return AlertNone, ""
	}

	// Compute projected consecutive misses for THIS account (respecting 24h TTL).
	projectedMisses := 0
	if acct != nil {
		projectedMisses = acct.ConsecutiveMisses
		if projectedMisses > 0 && acct.LastMissingAt != "" {
			if lastT, err := time.Parse(time.RFC3339, acct.LastMissingAt); err == nil && now.Sub(lastT) > MissChainTTL {
				projectedMisses = 0
			}
		}
	}
	projectedMisses++

	// Case B1: Already known downgraded AND initial full alarm was already displayed ->
	// show a compact 1-line red tag on subsequent final replies so the user never
	// mistakenly assumes the account recovered.
	if acct != nil && acct.DowngradeSince != "" && acct.LastAlertedAt != "" {
		dur := "不到 1 分钟"
		if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
			dur = FormatHumanDuration(now.Sub(ts))
		}
		return AlertStillDown, fmt.Sprintf("\n\n> 🔴 *仍处于降智状态（已持续 %s）*", dur)
	}

	// Case B2: Newly confirmed downgrade (reaches 2 consecutive misses, or deferred from a tool-call turn)!
	if projectedMisses >= 2 || (acct != nil && acct.DowngradeSince != "") {
		sinceTime := now
		if acct != nil && acct.DowngradeSince != "" {
			if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
				sinceTime = ts
			}
		}
		return AlertDowngraded, fmt.Sprintf(
			"\n\n---\n> 🚨 **【降智警报】当前账号已被偷偷切到小模型**（发现于 %s）。刚才这条回答未命中真实旗舰大模型，建议先换号或停用；过几天随便发一句会自动检测是否恢复。",
			formatLocalShortTime(sinceTime),
		)
	}

	// Case B3: Single miss on a relay pool ALREADY proven to mix healthy & downgraded accounts.
	if acct != nil && acct.MixedPoolDetected {
		return AlertMixedPoolMiss, "\n\n> ⚠️ *刚才这轮疑似命中了中转池里的降智号（多号混池中）*"
	}

	// Single 1st miss on a clean account -> wait for 2nd miss before alerting (zero false alarms).
	return AlertNone, ""
}

// MarkAlertDisplayed records that an inline alert was visibly appended to an
// assistant text reply (disarming one-shot simulation/welcome and updating anti-spam clock).
func (s *StateStore) MarkAlertDisplayed(accountKey, upstreamHost string, kind AlertKind) {
	if kind == AlertNone {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(time.RFC3339)
	switch kind {
	case AlertSimulated:
		s.snapshot.PendingSimulation = ""
		s.snapshot.UpdatedAt = nowStr
	case AlertWelcome:
		s.snapshot.WelcomePending = false
		s.snapshot.UpdatedAt = nowStr
	case AlertUnverifiedRelay:
		if h := normalizeHost(upstreamHost); h != "" {
			s.ensureMapsLocked()
			s.snapshot.UnverifiedNoticedUpstreams[h] = true
		}
		s.snapshot.UpdatedAt = nowStr
	default:
		acct := s.getOrCreateAccountLocked(accountKey)
		acct.LastAlertedAt = nowStr
		acct.LastAlertKind = kind
		s.syncTopLevelFromActiveLocked()
	}
	_ = s.persistLocked()
}

func (s *StateStore) Record(rec TurnRecord) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	if rec.Timestamp == "" {
		rec.Timestamp = s.now().Format(time.RFC3339)
	}
	rec.AccountKey = s.normalizeAccountKey(rec.AccountKey)
	s.ensureMapsLocked()

	modelForCheck := rec.RequestedModel
	if modelForCheck == "" {
		modelForCheck = rec.ResponseModel
	}
	if rec.SafetyBufferingEnabled {
		rec.CodexHeadersObserved = true
		rec.MetadataObserved = true
		if h := normalizeHost(rec.Upstream); h != "" {
			s.snapshot.VerifiedUpstreams[h] = true
		}
		if modelForCheck != "" {
			s.learnFrontierModelLocked(modelForCheck)
		}
	}

	rec.FrontierModel = s.isFrontierModelLocked(modelForCheck)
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

	acct := s.getOrCreateAccountLocked(rec.AccountKey)
	if upHost != "" {
		acct.UpstreamHost = upHost
	}
	acct.RecentTurns = append(acct.RecentTurns, rec)
	if len(acct.RecentTurns) > MaxRecordedTurns {
		acct.RecentTurns = acct.RecentTurns[len(acct.RecentTurns)-MaxRecordedTurns:]
	}
	acct.UpdatedAt = rec.Timestamp
	if rec.PlanType != "" {
		acct.PlanType = rec.PlanType
	}
	if rec.Quota5hPercent != "" {
		acct.Quota5hPercent = rec.Quota5hPercent
	}
	if rec.Quota7dPercent != "" {
		acct.Quota7dPercent = rec.Quota7dPercent
	}

	s.snapshot.ActiveAccountKey = acct.AccountKey
	s.snapshot.UpdatedAt = rec.Timestamp

	if rec.FrontierModel && (rec.Verdict == VerdictNormal || rec.Verdict == VerdictDowngraded) {
		acct.Retesting = false
		acct.RetestRequestedAt = ""
	}
	switch rec.AlertKind {
	case AlertSimulated:
		s.snapshot.PendingSimulation = ""
	case AlertWelcome:
		s.snapshot.WelcomePending = false
	case AlertUnverifiedRelay:
		if upHost != "" {
			s.snapshot.UnverifiedNoticedUpstreams[upHost] = true
		}
	case AlertDowngraded, AlertStillDown, AlertRecovered:
		acct.LastAlertedAt = rec.Timestamp
		acct.LastAlertKind = rec.AlertKind
	}

	prevDowngradeSince := acct.DowngradeSince
	s.recomputeAccountLocked(acct)

	if acct.OverallVerdict == VerdictDowngraded {
		if acct.DowngradeSince == "" {
			acct.DowngradeSince = firstNonEmpty(acct.LastMissingAt, rec.Timestamp)
		}
		acct.RecoveredAt = ""
		s.buildAccountSummaryLocked(acct)
	} else if acct.OverallVerdict == VerdictNormal && prevDowngradeSince != "" {
		acct.LastDowngradeSince = prevDowngradeSince
		acct.RecoveredAt = firstNonEmpty(acct.LastNormalAt, rec.Timestamp)
		acct.DowngradeSince = ""
		acct.LastAlertedAt = ""
		acct.LastAlertKind = AlertNone
		s.buildAccountSummaryLocked(acct)
	} else if acct.OverallVerdict == VerdictSuspect && prevDowngradeSince != "" {
		acct.DowngradeSince = prevDowngradeSince
		s.buildAccountSummaryLocked(acct)
	}

	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

// StartRetest prepares a fresh recovery check for the active account while
// preserving DowngradeSince and VerifiedUpstreams so the user can check days later.
func (s *StateStore) StartRetest() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(time.RFC3339)
	acct := s.activeAccountLocked()
	acct.RecentTurns = []TurnRecord{}
	acct.Retesting = true
	acct.RetestRequestedAt = nowStr
	acct.UpdatedAt = nowStr
	s.snapshot.UpdatedAt = nowStr
	s.recomputeAccountLocked(acct)
	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

// Clear wipes observed account history (for switching to a clean slate or relay).
func (s *StateStore) Clear() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(time.RFC3339)
	s.snapshot.VerifiedUpstreams = map[string]bool{}
	s.snapshot.UnverifiedNoticedUpstreams = map[string]bool{}
	s.snapshot.PendingSimulation = ""
	s.snapshot.WelcomePending = false
	s.snapshot.Accounts = map[string]*AccountState{
		DefaultAccountKey: newEmptyAccountState(DefaultAccountKey, "账号 #1"),
	}
	s.snapshot.ActiveAccountKey = DefaultAccountKey
	s.snapshot.UpdatedAt = nowStr
	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.activeAccountLocked()
	s.recomputeAccountStaleLocked(acct)
	s.buildAccountSummaryLocked(acct)
	s.syncTopLevelFromActiveLocked()
	return s.cloneLocked()
}

func (s *StateStore) syncTopLevelFromActiveLocked() {
	acct := s.activeAccountLocked()
	s.snapshot.ActiveAccountKey = acct.AccountKey
	s.snapshot.ActiveAccountLabel = acct.Label
	s.snapshot.AccountCount = len(s.snapshot.Accounts)
	s.snapshot.OverallVerdict = acct.OverallVerdict
	s.snapshot.OverallSummary = acct.OverallSummary
	s.snapshot.ConsecutiveMisses = acct.ConsecutiveMisses
	s.snapshot.TotalObservedTurns = acct.TotalObservedTurns
	s.snapshot.FrontierTurns = acct.FrontierTurns
	s.snapshot.FrontierNormalTurns = acct.FrontierNormalTurns
	s.snapshot.FrontierMissingTurns = acct.FrontierMissingTurns
	s.snapshot.FrontierUnverifiedTurns = acct.FrontierUnverifiedTurns
	s.snapshot.LastNormalAt = acct.LastNormalAt
	s.snapshot.LastMissingAt = acct.LastMissingAt
	s.snapshot.LastCheckedAt = acct.LastCheckedAt
	s.snapshot.LastModel = acct.LastModel
	s.snapshot.PlanType = acct.PlanType
	s.snapshot.Quota5hPercent = acct.Quota5hPercent
	s.snapshot.Quota7dPercent = acct.Quota7dPercent
	s.snapshot.DowngradeSince = acct.DowngradeSince
	s.snapshot.RecoveredAt = acct.RecoveredAt
	s.snapshot.LastDowngradeSince = acct.LastDowngradeSince
	s.snapshot.LastAlertedAt = acct.LastAlertedAt
	s.snapshot.LastAlertKind = acct.LastAlertKind
	s.snapshot.Retesting = acct.Retesting
	s.snapshot.RetestRequestedAt = acct.RetestRequestedAt
	s.snapshot.MixedPoolWarning = acct.MixedPoolWarning
	s.snapshot.MixedPoolDetected = acct.MixedPoolDetected
	s.snapshot.Stale = acct.Stale
	s.snapshot.RecentTurns = acct.RecentTurns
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
	if s.snapshot.UnverifiedNoticedUpstreams != nil {
		cp.UnverifiedNoticedUpstreams = make(map[string]bool, len(s.snapshot.UnverifiedNoticedUpstreams))
		for k, v := range s.snapshot.UnverifiedNoticedUpstreams {
			cp.UnverifiedNoticedUpstreams[k] = v
		}
	}
	if s.snapshot.LearnedFrontierModels != nil {
		cp.LearnedFrontierModels = make(map[string]bool, len(s.snapshot.LearnedFrontierModels))
		for k, v := range s.snapshot.LearnedFrontierModels {
			cp.LearnedFrontierModels[k] = v
		}
	}
	if s.snapshot.Accounts != nil {
		cp.Accounts = make(map[string]*AccountState, len(s.snapshot.Accounts))
		for k, a := range s.snapshot.Accounts {
			if a == nil {
				continue
			}
			ac := *a
			ac.RecentTurns = append([]TurnRecord(nil), a.RecentTurns...)
			cp.Accounts[k] = &ac
		}
	}
	return cp
}

func (s *StateStore) recomputeAllAccountsLocked() {
	for _, acct := range s.snapshot.Accounts {
		if acct != nil {
			s.recomputeAccountLocked(acct)
		}
	}
}

func (s *StateStore) recomputeAccountStaleLocked(acct *AccountState) {
	acct.Stale = false
	if acct.FrontierTurns == 0 {
		return
	}
	lastTS := acct.LastCheckedAt
	if lastTS == "" {
		lastTS = acct.LastNormalAt
		if acct.LastMissingAt > lastTS {
			lastTS = acct.LastMissingAt
		}
	}
	if lastTS == "" {
		return
	}
	if ts, err := time.Parse(time.RFC3339, lastTS); err == nil {
		if s.now().Sub(ts) > StaleAfter {
			acct.Stale = true
		}
	}
}

func (s *StateStore) recomputeAccountLocked(acct *AccountState) {
	s.ensureMapsLocked()
	acct.TotalObservedTurns = len(acct.RecentTurns)
	acct.FrontierTurns = 0
	acct.FrontierNormalTurns = 0
	acct.FrontierMissingTurns = 0
	acct.FrontierUnverifiedTurns = 0
	acct.ConsecutiveMisses = 0
	acct.LastNormalAt = ""
	acct.LastMissingAt = ""
	acct.LastCheckedAt = ""
	acct.LastModel = ""
	acct.MixedPoolWarning = ""
	acct.MixedPoolDetected = false
	acct.Stale = false

	for _, t := range acct.RecentTurns {
		if t.SafetyBufferingEnabled {
			if h := normalizeHost(t.Upstream); h != "" {
				s.snapshot.VerifiedUpstreams[h] = true
			}
			if m := firstNonEmpty(t.RequestedModel, t.ResponseModel); m != "" {
				s.learnFrontierModelLocked(m)
			}
		}
		if t.PlanType != "" {
			acct.PlanType = t.PlanType
		}
		if t.Quota5hPercent != "" {
			acct.Quota5hPercent = t.Quota5hPercent
		}
		if t.Quota7dPercent != "" {
			acct.Quota7dPercent = t.Quota7dPercent
		}
	}

	var lastMissTime time.Time
	var unsupportedEndpointTurns int
	type recentFrontierOutcome struct {
		normal bool
	}
	recentEvaluated := make([]recentFrontierOutcome, 0, 12)

	for _, t := range acct.RecentTurns {
		if !t.FrontierModel {
			continue
		}
		if t.RequestedModel != "" {
			acct.LastModel = t.RequestedModel
		} else if t.ResponseModel != "" {
			acct.LastModel = t.ResponseModel
		}
		upHost := normalizeHost(t.Upstream)
		if IsOpenAIAPIKeyHost(upHost) && !t.SafetyBufferingEnabled {
			unsupportedEndpointTurns++
			acct.LastCheckedAt = t.Timestamp
			continue
		}
		if t.Verdict == VerdictUnverifiedRelay || !t.MetadataObserved {
			acct.FrontierUnverifiedTurns++
			acct.LastCheckedAt = t.Timestamp
			continue
		}

		acct.FrontierTurns++
		acct.LastCheckedAt = t.Timestamp
		if t.SafetyBufferingEnabled {
			acct.FrontierNormalTurns++
			acct.ConsecutiveMisses = 0
			lastMissTime = time.Time{}
			acct.LastNormalAt = t.Timestamp
			recentEvaluated = append(recentEvaluated, recentFrontierOutcome{normal: true})
		} else {
			acct.FrontierMissingTurns++
			turnTime, parseErr := time.Parse(time.RFC3339, t.Timestamp)
			if parseErr == nil && !lastMissTime.IsZero() && turnTime.Sub(lastMissTime) > MissChainTTL {
				acct.ConsecutiveMisses = 1
			} else {
				acct.ConsecutiveMisses++
			}
			if parseErr == nil {
				lastMissTime = turnTime
			}
			acct.LastMissingAt = t.Timestamp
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
		if hasNormal && hasMiss {
			acct.MixedPoolDetected = true
			if acct.ConsecutiveMisses == 0 {
				acct.MixedPoolWarning = "你连的可能是多号中转池：刚才正常，但最近几次里夹杂过降智号。"
			}
		}
	}

	switch {
	case acct.FrontierTurns == 0 && unsupportedEndpointTurns > 0:
		acct.OverallVerdict = VerdictUnsupportedEndpoint
	case acct.FrontierTurns == 0 && acct.FrontierUnverifiedTurns > 0:
		acct.OverallVerdict = VerdictUnverifiedRelay
	case acct.FrontierTurns == 0:
		acct.OverallVerdict = VerdictNoData
	case acct.ConsecutiveMisses == 0:
		acct.OverallVerdict = VerdictNormal
	case acct.ConsecutiveMisses == 1:
		acct.OverallVerdict = VerdictSuspect
	default:
		acct.OverallVerdict = VerdictDowngraded
	}

	s.recomputeAccountStaleLocked(acct)
	s.buildAccountSummaryLocked(acct)
}

func (s *StateStore) buildAccountSummaryLocked(acct *AccountState) {
	now := s.now()

	switch acct.OverallVerdict {
	case VerdictUnsupportedEndpoint:
		acct.OverallSummary = "当前是按量付费 API Key 接口（api.openai.com），不存在 ChatGPT 账号降智问题，无需检测。"
	case VerdictUnverifiedRelay:
		acct.OverallSummary = "你连的中转站过滤掉了检测信号，所以暂时没法判断是否降智（不是说你降智了）。"
	case VerdictNoData:
		if acct.Retesting && acct.DowngradeSince != "" {
			dur := ""
			if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
				dur = "（已降智 " + FormatHumanDuration(now.Sub(ts)) + "）"
			}
			acct.OverallSummary = "正在等待复测" + dur + "：去 Codex 随便发一句话，回复末尾会自动提示有没有恢复。"
		} else if acct.Retesting {
			acct.OverallSummary = "正在等待重新检测：去 Codex 随便发一句话即可。"
		} else {
			acct.OverallSummary = "还没有检测记录。平时正常用 Codex 就行，正常时完全隐身，一降智会自动在回复底部报警。"
		}
	case VerdictNormal:
		if acct.RecoveredAt != "" && acct.LastDowngradeSince != "" {
			durText := ""
			tStart, err1 := time.Parse(time.RFC3339, acct.LastDowngradeSince)
			tEnd, err2 := time.Parse(time.RFC3339, acct.RecoveredAt)
			if err1 == nil && err2 == nil && tEnd.After(tStart) {
				durText = "（此前降智持续了 " + FormatHumanDuration(tEnd.Sub(tStart)) + "）"
			}
			acct.OverallSummary = "已恢复正常！" + durText + "现在用的是真实的旗舰大模型，放心使用。"
		} else {
			acct.OverallSummary = "当前没有降智，正在使用真实的旗舰大模型，可以放心用。"
		}
	case VerdictSuspect:
		if acct.DowngradeSince != "" {
			dur := ""
			if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
				dur = "（自首次发现起已持续 " + FormatHumanDuration(now.Sub(ts)) + "）"
			}
			acct.OverallSummary = "刚刚复测仍异常，大概率还没恢复" + dur + "，再聊一句即可最终确认。"
		} else {
			acct.OverallSummary = "刚刚有 1 次疑似降智，请再跟 Codex 聊一句即可确认。"
		}
	case VerdictDowngraded:
		dur := ""
		if acct.DowngradeSince != "" {
			if ts, err := time.Parse(time.RFC3339, acct.DowngradeSince); err == nil {
				dur = "已持续 " + FormatHumanDuration(now.Sub(ts)) + "。"
			}
		}
		acct.OverallSummary = "确认已被降智（被偷偷切到小模型了）。" + dur + "建议先停用此号，过几天随便发一句会自动提示有没有恢复。"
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
