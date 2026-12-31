package observer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"os"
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

	DefaultAccountKey  = "default"
	MaxRecordedTurns   = 100
	MaxTrackedAccounts = 32
	MissChainTTL       = 24 * time.Hour
	StaleAfter         = 24 * time.Hour
)

// Verdict represents the observed signal for a turn or overall state.
type Verdict string

const (
	VerdictNormal              Verdict = "normal"
	VerdictSuspect             Verdict = "suspect"
	VerdictSignalMissing       Verdict = "signal_missing"
	VerdictDisabled            Verdict = "disabled"
	VerdictModelMismatch       Verdict = "model_mismatch"
	VerdictUnverifiedRelay     Verdict = "unverified_relay"
	VerdictUnsupportedEndpoint Verdict = "unsupported_endpoint"
	VerdictSkipped             Verdict = "skipped"
	VerdictNoData              Verdict = "no_data"
)

// AlertKind classifies an inline alert injected into a Codex reply.
type AlertKind string

const (
	AlertNone          AlertKind = ""
	AlertMissing       AlertKind = "signal_missing"
	AlertStillMissing  AlertKind = "signal_still_missing"
	AlertModelMismatch AlertKind = "model_mismatch"
	AlertRecovered     AlertKind = "recovered"

	AlertSimulated AlertKind = "simulated"
)

