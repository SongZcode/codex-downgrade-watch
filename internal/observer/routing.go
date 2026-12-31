package observer

// BindRoute is called once, before the proxy is published. An old WebSocket
// may finish after a switch, but cannot claim the next route's alert or result.
func (p *Proxy) BindRoute(id string) { p.routeID = id }

func (p *Proxy) CloseIdleConnections() { p.httpClient.CloseIdleConnections() }

func (s *StateStore) SelectRoute(key, id, upstream string, reset bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routeID = id
	if !reset && s.snapshot.SelectedRoute == key && s.snapshot.UpstreamURL == upstream {
		return
	}
	s.snapshot.SelectedRoute, s.snapshot.UpstreamURL = key, upstream
	s.snapshot.RoutePending = true
	// A new provider or login must not inherit any queued recovery.
	for _, account := range s.snapshot.Accounts {
		account.RecoveryPendingAt = ""
	}
	s.snapshot.PendingSimulation = ""
	s.hidePreviousRouteLocked()
	_ = s.persistLocked()
}

func (s *StateStore) hidePreviousRouteLocked() {
	v := &s.snapshot
	v.OverallVerdict, v.OverallSummary = VerdictNoData, "等待当前连接的新回复。"
	v.LastCheckedAt, v.LastModel, v.EffortIssue = "", "", ""
	v.Stale, v.Retesting = false, false
	v.LastNormalAt, v.LastMissingAt, v.RecoveredAt, v.LastAlertedAt = "", "", "", ""
	v.LastAlertKind, v.SignalMissingSince, v.LastSignalMissingSince = AlertNone, "", ""
	v.PlanType, v.Quota5hPercent, v.Quota7dPercent = "", "", ""
	v.ConsecutiveMisses, v.TotalObservedTurns, v.FrontierTurns = 0, 0, 0
	v.FrontierNormalTurns, v.FrontierMissingTurns, v.FrontierUnverifiedTurns = 0, 0, 0
	v.RecentTurns = nil
}

func resetWindow(a *AccountState) {
	if n := len(a.RecentTurns); n > 0 {
		a.RecentTurns[n-1].ResetAfter = true
	}
	a.LastAlertKind, a.LastAlertedAt, a.SignalMissingSince = AlertNone, "", ""
	a.ConsecutiveMisses = 0
	a.RecoveryPendingAt = ""
}

func (v *StateSnapshot) Outcome() Outcome {
	if v.RoutePending {
		return (*AccountState)(nil).Outcome()
	}
	return v.Accounts[v.ActiveAccountKey].Outcome()
}
