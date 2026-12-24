package main

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"codex-downgrade-watch/internal/observer"
)

const githubRepoSlug = "SongZcode/codex-downgrade-watch"

func expectedReleaseAssetName(goos, goarch string) string {
	name := fmt.Sprintf("codex-downgrade-watch-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

func compareSemver(a, b string) int {
	parse := func(v string) [3]int {
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		if idx := strings.IndexAny(v, "-+"); idx >= 0 {
			v = v[:idx]
		}
		parts := strings.Split(v, ".")
		var nums [3]int
		for i := 0; i < 3 && i < len(parts); i++ {
			n, _ := strconv.Atoi(parts[i])
			nums[i] = n
		}
		return nums
	}
	pa, pb := parse(a), parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

// resolveLatestReleaseTag resolves the latest GitHub Release tag via the
// web redirect endpoint (`github.com/<repo>/releases/latest`), completely
// avoiding `api.github.com` 60 req/hr rate limits on shared VPN exit IPs.
func resolveLatestReleaseTag(client *http.Client) (tag, releaseURL string, err error) {
	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	latestURL := "https://github.com/" + githubRepoSlug + "/releases/latest"
	req, err := http.NewRequest(http.MethodHead, latestURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "codex-downgrade-watch/"+appVersion)
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return "", "", err
	}
	_ = resp.Body.Close()

	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" && resp.StatusCode >= 200 && resp.StatusCode < 400 && resp.Request != nil && resp.Request.URL != nil {
		loc = resp.Request.URL.String()
	}
	const marker = "/releases/tag/"
	idx := strings.Index(loc, marker)
	if idx < 0 {
		return "", "", fmt.Errorf("无法解析最新版本重定向地址 (HTTP %d, Location=%q)", resp.StatusCode, loc)
	}
	tag = strings.TrimSpace(loc[idx+len(marker):])
	if q := strings.IndexAny(tag, "?#/"); q >= 0 {
		tag = tag[:q]
	}
	if tag == "" {
		return "", "", fmt.Errorf("解析到的最新版本号为空")
	}
	if strings.HasPrefix(loc, "/") {
		loc = "https://github.com" + loc
	}
	return tag, loc, nil
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	codexHome := fs.String("codex-home", defaultCodexHome(), "Codex home directory")
	checkOnly := fs.Bool("check", false, "Only check whether a newer release is available")
	force := fs.Bool("force", false, "Re-download and reinstall even if version matches")
	_ = fs.Parse(args)

	fmt.Printf("正在检查最新版本（当前 v%s, %s/%s）...\n", appVersion, runtime.GOOS, runtime.GOARCH)
	transport := &http.Transport{
		Proxy:               observer.ResolveProxyFunc(),
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport}

	latest, htmlURL, err := resolveLatestReleaseTag(client)
	if err != nil {
		return fmt.Errorf("检查更新失败（请确认网络可访问 GitHub）: %w", err)
	}

	cmp := compareSemver(appVersion, latest)
	if cmp >= 0 && !*force {
		fmt.Printf("✅ 当前已是最新版本 (v%s)。\n", appVersion)
		return nil
	}
	fmt.Printf("发现新版本: v%s -> %s (%s)\n", appVersion, latest, htmlURL)
	if *checkOnly {
		fmt.Println("运行 `codex-downgrade-watch update` 即可一键升级。")
		return nil
	}

	wantAsset := expectedReleaseAssetName(runtime.GOOS, runtime.GOARCH)
	baseDownload := fmt.Sprintf("https://github.com/%s/releases/download/%s", githubRepoSlug, latest)
	binURL := baseDownload + "/" + wantAsset
	sumsURL := baseDownload + "/SHA256SUMS.txt"

	// Download SHA256SUMS.txt first for mandatory integrity verification (fail-closed).
	var expectedHash string
	sResp, sErr := client.Get(sumsURL)
	if sErr != nil {
		return fmt.Errorf("无法获取 SHA256SUMS.txt 进行完整性校验（已中止升级）: %w", sErr)
	}
	if sResp.StatusCode != http.StatusOK {
		_ = sResp.Body.Close()
		return fmt.Errorf("SHA256SUMS.txt 返回 HTTP %d（Release 资产可能仍在构建中，已中止升级）", sResp.StatusCode)
	}
	rawSums, readErr := io.ReadAll(io.LimitReader(sResp.Body, 128*1024))
	_ = sResp.Body.Close()
	if readErr != nil {
		return fmt.Errorf("读取 SHA256SUMS.txt 失败（已中止升级）: %w", readErr)
	}
	for _, line := range strings.Split(string(rawSums), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == wantAsset {
			expectedHash = strings.ToLower(fields[0])
			break
		}
	}
	if expectedHash == "" {
		return fmt.Errorf("SHA256SUMS.txt 未包含 %s 的校验值（已中止升级）", wantAsset)
	}

	fmt.Printf("正在下载 %s ...\n", wantAsset)
	dlClient := &http.Client{Timeout: 120 * time.Second, Transport: transport}
	bResp, err := dlClient.Get(binURL)
	if err != nil {
		return fmt.Errorf("下载失败: %w", err)
	}
	defer bResp.Body.Close()
	if bResp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载资产 %s 返回 HTTP %d（Release 资产可能仍在构建中，请稍候 1 分钟重试）", wantAsset, bResp.StatusCode)
	}

	tmpDir, err := os.MkdirTemp("", "cdw-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmpBin := filepath.Join(tmpDir, wantAsset)
	f, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, hasher), bResp.Body); err != nil {
		_ = f.Close()
		return fmt.Errorf("保存下载文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}

	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if expectedHash != "" && !strings.EqualFold(gotHash, expectedHash) {
		return fmt.Errorf("SHA256 校验失败（预期 %s，实际 %s），已中止升级", expectedHash, gotHash)
	}
	if expectedHash != "" {
		fmt.Printf("SHA256 校验通过 (%s...)\n", gotHash[:12])
	}

	home := *codexHome
	dstBin := installedBinPath(home)
	cfg := loadWatchConfig(home)
	wasRunning := proxyAlreadyAlive(cfg.ListenAddr)

	if err := os.MkdirAll(filepath.Dir(dstBin), 0o700); err != nil {
		return err
	}
	if err := copyFile(tmpBin, dstBin); err != nil {
		return fmt.Errorf("替换可执行文件失败: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dstBin, 0o755)
	}

	// Refresh plugin manifest & cache cleanly with the newly installed version.
	newVer := strings.TrimPrefix(latest, "v")
	if _, err := installNativeCodexPluginWithVersion(home, dstBin, newVer); err != nil {
		fmt.Fprintf(os.Stderr, "[警告] 刷新原生插件清单失败: %v\n", err)
	}

	if wasRunning {
		if stopErr := stopDaemon(home); stopErr != nil {
			fmt.Fprintf(os.Stderr, "[提示] 当前代理由 Codex 托管或无法自动停止 (%v)，请完全退出并重启 Codex 即可切换到 %s。\n", stopErr, latest)
		} else {
			time.Sleep(300 * time.Millisecond)
			if err := startDaemon(home); err != nil {
				fmt.Fprintf(os.Stderr, "[提示] 自动重启后台代理失败（可手动运行 `codex-downgrade-watch daemon start`）: %v\n", err)
			}
		}
	}

	fmt.Printf("✅ 已升级至 %s！重启 Codex 后新版本插件立即生效。\n", latest)
	return nil
}