// TurnRecord captures one passively observed Codex turn (zero extra upstream calls).
type TurnRecord struct {
	routeID                string    // Local routing generation, never read from a request header.
	ReasoningEffort        string    `json:"reasoning_effort,omitempty"`
	Signal                 Signal    `json:"safety_buffering_state"`
	MetadataFrames         int       `json:"metadata_frames,omitempty"`
	SignalValues           int       `json:"signal_values,omitempty"`
	UnrelatedFrames        int       `json:"unrelated_frames,omitempty"`
	TurnStateObserved      bool      `json:"turn_state_observed,omitempty"`
	ServerModel            string    `json:"server_model,omitempty"`
	TurnKey                string    `json:"turn_key,omitempty"`
	ResetAfter             bool      `json:"reset_after,omitempty"`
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

// AccountState keeps signal history separate across account switches.
type AccountState struct {
	EffortIssue             string    `json:"effort_issue,omitempty"`
	AccountKey              string    `json:"account_key"`
	Label                   string    `json:"label,omitempty"`
	UpstreamHost            string    `json:"upstream_host,omitempty"`
	OverallVerdict          Verdict   `json:"overall_verdict"`
	OverallSummary          string    `json:"overall_summary"`
	ConsecutiveMisses       int       `json:"consecutive_misses"`
	TotalObservedTurns      int       `json:"total_observed_turns"`
	FrontierTurns           int       `json:"frontier_turns"`
	FrontierNormalTurns     int       `json:"frontier_normal_turns"`
	FrontierMissingTurns    int       `json:"frontier_missing_turns"`
	FrontierUnverifiedTurns int       `json:"frontier_unverified_turns"`
	LastNormalAt            string    `json:"last_normal_at,omitempty"`
	LastMissingAt           string    `json:"last_missing_at,omitempty"`
	LastCheckedAt           string    `json:"last_checked_at,omitempty"`
	LastModel               string    `json:"last_model,omitempty"`
	PlanType                string    `json:"plan_type,omitempty"`
	Quota5hPercent          string    `json:"quota_5h_percent,omitempty"`
	Quota7dPercent          string    `json:"quota_7d_percent,omitempty"`
	SignalMissingSince      string    `json:"signal_missing_since,omitempty"`
	RecoveredAt             string    `json:"recovered_at,omitempty"`
	LastSignalMissingSince  string    `json:"last_signal_missing_since,omitempty"`
	LastAlertedAt           string    `json:"last_alerted_at,omitempty"`
	LastAlertKind           AlertKind `json:"last_alert_kind,omitempty"`
	PendingRecoveryNotice   bool      `json:"pending_recovery_notice,omitempty"`
	Retesting               bool      `json:"retesting,omitempty"`
	RetestRequestedAt       string    `json:"retest_requested_at,omitempty"`

	Stale       bool         `json:"stale,omitempty"`
	UpdatedAt   string       `json:"updated_at,omitempty"`
	RecentTurns []TurnRecord `json:"recent_turns"`
}

// StateSnapshot is persisted to disk so CLI and local status share it.
// Top-level fields mirror the currently active account for backward compatibility.
type StateSnapshot struct {
	SelectedRoute           string    `json:"selected_route,omitempty"`
	RoutePending            bool      `json:"route_pending,omitempty"`
	EffortIssue             string    `json:"effort_issue,omitempty"`
	Version                 int       `json:"version"`
	AppVersion              string    `json:"app_version,omitempty"`
	UpdatedAt               string    `json:"updated_at"`
	ListenAddr              string    `json:"listen_addr,omitempty"`
	UpstreamURL             string    `json:"upstream_url,omitempty"`
	ActiveAccountKey        string    `json:"active_account_key,omitempty"`
	ActiveAccountLabel      string    `json:"active_account_label,omitempty"`
	AccountCount            int       `json:"account_count,omitempty"`
	OverallVerdict          Verdict   `json:"overall_verdict"`
	OverallSummary          string    `json:"overall_summary"`
	ConsecutiveMisses       int       `json:"consecutive_misses"`
	TotalObservedTurns      int       `json:"total_observed_turns"`
	FrontierTurns           int       `json:"frontier_turns"`
	FrontierNormalTurns     int       `json:"frontier_normal_turns"`
	FrontierMissingTurns    int       `json:"frontier_missing_turns"`
	FrontierUnverifiedTurns int       `json:"frontier_unverified_turns"`
	LastNormalAt            string    `json:"last_normal_at,omitempty"`
	LastMissingAt           string    `json:"last_missing_at,omitempty"`
	LastCheckedAt           string    `json:"last_checked_at,omitempty"`
	LastModel               string    `json:"last_model,omitempty"`
	PlanType                string    `json:"plan_type,omitempty"`
	Quota5hPercent          string    `json:"quota_5h_percent,omitempty"`
	Quota7dPercent          string    `json:"quota_7d_percent,omitempty"`
	SignalMissingSince      string    `json:"signal_missing_since,omitempty"`
	RecoveredAt             string    `json:"recovered_at,omitempty"`
	LastSignalMissingSince  string    `json:"last_signal_missing_since,omitempty"`
	LastAlertedAt           string    `json:"last_alerted_at,omitempty"`
	LastAlertKind           AlertKind `json:"last_alert_kind,omitempty"`
	PendingRecoveryNotice   bool      `json:"pending_recovery_notice,omitempty"`
	Retesting               bool      `json:"retesting,omitempty"`
	RetestRequestedAt       string    `json:"retest_requested_at,omitempty"`
	PendingSimulation       string    `json:"pending_simulation,omitempty"` // "", "downgraded", "still", "recovered"
	InlineAlertsDisabled    bool      `json:"inline_alerts_disabled,omitempty"`
	ChangesOnly             bool      `json:"changes_only"`
	StorageIssue            string    `json:"storage_issue,omitempty"`

	Stale                 bool                     `json:"stale,omitempty"`
	LearnedFrontierModels map[string]bool          `json:"learned_frontier_models,omitempty"`
	Accounts              map[string]*AccountState `json:"accounts,omitempty"`
	RecentTurns           []TurnRecord             `json:"recent_turns"`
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
		// A Team workspace can be shared by several users.
		if user := extractStableJWTIdentity(token); user != "" {
			identity += ":" + user
		}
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
	if userID == "" {
		userID = sub
	}
	if acctID != "" || userID != "" {
		return acctID + "|" + userID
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
	if name, _, err := net.SplitHostPort(h); err == nil {
		h = name
	}
	return strings.TrimSuffix(strings.Trim(h, "[]"), ".")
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

// IsFrontierSafetyBufferedModel defines the models watched by default.
func IsFrontierSafetyBufferedModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if IsExcludedNonFrontierModel(m) {
		return false
	}
	if strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "gpt-7") {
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
	routeID  string
	mu       sync.Mutex
	path     string
	nowFn    func() time.Time
	snapshot StateSnapshot
	revision uint64
	disk     stateDisk
	cache    statusCache
}

func newEmptyAccountState(accountKey, label string) *AccountState {
	return &AccountState{
		AccountKey:     accountKey,
		Label:          label,
		OverallVerdict: VerdictNoData,
		OverallSummary: "等待下一次正常对话。检测不会额外发送模型请求。",
		RecentTurns:    []TurnRecord{},
	}
}

func NewStateStore(path, listenAddr, upstreamURL string) (*StateStore, error) {
	if upstreamURL != "" {
		if _, err := ParseUpstream(upstreamURL, listenAddr); err != nil {
			return nil, err
		}
	}
	s := &StateStore{
		path:  path,
		nowFn: time.Now,
		snapshot: StateSnapshot{
			Version:               6,
			ListenAddr:            listenAddr,
			UpstreamURL:           upstreamURL,
			ActiveAccountKey:      DefaultAccountKey,
			ActiveAccountLabel:    "账号 #1",
			AccountCount:          1,
			OverallVerdict:        VerdictNoData,
			OverallSummary:        "等待下一次正常对话。检测不会额外发送模型请求。",
			ChangesOnly:           true,
			LearnedFrontierModels: map[string]bool{},
			Accounts:              map[string]*AccountState{},
			RecentTurns:           []TurnRecord{},
		},
	}
	existing, loadErr := LoadSnapshot(path)
	if loadErr == nil && existing != nil {
		s.snapshot = *existing
		s.snapshot.Version = 6
		s.ensureMapsLocked()
		if listenAddr != "" {
			s.snapshot.ListenAddr = listenAddr
		}
		if upstreamURL != "" {
			s.snapshot.UpstreamURL = upstreamURL
		}
		s.migrateLegacyAccountLocked()
		if existing.Version < 6 {
			// v5 persisted only a boolean. Never treat its false values as fresh evidence.
			s.snapshot.PendingSimulation = ""
			s.snapshot.LearnedFrontierModels = map[string]bool{}
			for _, a := range s.snapshot.Accounts {
				a.SignalMissingSince, a.RecoveredAt, a.LastSignalMissingSince, a.LastAlertedAt = "", "", "", ""
				a.LastAlertKind = AlertNone
				for i := range a.RecentTurns {
					t := &a.RecentTurns[i]
					t.Verdict = VerdictSkipped
					t.AlertKind = AlertNone
					t.Note = "旧版记录，未参与新版检测"
					t.Signal = Signal("legacy")
				}
			}
		}
		s.clearQuietRecoveryLocked()
		s.recomputeAllAccountsLocked()
		s.syncTopLevelFromActiveLocked()
	} else {
		s.snapshot.Accounts[DefaultAccountKey] = newEmptyAccountState(DefaultAccountKey, "账号 #1")
		s.syncTopLevelFromActiveLocked()
	}
	// Forwarding must still work if local history becomes unreadable. Never
	// replace an unreadable file with an empty one on startup.
	if path != "" && loadErr != nil && !os.IsNotExist(loadErr) {
		s.disk.readOnly = true
	}
	_ = s.persistLocked()
	return s, nil
}

func (s *StateStore) ensureMapsLocked() {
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
	acct.SignalMissingSince = s.snapshot.SignalMissingSince
	acct.RecoveredAt = s.snapshot.RecoveredAt
	acct.LastSignalMissingSince = s.snapshot.LastSignalMissingSince
	acct.LastAlertedAt = s.snapshot.LastAlertedAt
	acct.LastAlertKind = s.snapshot.LastAlertKind
	acct.Retesting = s.snapshot.Retesting
	acct.RetestRequestedAt = s.snapshot.RetestRequestedAt
	acct.UpdatedAt = s.snapshot.UpdatedAt
	s.snapshot.Accounts[DefaultAccountKey] = acct
	s.snapshot.ActiveAccountKey = DefaultAccountKey
}

func (s *StateStore) nextAccountLabelLocked() string {
	used := make(map[string]bool, len(s.snapshot.Accounts))
	for _, a := range s.snapshot.Accounts {
		if a != nil {
			used[a.Label] = true
		}
	}
	for i := 1; ; i++ {
		label := fmt.Sprintf("账号 #%d", i)
		if !used[label] {
			return label
		}
	}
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
		if def, ok := s.snapshot.Accounts[DefaultAccountKey]; ok && def != nil && len(def.RecentTurns) == 0 && def.SignalMissingSince == "" {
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
	sort.Slice(list, func(i, j int) bool {
		if list[i].ts == list[j].ts {
			return list[i].key < list[j].key
		}
		return list[i].ts < list[j].ts
	})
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

// SetAppVersion stamps the running plugin version into the snapshot for UI/diagnostics.
func (s *StateStore) SetAppVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.AppVersion = strings.TrimSpace(v)
	_ = s.persistLocked()
}

// InlineAlertsDisabled reports whether inline alerts are currently muted.
func (s *StateStore) InlineAlertsDisabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot.InlineAlertsDisabled
}

func formatElapsedZH(sinceISO string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(sinceISO))
	if err != nil {
		return "不足 1 分钟"
	}
	d := now.Sub(t)
	if d < time.Minute {
		return "不足 1 分钟"
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		h := int(d / time.Hour)
		m := int((d % time.Hour) / time.Minute)
		if m > 0 {
			return fmt.Sprintf("%d 小时 %d 分钟", h, m)
		}
		return fmt.Sprintf("%d 小时", h)
	}
	days := int(d / (24 * time.Hour))
	hours := int((d % (24 * time.Hour)) / time.Hour)
	if hours > 0 {
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	}
	return fmt.Sprintf("%d 天", days)
}

// SetInlineAlertsEnabled toggles whether inline alerts are appended to Codex replies.
func (s *StateStore) SetInlineAlertsEnabled(enabled bool) StateSnapshot {
	return s.setAlertPolicy(enabled, nil)
}

func (s *StateStore) setAlertPolicy(enabled bool, changesOnly *bool) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if changesOnly != nil {
		s.snapshot.ChangesOnly = *changesOnly
	}
	s.snapshot.InlineAlertsDisabled = !enabled
	s.clearQuietRecoveryLocked()
	if !enabled {
		s.snapshot.PendingSimulation = ""
	}
	s.snapshot.UpdatedAt = s.now().Format(time.RFC3339)
	_ = s.persistLocked()
	return s.cloneLocked()
}

