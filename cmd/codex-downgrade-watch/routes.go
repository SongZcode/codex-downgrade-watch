package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"codex-downgrade-watch/internal/observer"
	"github.com/pelletier/go-toml/v2"
)

const (
	autoRouteMode   = "auto"
	manualRouteMode = "manual"
	fixedRouteMode  = "fixed"
	watchPrefix     = "/__cdw/"
)

// Provider and destination are permanently bound to one local path. A client
// which cached another provider's URL must never be forwarded to a new host.
type watchRoute struct {
	Provider string `json:"provider"`
	Original string `json:"original,omitempty"`
	Target   string `json:"target"`
}

func (r watchRoute) key() string {
	sum := sha256.Sum256([]byte(r.Provider + "\x00" + r.Target))
	return fmt.Sprintf("%x", sum[:12])
}

func (r watchRoute) builtin() bool { return r.Provider == "openai" && r.Original == "" }

func (r watchRoute) local(listen string) string {
	raw := localProxyURLForUpstream(listen, r.Target)
	if r.builtin() {
		return raw
	}
	return "http://" + listen + watchPrefix + r.key() + strings.TrimPrefix(raw, "http://"+listen)
}

func (c watchConfig) activeRoute() (watchRoute, bool) {
	for _, r := range c.Routes {
		if r.Provider == c.ProviderName {
			return r, true
		}
	}
	return watchRoute{}, false
}

func (c watchConfig) localRoute() string {
	if r, ok := c.activeRoute(); ok {
		return r.local(c.ListenAddr)
	}
	return localProxyURLForUpstream(c.ListenAddr, c.UpstreamURL)
}

func (r watchRoute) current(raw string) string {
	if r.Provider == "openai" {
		return detectTopLevelString(raw, "openai_base_url")
	}
	return detectProviderBaseURL(raw, r.Provider)
}

func (r watchRoute) replace(raw, value string) string {
	if r.current(raw) == value {
		return raw
	}
	if r.Provider == "openai" {
		if value == "" {
			return removeTopLevelKey(raw, "openai_base_url")
		}
		return setTopLevelString(raw, "openai_base_url", value)
	}
	return rewriteProviderBaseURL(raw, r.Provider, value)
}

func unwrapRoutes(raw string, cfg watchConfig) string {
	for _, r := range cfg.Routes {
		if r.current(raw) == r.local(cfg.ListenAddr) {
			raw = r.replace(raw, r.Original)
		}
	}
	return raw
}

func table(m map[string]any, k string) map[string]any {
	t, _ := m[k].(map[string]any)
	return t
}
func value(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}

func parseUserConfig(raw string) (map[string]any, error) {
	var v map[string]any
	if len(raw) > 8<<20 || toml.Unmarshal([]byte(strings.TrimPrefix(raw, "\ufeff")), &v) != nil {
		// Parser errors can include complete lines with credentials.
		return nil, errors.New("Codex 配置尚未写完或格式有误，保留原文件")
	}
	if v == nil {
		v = map[string]any{}
	}
	return v, nil
}

func selectedProvider(doc map[string]any) string {
	name := value(doc, "model_provider")
	if profile := value(doc, "profile"); profile != "" {
		if p := value(table(table(doc, "profiles"), profile), "model_provider"); p != "" {
			name = p
		}
	}
	if name == "" || strings.EqualFold(name, "openai") {
		return "openai"
	}
	return name
}

func normalizeConfigText(raw string) string {
	return strings.ReplaceAll(strings.TrimPrefix(raw, "\ufeff"), "\r\n", "\n")
}

func withUserFormat(previous, raw string) string {
	raw = normalizeConfigText(raw)
	if strings.Contains(previous, "\r\n") {
		raw = strings.ReplaceAll(raw, "\n", "\r\n")
	}
	if strings.HasPrefix(previous, "\ufeff") {
		raw = "\ufeff" + raw
	}
	return raw
}

