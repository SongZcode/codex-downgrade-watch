package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

const (
	pluginMarketplaceName = "codex-downgrade-watch"
	pluginName            = "codex-downgrade-watch"
	pluginFullID          = pluginName + "@" + pluginMarketplaceName
)

const pluginLogoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" width="64" height="64">
  <rect width="64" height="64" rx="14" fill="#059669"/>
  <path d="M32 11L15 18.5V31.5C15 42.4 22.3 51.8 32 54.5C41.7 51.8 49 42.4 49 31.5V18.5L32 11Z" fill="#ecfdf5"/>
  <path d="M24 33L29.5 38.5L41 26.5" fill="none" stroke="#059669" stroke-width="4.5" stroke-linecap="round" stroke-linejoin="round"/>
</svg>
`

// installNativeCodexPlugin creates both the local Codex marketplace directory
// and the pre-populated plugin cache entry so the plugin appears natively in
// Codex Desktop's "Plugins / 插件" tab with pure-code auto-alerting (NO skill,
// NO LLM tools, 0 prompt token overhead).
func installNativeCodexPlugin(codexHome, binPath string) (string, error) {
	return installNativeCodexPluginWithVersion(codexHome, binPath, appVersion)
}

func installNativeCodexPluginWithVersion(codexHome, binPath, ver string) (string, error) {
	if ver == "" {
		ver = appVersion
	}
	absHome, err := filepath.Abs(codexHome)
	if err != nil {
		absHome = codexHome
	}
	absBin, err := filepath.Abs(binPath)
	if err != nil {
		absBin = binPath
	}

	mpRoot := filepath.Join(watchDir(absHome), "marketplace")
	_ = os.RemoveAll(mpRoot)
	mpJSONDir := filepath.Join(mpRoot, ".agents", "plugins")
	if err := os.MkdirAll(mpJSONDir, 0o700); err != nil {
		return "", err
	}
	marketplaceManifest := map[string]any{
		"name": pluginMarketplaceName,
		"interface": map[string]any{
			"displayName": "Codex 降智检测",
		},
		"plugins": []map[string]any{
			{
				"name": pluginName,
				"source": map[string]any{
					"source": "local",
					"path":   "./plugins/" + pluginName,
				},
				"policy": map[string]any{
					"installation":   "AVAILABLE",
					"authentication": "ON_INSTALL",
				},
				"category": "Developer Tools",
			},
		},
	}
	mpBytes, err := json.MarshalIndent(marketplaceManifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(mpJSONDir, "marketplace.json"), append(mpBytes, '\n'), 0o600); err != nil {
		return "", err
	}

	mpPluginDir := filepath.Join(mpRoot, "plugins", pluginName)
	if err := writePluginBundle(mpPluginDir, absBin, absHome, ver); err != nil {
		return "", err
	}

	// Materialize into ~/.codex/plugins/cache/<marketplace>/<plugin>/<version>/
	cacheParent := filepath.Join(absHome, "plugins", "cache", pluginMarketplaceName, pluginName)
	_ = os.RemoveAll(cacheParent)
	cacheDir := filepath.Join(cacheParent, ver)
	if err := writePluginBundle(cacheDir, absBin, absHome, ver); err != nil {
		return "", err
	}

	return mpRoot, nil
}

func writePluginBundle(rootDir, absBin, absHome, ver string) error {
	for _, sub := range []string{
		filepath.Join(rootDir, ".codex-plugin"),
		filepath.Join(rootDir, "assets"),
	} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return err
		}
	}

	pluginManifest := map[string]any{
		"name":        pluginName,
		"version":     ver,
		"description": "纯代码零消耗被动检测 Codex 降智：平时完全隐身，一降智自动在回复末尾亮警报，恢复自动报喜。",
		"author": map[string]any{
			"name": "SongZcode",
			"url":  "https://github.com/SongZcode",
		},
		"homepage":   "https://github.com/SongZcode/codex-downgrade-watch",
		"repository": "https://github.com/SongZcode/codex-downgrade-watch",
		"license":    "MIT",
		"keywords":   []string{"codex", "downgrade", "monitor", "zero-cost"},
		"mcpServers": "./.mcp.json",
		"interface": map[string]any{
			"logo":             "./assets/logo.svg",
			"logoDark":         "./assets/logo.svg",
			"displayName":      "Codex 降智检测",
			"shortDescription": "纯代码自动报警：平时隐身，降智/恢复自动在回复底部提醒（0 消耗）",
			"longDescription":  "纯代码本地旁路监听，不带任何 AI 技能或模型工具定义，零提示词开销、零额外测试请求。正常时彻底隐身；一旦检测到账号被偷偷切到小模型，立即在 Codex 回复最底部自动亮起降智警报；几天后恢复正常时自动报喜。如需临时静音可在看板一键关闭提醒；卸载请运行 codex-downgrade-watch uninstall 自动还原直连。",
			"developerName":    "SongZcode",
			"category":         "Developer Tools",
			"capabilities":     []string{"Read"},
			"websiteURL":       "https://github.com/SongZcode/codex-downgrade-watch",
			"brandColor":       "#059669",
			"screenshots":      []string{},
		},
	}
	pjBytes, err := json.MarshalIndent(pluginManifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rootDir, ".codex-plugin", "plugin.json"), append(pjBytes, '\n'), 0o600); err != nil {
		return err
	}

	mcpManifest := map[string]any{
		"mcpServers": map[string]any{
			"codex_downgrade_watch": map[string]any{
				"command":             absBin,
				"args":                []string{"mcp", "--codex-home", absHome},
				"enabled":             true,
				"startup_timeout_sec": 15,
				"tool_timeout_sec":    30,
			},
		},
	}
	mcpBytes, err := json.MarshalIndent(mcpManifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), append(mcpBytes, '\n'), 0o600); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(rootDir, "assets", "logo.svg"), []byte(pluginLogoSVG), 0o600)
}

func removeNativeCodexPlugin(codexHome string) {
	_ = os.RemoveAll(filepath.Join(watchDir(codexHome), "marketplace"))
	_ = os.RemoveAll(filepath.Join(codexHome, "plugins", "cache", pluginMarketplaceName))
}