func (s *StateStore) clearQuietRecoveryLocked() {
	if s.snapshot.InlineAlertsDisabled || s.snapshot.ChangesOnly {
		s.snapshot.PendingRecoveryNotice = false
		for _, a := range s.snapshot.Accounts {
			if a != nil {
				a.PendingRecoveryNotice = false
			}
		}
	}
}

// SetAlertPolicy enables notices and chooses whether to repeat ongoing ones.
func (s *StateStore) SetAlertPolicy(changesOnly bool) StateSnapshot {
	return s.setAlertPolicy(true, &changesOnly)
}

// SetSimulation arms a one-shot simulated inline alert for end-to-end visual testing
// inside Codex ("downgraded", "still", "recovered", or "" / "off" to disarm).
func (s *StateStore) SetSimulation(mode string) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := strings.ToLower(strings.TrimSpace(mode))
	if s.snapshot.InlineAlertsDisabled {
		m = ""
	}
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

func lastEvaluation(a *AccountState) *TurnRecord {
	if a == nil {
		return nil
	}
	for i := len(a.RecentTurns) - 1; i >= 0; i-- {
		r := &a.RecentTurns[i]
		if r.ResetAfter {
			return nil
		}
		if r.FrontierModel && r.Verdict != VerdictSkipped {
			return r
		}
	}
	return nil
}

