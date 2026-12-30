package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"codex-downgrade-watch/internal/observer"
)

type routeTable struct {
	cfg          watchConfig
	id, selected string
	control, api *observer.Proxy
	proxies      map[string]*observer.Proxy
	paused       bool
}

func (t *routeTable) closeIdle() {
	for _, p := range t.proxies {
		p.CloseIdleConnections()
	}
	if t.api != nil {
		t.api.CloseIdleConnections()
	}
}

// Readers acquire one immutable table for an entire HTTP exchange or WebSocket.
// Config I/O and construction of replacement transports run outside this path.
type routeFollower struct {
	home      string
	store     *observer.StateStore
	table     atomic.Pointer[routeTable]
	mu        sync.Mutex
	mod, auth fileStamp
}

type fileStamp struct{ Size, Modified int64 }

func stamp(file string) fileStamp {
	if info, err := os.Stat(file); err == nil {
		return fileStamp{info.Size(), info.ModTime().UnixNano()}
	}
	return fileStamp{}
}

func managedHandler(home string, cfg watchConfig, store *observer.StateStore) (http.Handler, func(), error) {
	if cfg.RouteMode != autoRouteMode {
		p, e := observer.NewProxy(cfg.UpstreamURL, store)
		if e != nil {
			return nil, nil, e
		}
		route := watchRoute{Provider: cfg.ProviderName, Target: cfg.UpstreamURL}
		store.SelectRoute("fixed:"+route.key(), "", cfg.UpstreamURL, false)
		return p, p.CloseIdleConnections, nil
	}
	f := &routeFollower{home: home, store: store}
	if err := f.swap(cfg, false, false); err != nil {
		return nil, nil, err
	}
	f.auth = stamp(filepath.Join(home, "auth.json")) // metadata only; never open credentials
	f.refresh()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(600 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				f.refresh()
			}
		}
	}()
	return f, func() { cancel(); <-stopped; f.table.Load().closeIdle() }, nil
}

func (f *routeFollower) swap(cfg watchConfig, paused, loginChanged bool) error {
	old := f.table.Load()
	if old != nil && !loginChanged && old.paused == paused && reflect.DeepEqual(old.cfg, cfg) {
		return nil
	}
	sel, ok := cfg.activeRoute()
	if !ok || sel.Target != cfg.UpstreamURL {
		return errors.New("未找到当前连接的原始地址")
	}
	t := &routeTable{cfg: cfg, id: rand.Text(), selected: sel.key(), proxies: make(map[string]*observer.Proxy), paused: paused}
	if old != nil && !loginChanged && old.selected == t.selected && old.paused == paused {
		t.id = old.id
	}
	for _, route := range cfg.Routes {
		if _, err := observer.ParseUpstream(route.Target, cfg.ListenAddr); err != nil {
			return err
		}
		p, e := observer.NewProxy(route.Target, f.store)
		if e != nil {
			return e
		}
		key := route.key()
		p.BindRoute(t.id + ":" + key)
		if key == t.selected {
			t.control = p
		}
		if route.builtin() {
			if route.Target != officialUpstream {
				return errors.New("官方线路配置不一致")
			}
			key = "openai"
			t.api, e = observer.NewProxy(openAIAPIUpstream, f.store)
			if e != nil {
				return e
			}
			t.api.BindRoute(t.id + ":" + route.key())
		}
		t.proxies[key] = p
	}
	routeID := t.id + ":" + t.selected
	stable := t.selected
	if paused {
		routeID = "paused"
		stable = "paused"
	}
	f.store.SelectRoute(stable, routeID, cfg.UpstreamURL, loginChanged)
	f.table.Store(t)
	if old != nil {
		old.closeIdle()
	}
	return nil
}

