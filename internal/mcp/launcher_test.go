package mcp

import "testing"

func TestDashboardAppFallback(t *testing.T) {
	const target = "http://127.0.0.1:18765/__downgrade_watch/status"
	args := dashboardApp("example-browser", target).Args
	if len(args) != 3 || args[1] != "--app="+target+"?window=popup" || args[2] != "--window-size=368,304" {
		t.Fatalf("expected one compact app window, got %q", args)
	}
}