func sameWindow(prev *TurnRecord, rec TurnRecord, now time.Time) bool {
	if prev == nil || prev.Transport != rec.Transport ||
		!strings.EqualFold(prev.Upstream, rec.Upstream) ||
		(prev.Path != "" && rec.Path != "" && strings.TrimRight(prev.Path, "/") != strings.TrimRight(rec.Path, "/")) ||
		!strings.EqualFold(firstNonEmpty(prev.RequestedModel, prev.ResponseModel), firstNonEmpty(rec.RequestedModel, rec.ResponseModel)) {
		return false
	}
	last, err := time.Parse(time.RFC3339, prev.Timestamp)
	return err == nil && !now.Before(last) && now.Sub(last) <= MissChainTTL
}

// Retries and interleaved calls with the same Codex turn ID count only once.
func duplicateTurn(a *AccountState, rec TurnRecord, now time.Time) bool {
	if a == nil || rec.TurnKey == "" {
		return false
	}
	for i := len(a.RecentTurns) - 1; i >= 0; i-- {
		prev := &a.RecentTurns[i]
		if prev.ResetAfter {
			break
		}
		if prev.TurnKey == rec.TurnKey && prev.FrontierModel && prev.Verdict != VerdictSkipped {
			ts, err := time.Parse(time.RFC3339, prev.Timestamp)
			if err == nil && !now.Before(ts) && now.Sub(ts) <= MissChainTTL {
				return true
			}
		}
	}
	return false
}