func (f *routeFollower) refresh() {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.table.Load()
	file := filepath.Join(f.home, "config.toml")
	meta := stamp(file)
	auth := stamp(filepath.Join(f.home, "auth.json"))
	loginChanged := auth != f.auth && t.cfg.ProviderName == "openai"
	f.auth = auth
	if meta == f.mod && meta.Size > 0 && !loginChanged {
		return
	}
	if err := f.reconcile(file, t.cfg, meta, loginChanged); err != nil {
		// Never act on incomplete TOML. Continue forwarding already-pinned
		// URLs, withhold stale results, and retry on the next check.
		_ = f.swap(t.cfg, true, false)
		f.mod = fileStamp{}
	}
}

func (f *routeFollower) reconcile(file string, prior watchConfig, meta fileStamp, loginChanged bool) error {
	old, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(old)) == 0 || stamp(file) != meta {
		return errors.New("正在保存 Codex 配置")
	}
	raw := normalizeConfigText(string(old))
	doc, err := parseUserConfig(raw)
	if err != nil {
		return err
	}
	enabled, present := table(table(doc, "plugins"), pluginFullID)["enabled"].(bool)
	// Removing the plugin registration is an opt-out, just like disabling it.
	if !present || !enabled {
		plain := unwrapRoutes(raw, prior)
		if plain != raw {
			if _, err = parseUserConfig(plain); err != nil {
				return err
			}
			if err = putConfig(file, []byte(withUserFormat(string(old), plain)), &old); err != nil {
				return err
			}
		}
		if err = f.swap(prior, true, false); err != nil {
			return err
		}
		f.mod = stamp(file)
		return nil
	}
	cfg, updated, err := planAutomatic(unwrapRoutes(raw, prior), prior)
	if err != nil {
		return err
	}
	next := []byte(withUserFormat(string(old), updated))
	if !reflect.DeepEqual(prior, cfg) {
		if err = saveWatchConfig(f.home, cfg); err != nil {
			return err
		}
	}
	if !bytes.Equal(old, next) {
		if err = putConfig(file, next, &old); err != nil {
			if !reflect.DeepEqual(prior, cfg) {
				_ = saveWatchConfig(f.home, prior)
			}
			return err
		}
	}
	if err = f.swap(cfg, false, loginChanged); err != nil {
		return err
	}
	f.mod = stamp(file)
	return nil
}

func (f *routeFollower) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := f.table.Load()
	path := r.URL.Path
	if strings.HasPrefix(path, observer.ControlPrefix) {
		if path == observer.ControlPrefix+"status" {
			f.refresh()
			t = f.table.Load()
		}
		t.control.ServeHTTP(w, r)
		return
	}
	key, prefix := "", ""
	switch {
	case strings.HasPrefix(path, watchPrefix):
		key, _, _ = strings.Cut(strings.TrimPrefix(path, watchPrefix), "/")
		if len(key) != 24 {
			http.NotFound(w, r)
			return
		}
		prefix = watchPrefix + key
	case path == "/backend-api/codex" || strings.HasPrefix(path, "/backend-api/codex/"):
		key = "openai"
	default:
		http.NotFound(w, r)
		return
	}
	// A client may already have read a newly saved provider before the next tick.
	if key != t.selected && !(key == "openai" && t.cfg.ProviderName == "openai" && t.proxies[key] != nil) {
		f.refresh()
		t = f.table.Load()
	}
	p, ok := t.proxies[key]
	if !ok {
		http.Error(w, "Unknown or retired Codex route. Reopen the conversation.", http.StatusNotFound)
		return
	}
	// Only the built-in route can use the official developer API. A named
	// provider always retains its own destination, even if it uses sk- keys.
	if key == "openai" && r.Header.Get("ChatGPT-Account-Id") == "" && strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer sk-") {
		p = t.api
		prefix = "/backend-api/codex"
	}
	if prefix != "" {
		copy := new(http.Request)
		*copy = *r
		copy.URL = requestForRoute(r.URL, prefix)
		r = copy
	}
	p.ServeHTTP(w, r)
}
