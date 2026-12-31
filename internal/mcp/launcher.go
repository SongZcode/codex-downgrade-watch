package mcp

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Keep standalone browser windows compact when a native host is unavailable.
// Normal tabs opened as a last resort do not get the pop-up marker.
func dashboardApp(path, target string) *exec.Cmd {
	return exec.Command(path, "--app="+target+"?window=popup", "--window-size=368,304")
}

// OpenDashboardWindow opens the visual status dashboard in a clean standalone
// desktop app window (Chrome/Edge --app mode, no tabs or URL bar) when
// available, falling back to the OS default browser.
func OpenDashboardWindow(targetURL string) error {
	if targetURL == "" {
		return fmt.Errorf("empty dashboard URL")
	}
	switch runtime.GOOS {
	case "windows":
		if browser := findWindowsAppBrowser(); browser != "" {
			cmd := dashboardApp(browser, targetURL)
			if err := cmd.Start(); err == nil {
				_ = cmd.Process.Release()
				return nil
			}
		}
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil

	case "darwin":
		for _, app := range []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		} {
			if st, err := os.Stat(app); err == nil && !st.IsDir() {
				cmd := dashboardApp(app, targetURL)
				if err := cmd.Start(); err == nil {
					_ = cmd.Process.Release()
					return nil
				}
			}
		}
		cmd := exec.Command("open", targetURL)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil

	default:
		for _, bin := range []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"} {
			if p, err := exec.LookPath(bin); err == nil {
				cmd := dashboardApp(p, targetURL)
				if err := cmd.Start(); err == nil {
					_ = cmd.Process.Release()
					return nil
				}
			}
		}
		cmd := exec.Command("xdg-open", targetURL)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	}
}

func findWindowsAppBrowser() string {
	pf86 := os.Getenv("ProgramFiles(x86)")
	pf := os.Getenv("ProgramFiles")
	local := os.Getenv("LOCALAPPDATA")
	candidates := []string{
		filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(local, "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}