func (s *StateStore) peekAlert(rec TurnRecord) (AlertKind, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peekAlertLocked(rec)
}

const (
	missingFooter      = "\n\n> ⚠️ **" + titleDowngraded + "** · 连续两轮异常。"
	mismatchFooter     = "\n\n> ⚠️ **" + titleDowngraded + "** · 返回型号低于所选型号。"
	recoveredFooter    = "\n\n> ✅ **已恢复正常**"
	simMissingFooter   = "\n\n> ⚠️ **" + titleDowngraded + "（演练）**"
	simStillFooter     = "\n\n> ⚠️ **降智持续中（演练）**"
	simRecoveredFooter = "\n\n> ✅ **已恢复正常（演练）**"
)

func (s *StateStore) peekAlertLocked(rec TurnRecord) (AlertKind, string) {
	if rec.routeID != s.routeID || s.snapshot.InlineAlertsDisabled {
		return AlertNone, ""
	}
	s.classifyLocked(&rec)
	if !rec.FrontierModel || rec.Verdict == VerdictUnsupportedEndpoint {
		return AlertNone, ""
	}
	acct := s.snapshot.Accounts[s.normalizeAccountKey(rec.AccountKey)]
	if s.snapshot.RoutePending {
		acct = nil
	}
	if duplicateTurn(acct, rec, s.now()) {
		return AlertNone, ""
	}
	switch s.snapshot.PendingSimulation {
	case "downgraded":
		return AlertSimulated, simMissingFooter
	case "still":
		return AlertSimulated, simStillFooter
	case "recovered":
		return AlertSimulated, simRecoveredFooter
	}
	prev := lastEvaluation(acct)
	same := sameWindow(prev, rec, s.now())
	switch rec.Verdict {
	case VerdictNormal:
		if !s.snapshot.ChangesOnly && same && (acct.LastAlertKind == AlertMissing || acct.PendingRecoveryNotice) {
			return AlertRecovered, recoveredFooter
		}
	case VerdictModelMismatch:
		if rec.lowerReportedModel() && (!same || acct.LastAlertKind != AlertModelMismatch) {
			return AlertModelMismatch, mismatchFooter
		}
	case VerdictSuspect:
		if same && acct.ConsecutiveMisses >= 1 {
			if acct.LastAlertKind != AlertMissing {
				return AlertMissing, missingFooter
			}
			if s.snapshot.ChangesOnly {
				return AlertNone, ""
			}
			since := acct.SignalMissingSince
			if since == "" && prev != nil {
				since = prev.Timestamp
			}
			return AlertStillMissing, fmt.Sprintf("\n\n> ⚠️ *降智已持续 %s。*", formatElapsedZH(since, s.now()))
		}
	}
	return AlertNone, ""
}

func (s *StateStore) Record(rec TurnRecord) StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordLocked(rec)
	return s.cloneLocked()
}

// The common path commits without parsing any final answer text. If a
// notice is due, inspect the bounded tail outside the lock, then recheck
// under the lock in finishReply in case another reply already showed it.
func (s *StateStore) recordIfSilent(rec TurnRecord) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind, _ := s.peekAlertLocked(rec); kind != AlertNone {
		return false
	}
	s.recordLocked(rec)
	return true
}

// Commit the notice and the completed observation together. Concurrent replies
// cannot claim the same one-shot notice. No network I/O runs under this lock.
func (s *StateStore) finishReply(rec TurnRecord, canNotify bool) *turnAlertInjector {
	s.mu.Lock()
	defer s.mu.Unlock()
	var inj *turnAlertInjector
	if canNotify {
		kind, text := s.peekAlertLocked(rec)
		if kind != AlertNone && text != "" {
			inj = &turnAlertInjector{kind: kind, text: text}
		}
		rec.AlertKind = kind
	}
	s.recordLocked(rec)
	return inj
}

