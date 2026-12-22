//go:build !windows

package observer

import (
	"net/http"
	"net/url"
)

func resolveProxyFunc() func(*http.Request) (*url.URL, error) {
	return http.ProxyFromEnvironment
}
