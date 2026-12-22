//go:build !windows && !darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

const linuxServiceName = "codex-downgrade-watch.service"

func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func linuxServicePath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config", "systemd", "user", linuxServiceName), nil
}

func installAutostart(codexHome, binPath string) error {
	p, err := linuxServicePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	unit := fmt.Sprintf(`[Unit]
Description=Codex Downgrade Watch Local Passive Observer Proxy
After=network.target

[Service]
ExecStart=%q proxy --codex-home %q
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`, binPath, codexHome)
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	_ = exec.Command("systemctl", "--user", "enable", "--now", linuxServiceName).Run()
	return nil
}

func removeAutostart(_ string) error {
	p, err := linuxServicePath()
	if err != nil {
		return nil
	}
	_ = exec.Command("systemctl", "--user", "disable", "--now", linuxServiceName).Run()
	_ = os.Remove(p)
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return nil
}
func daemonImage(pid int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}