func (s *StateStore) recordLocked(rec TurnRecord) {
	if rec.routeID != s.routeID {
		return
	}
	if rec.Timestamp == "" {
		rec.Timestamp = s.now().Format(time.RFC3339)
	}
	rec.AccountKey = s.normalizeAccountKey(rec.AccountKey)
	s.ensureMapsLocked()
	s.classifyLocked(&rec)
	acct := s.getOrCreateAccountLocked(rec.AccountKey)
	if s.snapshot.RoutePending && rec.FrontierModel {
		resetWindow(acct)
	}
	prev := lastEvaluation(acct)
	at, _ := time.Parse(time.RFC3339, rec.Timestamp)
	same := sameWindow(prev, rec, at)
	if rec.FrontierModel && duplicateTurn(acct, rec, at) {
		return
	}
	if rec.Verdict == VerdictSuspect && same && acct.ConsecutiveMisses >= 1 {
		rec.Verdict = VerdictSignalMissing
		rec.Note = "连续多轮缺少安全缓冲字段"
	}
	s.applyRecordLocked(acct, prev, same, rec)
	s.persistTurnLocked(rec)
}

// Replaying the bounded on-disk tail must not reclassify observations with a
// new model list, consume a second notice, or depend on the current wall clock.
func (s *StateStore) applyRecordLocked(acct *AccountState, prev *TurnRecord, same bool, rec TurnRecord) {
	if rec.FrontierModel {
		if s.snapshot.RoutePending {
			resetWindow(acct)
			s.snapshot.RoutePending = false
			same = false
		}
		acct.EffortIssue = ""
		// Preserve pending recovery notice if the first recovered reply could not
		// carry an inline banner (e.g., JSON or fenced code block) so the very next
		// normal prose reply still notifies the user of recovery.
		hadActiveMissingAlert := !s.snapshot.ChangesOnly && !s.snapshot.InlineAlertsDisabled && same && (acct.LastAlertKind == AlertMissing || acct.PendingRecoveryNotice)
		// Retain an alert only while its exact condition is uninterrupted.
		continuing := (rec.Verdict == VerdictSignalMissing && acct.LastAlertKind == AlertMissing) ||
			(rec.Verdict == VerdictModelMismatch && acct.LastAlertKind == AlertModelMismatch && rec.lowerReportedModel())
		if !same || !continuing {
			acct.LastAlertedAt, acct.LastAlertKind = "", AlertNone
		}
		if !same || rec.Verdict != VerdictNormal {
			acct.RecoveredAt, acct.LastSignalMissingSince = "", ""
			acct.PendingRecoveryNotice = false
		}
		if rec.Verdict == VerdictNormal {
			if same && acct.SignalMissingSince != "" {
				acct.LastSignalMissingSince, acct.RecoveredAt = acct.SignalMissingSince, rec.Timestamp
			}
			if hadActiveMissingAlert && rec.AlertKind != AlertRecovered {
				acct.PendingRecoveryNotice = true
			}
			s.learnFrontierModelLocked(firstNonEmpty(rec.RequestedModel, rec.ResponseModel))
		}
		if rec.Verdict != VerdictSignalMissing {
			acct.SignalMissingSince = ""
		} else if acct.SignalMissingSince == "" && prev != nil {
			acct.SignalMissingSince = prev.Timestamp
		}
		acct.Retesting = false
		acct.RetestRequestedAt = ""
	}
	switch rec.AlertKind {
	case AlertSimulated:
		s.snapshot.PendingSimulation = ""
	case AlertRecovered:
		acct.PendingRecoveryNotice = false
	case AlertMissing, AlertModelMismatch:
		acct.LastAlertedAt = rec.Timestamp
		acct.LastAlertKind = rec.AlertKind
	case AlertStillMissing:
		acct.LastAlertedAt = rec.Timestamp
		acct.LastAlertKind = AlertMissing
	}
	acct.UpstreamHost = normalizeHost(rec.Upstream)
	if len(acct.RecentTurns) >= MaxRecordedTurns {
		acct.RecentTurns[0] = TurnRecord{}
		acct.RecentTurns = acct.RecentTurns[len(acct.RecentTurns)-MaxRecordedTurns+1:]
	}
	acct.RecentTurns = append(acct.RecentTurns, rec)
	acct.UpdatedAt = rec.Timestamp
	s.snapshot.ActiveAccountKey = acct.AccountKey
	s.snapshot.UpdatedAt = rec.Timestamp
	s.recomputeAccountLocked(acct)
	s.syncTopLevelFromActiveLocked()
}

