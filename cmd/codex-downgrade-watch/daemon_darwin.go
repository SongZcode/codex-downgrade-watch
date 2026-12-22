//go:build darwin

package main

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const darwinAgentLabel = "com.songzcode.codex-downgrade-watch"

func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func darwinPlistPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", darwinAgentLabel+".plist"), nil
}

func installAutostart(codexHome, binPath string) error {
	p, err := darwinPlistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	logPath := daemonLogPath(codexHome)
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array>
    <string>%s</string>
    <string>proxy</string>
    <string>--codex-home</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, darwinAgentLabel, html.EscapeString(binPath), html.EscapeString(codexHome), html.EscapeString(logPath), html.EscapeString(logPath))
	if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	_ = exec.Command("launchctl", "load", p).Run()
	return nil
}

func removeAutostart(_ string) error {
	p, err := darwinPlistPath()
	if err != nil {
		return nil
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	_ = os.Remove(p)
	return nil
}
func daemonImage(pid int) (string, error) {
	b, err := exec.Command("/bin/ps", "-p", fmt.Sprint(pid), "-o", "comm=").Output()
	return strings.TrimSpace(string(b)), err
}
