package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"codex-downgrade-watch/internal/observer"
)

func daemonPIDPath(codexHome string) string {
	return filepath.Join(watchDir(codexHome), "proxy.pid")
}

func daemonLogPath(codexHome string) string {
	return filepath.Join(watchDir(codexHome), "proxy.log")
}

func runDaemon(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: codex-downgrade-watch daemon <start|stop|status> [--codex-home ~/.codex]")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("daemon "+action, flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	_ = fs.Parse(args[1:])

	switch action {
	case "start":
		return startDaemon(*codexHome)
	case "stop":
		return stopDaemon(*codexHome)
	case "status":
		return statusDaemon(*codexHome)
	default:
		return fmt.Errorf("unknown daemon action %q (expected start|stop|status)", action)
	}
}

func startDaemon(codexHome string) error {
	cfg := loadWatchConfig(codexHome)
	if h, ok := readProxyHealth(cfg.ListenAddr); ok {
		if !h.matches(cfg) {
			return fmt.Errorf("本地代理仍在使用其他版本或上游，请退出旧版 Codex 后重新安装")
		}
		fmt.Printf("旁路代理已在运行: http://%s -> %s\n", cfg.ListenAddr, cfg.UpstreamURL)
		return nil
	}
	binPath, err := resolveDaemonBinary(codexHome)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(watchDir(codexHome), 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(daemonLogPath(codexHome), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}
	defer logFile.Close()

	cmdArgs := []string{"proxy", "--codex-home", codexHome}
	if cfg.AllowRemote {
		cmdArgs = append(cmdArgs, "--allow-remote")
	}
	cmd := exec.Command(binPath, cmdArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureDetachedCmd(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start background proxy: %w", err)
	}
	pid := cmd.Process.Pid
	_ = os.WriteFile(daemonPIDPath(codexHome), []byte(strconv.Itoa(pid)), 0o600)
	_ = cmd.Process.Release()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if h, ok := readProxyHealth(cfg.ListenAddr); ok && strings.TrimRight(h.Upstream, "/") == strings.TrimRight(cfg.UpstreamURL, "/") && h.PID == pid {
			fmt.Printf("后台常驻代理已启动 (PID %d): http://%s -> %s\n", pid, cfg.ListenAddr, cfg.UpstreamURL)
			fmt.Printf("状态面板: http://%s%sstatus\n", cfg.ListenAddr, observer.ControlPrefix)
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("后台代理启动超时，请检查日志: %s", daemonLogPath(codexHome))
}

func stopDaemon(codexHome string) error {
	pidPath := daemonPIDPath(codexHome)
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("未发现由 daemon 管理的后台代理进程。")
			return nil
		}
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		_ = os.Remove(pidPath)
		return nil
	}
	cfg := loadWatchConfig(codexHome)
	h, ok := readProxyHealth(cfg.ListenAddr)
	if !ok {
		return fmt.Errorf("无法核实代理身份，已保留进程和 PID 记录")
	}
	if h.PID != 0 && h.PID != pid {
		return fmt.Errorf("代理 PID 已变更，未结束其他进程")
	}
	image, err := daemonImage(pid)
	dst := installedBinPath(codexHome)
	image = strings.TrimSuffix(image, " (deleted)")
	if err != nil || !(samePath(image, dst) || samePath(image, dst+".old")) {
		return fmt.Errorf("PID %d 不属于此目录的代理，未结束进程", pid)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer proc.Release()
	if err = proc.Kill(); err != nil {
		return err
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if !proxyAlreadyAlive(cfg.ListenAddr) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = os.Remove(pidPath)
	fmt.Printf("已停止后台代理进程 (PID %d)。\n", pid)
	return nil
}

func statusDaemon(codexHome string) error {
	cfg := loadWatchConfig(codexHome)
	alive := proxyAlreadyAlive(cfg.ListenAddr)
	pidStr := "未记录（可能由 Codex MCP 内嵌托管）"
	if raw, err := os.ReadFile(daemonPIDPath(codexHome)); err == nil {
		if p := strings.TrimSpace(string(raw)); p != "" {
			pidStr = p
		}
	}
	fmt.Printf("代理状态: %v\n", alive)
	fmt.Printf("监听地址: http://%s -> %s\n", cfg.ListenAddr, cfg.UpstreamURL)
	fmt.Printf("PID 记录: %s\n", pidStr)
	fmt.Printf("日志文件: %s\n", daemonLogPath(codexHome))
	return nil
}

func resolveDaemonBinary(codexHome string) (string, error) {
	installed := installedBinPath(codexHome)
	if st, err := os.Stat(installed); err == nil && !st.IsDir() {
		return installed, nil
	}
	return os.Executable()
}
