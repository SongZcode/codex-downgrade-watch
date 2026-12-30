package observer

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func localControlOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return u.Scheme == scheme && strings.EqualFold(r.Host, u.Host)
}

func (p *Proxy) handleControl(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if !isLoopbackHost(r.Host) || !localControlOrigin(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "local access required", http.StatusForbidden)
		return
	}
	sub := strings.TrimPrefix(r.URL.Path, ControlPrefix)
	q := r.URL.Query()
	view := q.Get("view") == "dashboard"
	key := q.Get("account")
	switch sub {
	case "health", "status", "", "app.js", "style.css", "icon.svg":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "GET required", http.StatusMethodNotAllowed)
			return
		}
		switch sub {
		case "health":
			h.Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(p.health())
		case "status", "":
			h.Set("Vary", "Accept")
			if strings.Contains(r.Header.Get("Accept"), "text/html") && q.Get("format") != "json" {
				serveDashboardAsset(w, "index.html")
			} else {
				p.serveStatus(w, r, view, key)
			}
		default:
			serveDashboardAsset(w, sub)
		}
		return
	case "alerts", "simulate", "retest", "clear":
		if r.Method != http.MethodPost {
			h.Set("Allow", "POST")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}

	var ok bool
	switch sub {
	case "alerts":
		ok = p.updateAlertPolicy(r)
	case "simulate":
		mode := strings.ToLower(strings.TrimSpace(q.Get("mode")))
		switch mode {
		case "downgraded", "downgrade", "still", "still_downgraded", "recover", "recovered", "off":
			p.store.SetSimulation(mode)
			ok = true
		}
	case "retest":
		_, ok = p.store.retestAccount(key)
	case "clear":
		// Bad or missing scope in a targeted request must never erase everyone.
		switch q.Get("scope") {
		case "account":
			if key != "" {
				_, ok = p.store.clearAccount(key)
			}
		case "all", "":
			if !q.Has("account") && (!view || q.Get("scope") == "all") {
				p.store.Clear()
				ok = true
			}
		}
	}
	if !ok {
		http.Error(w, "invalid option or account", http.StatusBadRequest)
		return
	}
	p.serveStatus(w, r, view, key)
}

func (p *Proxy) updateAlertPolicy(r *http.Request) bool {
	q := r.URL.Query()
	if q.Has("policy") {
		policy := q.Get("policy")
		switch policy {
		case "off":
			p.store.SetInlineAlertsEnabled(false)
		case "all", "changes":
			changes := policy == "changes"
			p.store.SetAlertPolicy(changes)
		default:
			return false
		}
		return true
	}
	var enabled bool
	if q.Has("enabled") {
		switch strings.ToLower(strings.TrimSpace(q.Get("enabled"))) {
		case "true", "on", "1":
			enabled = true
		case "false", "off", "0":
			enabled = false
		default:
			return false
		}
	} else {
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		if err != nil || len(data) > 4096 || json.Unmarshal(data, &body) != nil || body.Enabled == nil {
			return false
		}
		enabled = *body.Enabled
	}
	p.store.SetInlineAlertsEnabled(enabled)
	return true
}
