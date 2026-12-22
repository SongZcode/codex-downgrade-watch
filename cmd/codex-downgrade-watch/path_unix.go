//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
)

func isStandaloneConsole() bool {
	return false
}

func hideOwnConsoleIfStandalone() {}

// ensureUserPath creates a convenient symlink in ~/.local/bin (which is on PATH
// on most modern Linux/macOS setups) without modifying user shell rc files.
func ensureUserPath(binDir string) (bool, string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false, ""
	}
	src := filepath.Join(binDir, "codex-downgrade-watch")
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		return false, ""
	}
	linkPath := filepath.Join(localBin, "codex-downgrade-watch")
	if cur, err := os.Readlink(linkPath); err == nil && cur == src {
		return false, "已链接到 " + linkPath
	}
	_ = os.Remove(linkPath)
	if err := os.Symlink(src, linkPath); err != nil {
		return false, ""
	}
	inPath := false
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.Clean(p) == filepath.Clean(localBin) {
			inPath = true
			break
		}
	}
	if inPath {
		return true, "已软链到 " + linkPath + "（可直接运行 codex-downgrade-watch）"
	}
	return true, "已软链到 " + linkPath + "（可将 ~/.local/bin 加入 PATH）"
}

func removeUserPath(binDir string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	src := filepath.Join(binDir, "codex-downgrade-watch")
	linkPath := filepath.Join(home, ".local", "bin", "codex-downgrade-watch")
	if cur, err := os.Readlink(linkPath); err == nil && strings.EqualFold(filepath.Clean(cur), filepath.Clean(src)) {
		_ = os.Remove(linkPath)
	}
}
