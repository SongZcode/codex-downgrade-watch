package observer

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

type cachedStatus struct {
	key, etag string
	data      []byte
}

// Bound cache growth to two entries regardless of the number of users or
// requested views. Both entries and the revision are protected by StateStore.mu.
type statusCache struct {
	instance        string
	full, dashboard cachedStatus
}

func (s *StateStore) invalidateLocked() {
	s.revision++
	s.cache.full = cachedStatus{}
	s.cache.dashboard = cachedStatus{}
}

// Staleness can change while idle, independently of the write revision.
func (s *StateStore) refreshStaleLocked() {
	now := s.now()
	for _, a := range s.snapshot.Accounts {
		t, err := time.Parse(time.RFC3339, a.LastCheckedAt)
		stale := err == nil && now.Sub(t) > StaleAfter
		if a.Stale != stale {
			a.Stale = stale
			s.buildAccountSummaryLocked(a)
			if a.AccountKey == s.snapshot.ActiveAccountKey {
				s.syncTopLevelFromActiveLocked()
			}
			s.invalidateLocked()
		}
	}
}

// Keep the panel, terminal and in-chat notices on the same wording.
const (
	titleDowngraded = "已检测到降智"
	titleNormal     = "状态正常"
	titleWaiting    = "暂无检测数据"
	titleIncomplete = "检测数据不足"
	titleNextTurn   = "等待下一轮检测"
)

// Outcome is the user-facing conclusion. Technical details are available
// only through the explicit diagnostic API and the verbose CLI.
type Outcome struct {
	State     string `json:"state"`
	Title     string `json:"title"`
	CheckedAt string `json:"last_checked_at,omitempty"`
}

func (a *AccountState) Outcome() Outcome {
	if a == nil || a.Retesting || a.Stale || a.EffortIssue != "" || a.OverallVerdict == VerdictNoData {
		return Outcome{State: "waiting", Title: titleWaiting}
	}
	v := Outcome{State: "unknown", Title: titleIncomplete, CheckedAt: a.LastCheckedAt}
	switch a.OverallVerdict {
	case VerdictUnsupportedEndpoint:
		v.Title = "当前接口不支持检测"
	case VerdictSuspect:
		v.Title = titleNextTurn
	case VerdictNormal:
		v.State, v.Title = "normal", titleNormal
	case VerdictSignalMissing:
		v.State, v.Title = "downgraded", titleDowngraded
	case VerdictModelMismatch:
		if last := lastEvaluation(a); last != nil && last.lowerReportedModel() {
			v.State, v.Title = "downgraded", titleDowngraded
		}
	}
	return v
}

type dashboardView struct {
	Outcome
	AppVersion           string `json:"app_version"`
	InlineAlertsDisabled bool   `json:"inline_alerts_disabled"`
	ChangesOnly          bool   `json:"changes_only"`
	PendingSimulation    string `json:"pending_simulation,omitempty"`
	StorageIssue         string `json:"storage_issue,omitempty"`
}

func (s *StateStore) dashboardLocked(a *AccountState) dashboardView {
	outcome := a.Outcome()
	if a.AccountKey == s.snapshot.ActiveAccountKey {
		outcome = s.snapshot.Outcome()
	}
	return dashboardView{
		Outcome: outcome, AppVersion: s.snapshot.AppVersion,
		InlineAlertsDisabled: s.snapshot.InlineAlertsDisabled,
		ChangesOnly:          s.snapshot.ChangesOnly, PendingSimulation: s.snapshot.PendingSimulation,
		StorageIssue: s.snapshot.StorageIssue,
	}
}

func (s *StateStore) statusJSON(dashboard bool, key string) (cachedStatus, bool) {
	s.mu.Lock()
	s.refreshStaleLocked()
	cache := &s.cache.full
	if dashboard {
		cache = &s.cache.dashboard
		if key == "" {
			key = s.snapshot.ActiveAccountKey
		}
		if s.snapshot.Accounts[key] == nil {
			s.mu.Unlock()
			return cachedStatus{}, false
		}
	} else {
		key = ""
	}
	if cache.data != nil && cache.key == key {
		value := *cache
		s.mu.Unlock()
		return value, true
	}
	if s.cache.instance == "" {
		s.cache.instance = rand.Text()
	}
	rev := s.revision
	// Never use a user-provided account name directly in an HTTP header.
	etag := fmt.Sprintf(`"%s-%d-%t-%x"`, s.cache.instance, rev, dashboard, key)
	var snapshot any
	if dashboard {
		snapshot = s.dashboardLocked(s.snapshot.Accounts[key])
	} else {
		snapshot = s.cloneLocked()
	}
	s.mu.Unlock()

	// JSON encoding and slow clients never hold the turn processing lock.
	data, err := json.Marshal(snapshot)
	if err != nil {
		return cachedStatus{}, false
	}
	value := cachedStatus{key, etag, data}
	s.mu.Lock()
	if s.revision == rev {
		*cache = value
	}
	s.mu.Unlock()
	return value, true
}

func (p *Proxy) serveStatus(w http.ResponseWriter, r *http.Request, dashboard bool, key string) {
	v, ok := p.store.statusJSON(dashboard, key)
	if !ok {
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	w.Header().Set("ETag", v.etag)
	if r.Method == http.MethodGet && r.Header.Get("If-None-Match") == v.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(v.data)
}

type healthStatus struct {
	OK           bool    `json:"ok"`
	PID          int     `json:"pid"`
	Version      string  `json:"app_version"`
	Upstream     string  `json:"upstream"`
	Verdict      Verdict `json:"overall_verdict"`
	Turns        int     `json:"frontier_turns"`
	Muted        bool    `json:"inline_alerts_disabled"`
	Label        string  `json:"active_account_label"`
	Accounts     int     `json:"account_count"`
	UpdatedAt    string  `json:"updated_at"`
	StorageIssue string  `json:"storage_issue,omitempty"`
}

func (p *Proxy) health() healthStatus {
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	v := &p.store.snapshot
	return healthStatus{
		OK: true, PID: os.Getpid(), Version: v.AppVersion, Upstream: p.upstream.String(),
		Verdict: v.OverallVerdict, Turns: v.FrontierTurns, Muted: v.InlineAlertsDisabled,
		Label: v.ActiveAccountLabel, Accounts: v.AccountCount, UpdatedAt: v.UpdatedAt, StorageIssue: v.StorageIssue,
	}
}
