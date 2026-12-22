//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

var (
	kernel32DLL              = syscall.NewLazyDLL("kernel32.dll")
	user32DLL                = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow     = kernel32DLL.NewProc("GetConsoleWindow")
	procGetConsoleProcList   = kernel32DLL.NewProc("GetConsoleProcessList")
	procShowWindow           = user32DLL.NewProc("ShowWindow")
	procSendMessageTimeoutW  = user32DLL.NewProc("SendMessageTimeoutW")
)

const (
	swHide                = 0
	hwndBroadcast         = 0xffff
	wmSettingChange       = 0x001A
	smtoAbortIfHung       = 0x0002
)

// isStandaloneConsole reports whether this process owns its own console window
// (for example, when launched by double-clicking the .exe in Windows Explorer
// or from HKCU\Run) rather than running inside an existing cmd/PowerShell shell.
func isStandaloneConsole() bool {
	var pids [4]uint32
	n, _, _ := procGetConsoleProcList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

// hideOwnConsoleIfStandalone immediately hides the console window created by
// Windows Explorer during HKCU\Run login autostart so no black terminal window
// stays open on the user's desktop.
func hideOwnConsoleIfStandalone() {
	if !isStandaloneConsole() {
		return
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swHide)
	}
}

// ensureUserPath adds binDir to the current user's HKCU\Environment\Path if not
// already present, and broadcasts WM_SETTINGCHANGE so new terminals pick it up.
func ensureUserPath(binDir string) (bool, string) {
	absDir, err := filepath.Abs(binDir)
	if err != nil {
		absDir = binDir
	}
	cleanTarget := strings.TrimRight(strings.ToLower(filepath.Clean(absDir)), `\`)

	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return false, ""
	}
	defer k.Close()

	curVal, valType, err := k.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return false, ""
	}
	if valType != registry.EXPAND_SZ && valType != registry.SZ {
		valType = registry.EXPAND_SZ
	}

	parts := strings.Split(curVal, ";")
	for _, p := range parts {
		norm := strings.TrimRight(strings.ToLower(filepath.Clean(strings.TrimSpace(p))), `\`)
		if norm == cleanTarget {
			return false, "已在用户 PATH 中"
		}
	}

	var kept []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			kept = append(kept, t)
		}
	}
	kept = append(kept, absDir)
	newVal := strings.Join(kept, ";")

	if valType == registry.EXPAND_SZ {
		if err := k.SetExpandStringValue("Path", newVal); err != nil {
			return false, ""
		}
	} else {
		if err := k.SetStringValue("Path", newVal); err != nil {
			return false, ""
		}
	}
	broadcastEnvChange()
	_ = os.Setenv("PATH", os.Getenv("PATH")+";"+absDir)
	return true, "已加入用户 PATH（新开终端可直接运行 codex-downgrade-watch）"
}

// removeUserPath removes binDir from HKCU\Environment\Path during --purge uninstall.
func removeUserPath(binDir string) {
	absDir, err := filepath.Abs(binDir)
	if err != nil {
		absDir = binDir
	}
	cleanTarget := strings.TrimRight(strings.ToLower(filepath.Clean(absDir)), `\`)

	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()

	curVal, valType, err := k.GetStringValue("Path")
	if err != nil {
		return
	}
	var kept []string
	changed := false
	for _, p := range strings.Split(curVal, ";") {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		norm := strings.TrimRight(strings.ToLower(filepath.Clean(trimmed)), `\`)
		if norm == cleanTarget {
			changed = true
			continue
		}
		kept = append(kept, trimmed)
	}
	if !changed {
		return
	}
	newVal := strings.Join(kept, ";")
	if valType == registry.EXPAND_SZ {
		_ = k.SetExpandStringValue("Path", newVal)
	} else {
		_ = k.SetStringValue("Path", newVal)
	}
	broadcastEnvChange()
}

func broadcastEnvChange() {
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(envPtr)),
		smtoAbortIfHung,
		1500,
		uintptr(unsafe.Pointer(&result)),
	)
}
