//go:build windows

package observer

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/windows/registry"
)

var pacWarnOnce sync.Once

// resolveProxyFunc returns http.ProxyFromEnvironment when proxy env vars are
// configured, otherwise falls back to Windows Internet Settings system proxy
// (supporting HTTP, HTTPS, and SOCKS5 entries plus wildcard bypass rules).
func resolveProxyFunc() func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if u, err := http.ProxyFromEnvironment(req); err != nil || u != nil {
			return u, err
		}
		if req == nil || req.URL == nil {
			return nil, nil
		}
		host := strings.ToLower(req.URL.Hostname())
		if isLoopbackHost(host) {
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
		if pac, _, pErr := k.GetStringValue("AutoConfigURL"); pErr == nil && strings.TrimSpace(pac) != "" {
			pacWarnOnce.Do(func() {
				fmt.Fprintf(os.Stderr, "[codex-downgrade-watch] note: detected Windows PAC AutoConfigURL (%s); PAC scripts are not evaluated automatically — set HTTPS_PROXY if direct connections fail.\n", strings.TrimSpace(pac))
			})
		}
		return nil, nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(server) == "" {
		return nil, nil
	}
	if override, _, oErr := k.GetStringValue("ProxyOverride"); oErr == nil && override != "" {
		if matchesBypassList(target.Hostname(), override, ";") {
			return nil, nil
		}
	}
	proxyAddr := pickWindowsProxyEntry(strings.TrimSpace(server), target.Scheme)
	if proxyAddr == "" {
		return nil, nil
	}
	return url.Parse(proxyAddr)
}

func pickWindowsProxyEntry(raw, scheme string) string {
	if !strings.Contains(raw, "=") {
		if !strings.Contains(raw, "://") {
			return "http://" + raw
		}
		return raw
	}
	want := strings.ToLower(scheme)
	switch want {
	case "wss":
		want = "https"
	case "ws":
		want = "http"
	}
	var httpFallback, socksFallback string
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
		if v == "" {
			continue
		}
		if k == want {
			if !strings.Contains(v, "://") {
				return "http://" + v
			}
			return v
		}
		if httpFallback == "" && (k == "https" || k == "http") {
			if !strings.Contains(v, "://") {
				httpFallback = "http://" + v
			} else {
				httpFallback = v
			}
		}
		if socksFallback == "" && (k == "socks" || k == "socks5" || k == "socks4") {
			if !strings.Contains(v, "://") {
				socksFallback = "socks5://" + v
			} else {
				socksFallback = v
			}
		}
	}
	if httpFallback != "" {
		return httpFallback
	}
	return socksFallback
}
