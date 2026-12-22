//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const windowsRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const windowsRunValueName = "CodexDowngradeWatch"

func configureDetachedCmd(cmd *exec.Cmd) {
	const (
		createNewProcessGroup = 0x00000200
		detachedProcess       = 0x00000008
		createNoWindow        = 0x08000000
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNewProcessGroup | detachedProcess | createNoWindow,
	}
}

// installAutostart registers a Windows user-level Run entry that invokes our
// hidden launcher (`autostart-launch`), which immediately hides its console and
// spawns the detached CREATE_NO_WINDOW proxy daemon so no lingering black cmd
// window ever stays open on desktop login.
func installAutostart(codexHome, binPath string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, windowsRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	cmdLine := fmt.Sprintf(`"%s" autostart-launch --codex-home "%s"`, binPath, codexHome)
	return k.SetStringValue(windowsRunValueName, cmdLine)
}

func removeAutostart(_ string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKey, registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	_ = k.DeleteValue(windowsRunValueName)
	return nil
}
func daemonImage(pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if err = windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}