// StartRetest starts a new evaluation window without deleting history.
func (s *StateStore) StartRetest() StateSnapshot {
	snap, _ := s.retestAccount("")
	return snap
}

func (s *StateStore) retestAccount(key string) (StateSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == "" {
		key = s.snapshot.ActiveAccountKey
	}
	acct := s.snapshot.Accounts[key]
	if acct == nil {
		return StateSnapshot{}, false
	}
	nowStr := s.now().Format(time.RFC3339)
	if n := len(acct.RecentTurns); n > 0 {
		acct.RecentTurns[n-1].ResetAfter = true
	}
	acct.LastAlertedAt = ""
	acct.LastAlertKind = AlertNone
	acct.PendingRecoveryNotice = false
	acct.SignalMissingSince, acct.LastSignalMissingSince, acct.RecoveredAt = "", "", ""
	acct.EffortIssue = ""
	acct.Retesting = true
	acct.RetestRequestedAt = nowStr
	acct.UpdatedAt = nowStr
	s.snapshot.UpdatedAt = nowStr
	s.recomputeAccountLocked(acct)
	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
	return s.cloneLocked(), true
}

// Erase exactly the selected history. Keep its label stable for subsequent
// turns and leave the active routing, other accounts and preferences alone.
func (s *StateStore) clearAccount(key string) (StateSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.snapshot.Accounts[key]
	if a == nil {
		return StateSnapshot{}, false
	}
	a = newEmptyAccountState(key, a.Label)
	a.UpdatedAt = s.now().Format(time.RFC3339)
	s.snapshot.Accounts[key] = a
	s.snapshot.UpdatedAt = a.UpdatedAt
	s.syncTopLevelFromActiveLocked()
	_ = s.persistLocked()
	return s.cloneLocked(), true
}

// Clear wipes observed account history (for switching to a clean slate or relay).
func (s *StateStore) Clear() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(time.RFC3339)
	s.snapshot.PendingSimulation = ""
	s.snapshot.LearnedFrontierModels = map[string]bool{}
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
	s.refreshStaleLocked()
	return s.cloneLocked()
}

func (s *StateStore) syncTopLevelFromActiveLocked() {
	acct := s.activeAccountLocked()
	s.snapshot.ActiveAccountKey = acct.AccountKey
	s.snapshot.ActiveAccountLabel = acct.Label
	s.snapshot.AccountCount = len(s.snapshot.Accounts)
	s.snapshot.OverallVerdict = acct.OverallVerdict
	s.snapshot.OverallSummary = acct.OverallSummary
	s.snapshot.EffortIssue = acct.EffortIssue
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
	s.snapshot.SignalMissingSince = acct.SignalMissingSince
	s.snapshot.RecoveredAt = acct.RecoveredAt
	s.snapshot.LastSignalMissingSince = acct.LastSignalMissingSince
	s.snapshot.LastAlertedAt = acct.LastAlertedAt
	s.snapshot.LastAlertKind = acct.LastAlertKind
	s.snapshot.PendingRecoveryNotice = acct.PendingRecoveryNotice
	s.snapshot.Retesting = acct.Retesting
	s.snapshot.RetestRequestedAt = acct.RetestRequestedAt

	s.snapshot.Stale = acct.Stale
	s.snapshot.RecentTurns = acct.RecentTurns
	if s.snapshot.RoutePending {
		s.hidePreviousRouteLocked()
	}
}

func (s *StateStore) cloneLocked() StateSnapshot {
	cp := s.snapshot
	cp.RecentTurns = append([]TurnRecord(nil), s.snapshot.RecentTurns...)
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
	lastTS := acct.LastCheckedAt
	if ts, err := time.Parse(time.RFC3339, lastTS); err == nil {
		if s.now().Sub(ts) > StaleAfter {
			acct.Stale = true
		}
	}
}

