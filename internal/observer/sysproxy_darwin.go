//go:build darwin

package observer

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type darwinProxySnapshot struct {
	fetchedAt  time.Time
	httpProxy  string
	httpsProxy string
	socksProxy string
	exceptions []string
}

var (
	darwinProxyMu    sync.Mutex
	darwinProxyCache darwinProxySnapshot
)

// resolveProxyFunc uses environment variables first, then falls back to macOS
// System Preferences proxy settings via `scutil --proxy` (cached for 15s) so
// GUI apps using Clash Verge / Surge / Shadowrocket System Proxy work out of the box.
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
		snap := getDarwinProxySnapshot()
		if len(snap.exceptions) > 0 && matchesBypassRules(host, snap.exceptions) {
			return nil, nil
		}
		scheme := strings.ToLower(req.URL.Scheme)
		var picked string
		switch scheme {
		case "https", "wss":
			picked = firstNonEmpty(snap.httpsProxy, snap.httpProxy, snap.socksProxy)
		case "http", "ws":
			picked = firstNonEmpty(snap.httpProxy, snap.httpsProxy, snap.socksProxy)
		default:
			picked = firstNonEmpty(snap.httpsProxy, snap.httpProxy, snap.socksProxy)
		}
		if picked == "" {
			return nil, nil
		}
		return url.Parse(picked)
	}
}

func getDarwinProxySnapshot() darwinProxySnapshot {
	darwinProxyMu.Lock()
	defer darwinProxyMu.Unlock()
	if !darwinProxyCache.fetchedAt.IsZero() && time.Since(darwinProxyCache.fetchedAt) < 15*time.Second {
		return darwinProxyCache
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "scutil", "--proxy").Output()
	if err != nil {
		darwinProxyCache = darwinProxySnapshot{fetchedAt: time.Now()}
		return darwinProxyCache
	}
	darwinProxyCache = parseScutilProxyOutput(string(out))
	darwinProxyCache.fetchedAt = time.Now()
	return darwinProxyCache
}

func parseScutilProxyOutput(out string) darwinProxySnapshot {
	var snap darwinProxySnapshot
	kv := map[string]string{}
	inExceptions := false
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "ExceptionsList") && strings.Contains(line, "{") {
			inExceptions = true
			continue
		}
		if inExceptions {
			if line == "}" {
				inExceptions = false
				continue
			}
			if idx := strings.Index(line, ":"); idx > 0 {
				val := strings.TrimSpace(line[idx+1:])
				if val != "" {
					snap.exceptions = append(snap.exceptions, val)
				}
			}
			continue
		}
		if idx := strings.Index(line, ":"); idx > 0 {
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			kv[k] = v
		}
	}
	if kv["HTTPEnable"] == "1" && kv["HTTPProxy"] != "" && kv["HTTPPort"] != "" {
		snap.httpProxy = "http://" + kv["HTTPProxy"] + ":" + kv["HTTPPort"]
	}
	if kv["HTTPSEnable"] == "1" && kv["HTTPSProxy"] != "" && kv["HTTPSPort"] != "" {
		snap.httpsProxy = "http://" + kv["HTTPSProxy"] + ":" + kv["HTTPSPort"]
	}
	if kv["SOCKSEnable"] == "1" && kv["SOCKSProxy"] != "" && kv["SOCKSPort"] != "" {
		snap.socksProxy = "socks5://" + kv["SOCKSProxy"] + ":" + kv["SOCKSPort"]
	}
	return snap
}
