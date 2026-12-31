package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"codex-downgrade-watch/internal/observer"
)

const (
	pluginMarketplaceName = "codex-downgrade-watch"
	pluginName            = "codex-downgrade-watch"
	pluginFullID          = pluginName + "@" + pluginMarketplaceName
)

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
		"description": "降智时每条 Codex 回复都提醒，恢复正常后只提醒一次。",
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
			"shortDescription": "降智逐条提醒，恢复只提醒一次",
			"longDescription":  "照常使用 Codex。降智时，每条回复末尾都会显示「⚠️ 已检测到降智」。恢复后的第一条回复显示「✅ 已恢复正常」，之后保持安静。不额外调用模型。",
			"developerName":    "SongZcode",
			"category":         "Developer Tools",
			"capabilities":     []string{"Read"},
			"websiteURL":       "https://github.com/SongZcode/codex-downgrade-watch",
			"brandColor":       "#087c68",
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

	return os.WriteFile(filepath.Join(rootDir, "assets", "logo.svg"), []byte(observer.DashboardIcon), 0o600)
}

func removeNativeCodexPlugin(codexHome string) {
	_ = os.RemoveAll(filepath.Join(watchDir(codexHome), "marketplace"))
	_ = os.RemoveAll(filepath.Join(codexHome, "plugins", "cache", pluginMarketplaceName))
}