func (s *StateStore) recomputeAccountLocked(acct *AccountState) {
	acct.TotalObservedTurns = len(acct.RecentTurns)
	acct.FrontierTurns, acct.FrontierNormalTurns, acct.FrontierMissingTurns, acct.FrontierUnverifiedTurns = 0, 0, 0, 0
	acct.ConsecutiveMisses = 0
	acct.LastNormalAt, acct.LastMissingAt, acct.LastCheckedAt, acct.LastModel = "", "", "", ""

	acct.OverallVerdict = VerdictNoData
	var prev *TurnRecord
	for i := range acct.RecentTurns {
		t := &acct.RecentTurns[i]
		if t.PlanType != "" {
			acct.PlanType = t.PlanType
		}
		if t.Quota5hPercent != "" {
			acct.Quota5hPercent = t.Quota5hPercent
		}
		if t.Quota7dPercent != "" {
			acct.Quota7dPercent = t.Quota7dPercent
		}
		if t.ResetAfter {
			prev = nil
			acct.OverallVerdict = VerdictNoData
			acct.LastCheckedAt, acct.LastModel, acct.LastNormalAt, acct.LastMissingAt = "", "", "", ""
			acct.FrontierTurns, acct.FrontierNormalTurns, acct.FrontierMissingTurns, acct.FrontierUnverifiedTurns = 0, 0, 0, 0
			acct.ConsecutiveMisses = 0
			continue
		}
		if !t.FrontierModel || t.Verdict == VerdictSkipped {
			continue
		}
		acct.LastModel = firstNonEmpty(t.RequestedModel, t.ResponseModel)
		acct.LastCheckedAt = t.Timestamp
		acct.OverallVerdict = t.Verdict
		switch t.Verdict {
		case VerdictSuspect, VerdictSignalMissing:
			if acct.ConsecutiveMisses > 0 {
				stamp, _ := time.Parse(time.RFC3339, t.Timestamp)
				if !sameWindow(prev, *t, stamp) {
					acct.ConsecutiveMisses = 0
				}
			}
			acct.FrontierTurns++
			acct.FrontierMissingTurns++
			acct.ConsecutiveMisses++
			acct.LastMissingAt = t.Timestamp
		case VerdictNormal:
			acct.FrontierTurns++
			acct.FrontierNormalTurns++
			acct.ConsecutiveMisses = 0
			acct.LastNormalAt = t.Timestamp
		default:
			acct.ConsecutiveMisses = 0
			if t.Verdict != VerdictUnsupportedEndpoint {
				acct.FrontierUnverifiedTurns++
			}
		}
		prev = t
	}
	s.recomputeAccountStaleLocked(acct)
	s.buildAccountSummaryLocked(acct)
}

func (s *StateStore) buildAccountSummaryLocked(acct *AccountState) {
	switch acct.OverallVerdict {
	case VerdictUnsupportedEndpoint:
		acct.OverallSummary = "官方按量 API 不支持此项检测。"
	case VerdictUnverifiedRelay:
		acct.OverallSummary = "检测数据不足。当前回复缺少有效的检测字段。"
	case VerdictDisabled:
		acct.OverallSummary = "服务端已关闭安全缓冲。"
	case VerdictModelMismatch:
		acct.OverallSummary = "返回型号与所选型号不同。"
		if t := lastEvaluation(acct); t != nil && t.lowerReportedModel() {
			acct.OverallSummary = titleDowngraded + "。返回型号低于所选型号。"
		}
	case VerdictNoData:
		acct.OverallSummary = "等待下一次正常对话。检测不会额外发送模型请求。"
	case VerdictNormal:
		acct.OverallSummary = titleNormal + "。安全缓冲已开启。"
	case VerdictSuspect:
		acct.OverallSummary = "本轮缺少安全缓冲字段，等待下一轮检测。"
	case VerdictSignalMissing:
		acct.OverallSummary = fmt.Sprintf(titleDowngraded+"。连续 %d 轮缺少安全缓冲字段。", acct.ConsecutiveMisses)
	}
	if acct.Stale {
		acct.OverallSummary = "历史结果（超过 24 小时） · " + acct.OverallSummary
	}
}