// The caller unwrapped only URLs still owned by this installation. Stage all
// response providers up front: switching only model_provider then needs no
// config edit, restart or connection to any of their upstreams.
func planAutomatic(raw string, c watchConfig) (watchConfig, string, error) {
	raw = normalizeConfigText(raw)
	doc, err := parseUserConfig(raw)
	if err != nil {
		return c, raw, err
	}
	selected := selectedProvider(doc)
	providers := table(doc, "model_providers")
	names := []string{"openai"}
	for k, v := range providers {
		t, ok := v.(map[string]any)
		if !ok || k == "openai" || k == "" {
			continue
		}
		if wire := value(t, "wire_api"); wire != "" && wire != "responses" {
			continue
		}
		if value(t, "base_url") != "" {
			names = append(names, k)
		}
	}
	sort.Strings(names[1:])
	c.RouteMode, c.ProviderName, c.Routes = autoRouteMode, selected, nil
	c.OriginalBaseURL, c.OriginalOpenAIBaseURL, c.ModifiedOfficial = "", "", false
	for _, name := range names {
		target, key := table(providers, name), "base_url"
		if name == "openai" {
			target, key = doc, "openai_base_url"
		}
		orig := value(target, key)
		if _, set := target[key]; set && orig == "" {
			if name != selected {
				continue
			}
			return c, raw, errors.New("无法识别当前连接地址，请检查 Codex 配置")
		}
		r := watchRoute{Provider: name, Original: orig, Target: orig}
		if r.builtin() {
			r.Target = officialUpstream
		}
		parsed, e := observer.ParseUpstream(r.Target, c.ListenAddr)
		if e != nil || (parsed != nil && (parsed.RawPath != "" || strings.Contains(parsed.Path, "//") || strings.HasPrefix(parsed.Path, observer.ControlPrefix))) {
			if name != selected {
				continue
			}
			return c, raw, errors.New("当前提供商的地址无效或会形成转发循环，已保留原配置")
		}
		if r.current(raw) != orig {
			if name != selected {
				continue
			}
			return c, raw, errors.New("当前连接使用了无法安全改写的 TOML 格式")
		}
		local := r.local(c.ListenAddr)
		raw = r.replace(raw, local)
		target[key] = local
		c.Routes = append(c.Routes, r)
		if name == selected {
			c.UpstreamURL = r.Target
			if name == "openai" {
				c.OriginalOpenAIBaseURL = orig
				c.ModifiedOfficial = true
			} else {
				c.OriginalBaseURL = orig
			}
		}
	}
	if _, ok := c.activeRoute(); !ok {
		return c, raw, errors.New("当前提供商还没有可用的 Responses 地址")
	}
	after, e := parseUserConfig(raw)
	if e != nil || !reflect.DeepEqual(doc, after) {
		return c, raw, errors.New("无法保证只变更连接地址，已保留原配置")
	}
	return c, raw, nil
}

// Replace a config only if the version we read is still on disk. Never
// follow links, truncate a concurrent editor's write or publish partial TOML.
func putConfig(file string, data []byte, expected *[]byte) error {
	item, err := os.Lstat(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if item != nil && !item.Mode().IsRegular() {
		return errors.New("配置路径不是普通文件")
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".cdw-*.tmp")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if expected != nil {
		current, readErr := os.ReadFile(file)
		if readErr != nil && !os.IsNotExist(readErr) {
			return readErr
		}
		if !bytes.Equal(current, *expected) {
			return errors.New("配置已被其他程序更新，稍后重新读取")
		}
		if readErr == nil && bytes.Equal(current, data) {
			return nil
		}
	}
	return os.Rename(path, file)
}

// A request cannot choose an upstream through a header or an arbitrary URL.
// The allowlist is built exclusively from validated, local provider settings.
func requestForRoute(in *url.URL, prefix string) *url.URL {
	u := *in
	u.Path = strings.TrimPrefix(in.Path, prefix)
	u.RawPath = ""
	if u.Path == "" {
		u.Path = "/"
	}
	return &u
}
