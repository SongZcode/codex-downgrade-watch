//go:build windows

package observer

import (
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// resolveProxyFunc returns http.ProxyFromEnvironment when proxy env vars are
// configured, otherwise falls back to Windows Internet Settings system proxy
// (so users running Clash System Proxy without TUN work seamlessly).
func resolveProxyFunc() func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if u, err := http.ProxyFromEnvironment(req); err != nil || u != nil {
			return u, err
		}
		if req == nil || req.URL == nil {
			return nil, nil
		}
		host := strings.ToLower(req.URL.Hostname())
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return nil, nil
		}
		return readWindowsSystemProxy(req.URL)
	}
}

func readWindowsSystemProxy(target *url.URL) (*url.URL, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()

	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return nil, nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(server) == "" {
		return nil, nil
	}
	if override, _, oErr := k.GetStringValue("ProxyOverride"); oErr == nil && override != "" {
		if matchesWindowsBypass(target.Hostname(), override) {
			return nil, nil
		}
	}
	proxyAddr := pickWindowsProxyEntry(strings.TrimSpace(server), target.Scheme)
	if proxyAddr == "" {
		return nil, nil
	}
	if !strings.Contains(proxyAddr, "://") {
		proxyAddr = "http://" + proxyAddr
	}
	return url.Parse(proxyAddr)
}

func pickWindowsProxyEntry(raw, scheme string) string {
	if !strings.Contains(raw, "=") {
		return raw
	}
	want := strings.ToLower(scheme)
	if want == "wss" {
		want = "https"
	} else if want == "ws" {
		want = "http"
	}
	var fallback string
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		v := strings.TrimSpace(kv[1])
		if k == want {
			return v
		}
		if fallback == "" && (k == "https" || k == "http") {
			fallback = v
		}
	}
	return fallback
}

func matchesWindowsBypass(host, override string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, rule := range strings.Split(override, ";") {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "<local>" && !strings.Contains(h, ".") {
			return true
		}
		if r == h {
			return true
		}
		if strings.HasPrefix(r, "*.") && strings.HasSuffix(h, r[1:]) {
			return true
		}
	}
	return false
}
