package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"codex-downgrade-watch/internal/observer"
)

func localClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// When the service is offline, claim its port while editing the checkpoint.
// Never retry an ambiguous POST by writing stale state over a live proxy.
func changeObserver(cfg watchConfig, action string, offline func(*observer.StateStore) observer.StateSnapshot) (observer.StateSnapshot, error) {
	var snap observer.StateSnapshot
	if !observer.IsLoopbackListenAddr(cfg.ListenAddr) {
		return snap, errors.New("管理操作仅支持本机回环地址")
	}
	h, alive := readProxyHealth(cfg.ListenAddr)
	if alive {
		if !h.matches(cfg) {
			return snap, errors.New("运行中的代理版本或上游与本机配置不一致，请先重启对应代理")
		}
		sep := "?"
		if strings.Contains(action, "?") {
			sep = "&"
		}
		resp, err := localClient(5*time.Second).Post("http://"+cfg.ListenAddr+observer.ControlPrefix+action+sep+"view=dashboard", "application/json", nil)
		if err != nil {
			return snap, fmt.Errorf("未收到本地代理确认，请用 status 核实结果: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return snap, fmt.Errorf("本地代理未确认操作 (HTTP %d)", resp.StatusCode)
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&snap); err != nil || snap.AppVersion != appVersion {
			return snap, errors.New("未能读取代理确认，请用 status 核实结果")
		}
	} else {
		ln, err := net.Listen("tcp", cfg.ListenAddr)
		if err != nil {
			return snap, errors.New("代理端口正在使用但无法核实身份，未改动本地历史")
		}
		defer ln.Close()
		store, err := observer.NewStateStore(cfg.StatePath, cfg.ListenAddr, cfg.UpstreamURL)
		if err != nil {
			return snap, err
		}
		defer store.Close()
		snap = offline(store)
	}
	if snap.StorageIssue != "" {
		return snap, errors.New(snap.StorageIssue)
	}
	return snap, nil
}

func loadLocalStatus(cfg watchConfig) (*observer.StateSnapshot, bool, error) {
	if observer.IsLoopbackListenAddr(cfg.ListenAddr) {
		client := localClient(3 * time.Second)
		resp, err := client.Get("http://" + cfg.ListenAddr + observer.ControlPrefix + "status?format=json")
		if err == nil {
			defer resp.Body.Close()
			var snap observer.StateSnapshot
			if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&snap) == nil &&
				snap.Version > 0 && snap.OverallVerdict != "" && strings.TrimRight(snap.UpstreamURL, "/") == strings.TrimRight(cfg.UpstreamURL, "/") {
				return &snap, true, nil
			}
		}
	}
	snap, err := observer.LoadSnapshot(cfg.StatePath)
	return snap, false, err
}

func printPolicy(snap *observer.StateSnapshot) {
	switch {
	case snap.InlineAlertsDisabled:
		fmt.Println("对话内提醒已静音，仍会记录信号。")
	case snap.ChangesOnly:
		fmt.Println("已选择仅首次提醒。正常时不打扰。")
	default:
		fmt.Println("降智期间，每条回复末尾都会显示「⚠️ 已检测到降智」。正常时不提醒。")
	}
}
