package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

const embeddedSkillMarkdown = `---
name: check-downgrade
description: 当用户问“我降智了吗”“有没有被切到小模型”“我的号恢复了吗”“帮我复测一下”时启用。直接给大白话结论，零额外探测消耗。
---

# Codex 降智检测（check-downgrade）

通过 MCP 工具 ` + "`codex_downgrade_watch`" + ` 直接读取本地检测结果，不发任何额外测试请求。

## 回复原则（务必极简、说人话！）
1. 若用户说“打开可视化界面 / 独立窗口 / 面板”，调用 ` + "`open_codex_downgrade_dashboard`" + ` 弹出独立桌面小窗；若用户问是否降智，调用 ` + "`check_codex_downgrade_status`" + `（Codex 会同时渲染内嵌可视化卡片）；若用户要求复测是否恢复，调用 ` + "`start_codex_recovery_retest`" + `。
2. **只用 2~3 句大白话直接回答两件事**：
   - **现在降智了没有**：正常 / 疑似降智（再聊 1 句确认）/ 已确认降智 / 中转站不支持检测 / 暂无记录。
   - **持续与恢复情况**：如果降智过，告诉用户持续了多久、有没有恢复（有 ` + "`recovered_at`" + ` 就直接报喜）；如果 ` + "`mixed_pool_warning`" + ` 非空，顺手提醒一句“中转号池里可能混有降智号”。
3. **除非用户主动追问技术原理**，否则**不要**堆砌 ` + "`x-codex-safety-buffering-enabled`" + `、` + "`faster-model`" + `、` + "`reasoning_tokens`" + `、` + "`codex-auto-review`" + `、` + "`websocket`" + ` 等技术参数。
4. **不要**自行向模型发起额外探测请求。
`

// installNativeCodexPlugin creates both the local Codex marketplace directory
// and the pre-populated plugin cache entry so the plugin appears natively in
// Codex Desktop's "Plugins / 插件" tab and loads its skill + MCP automatically.
func installNativeCodexPlugin(codexHome, binPath string) (string, error) {
	absHome, err := filepath.Abs(codexHome)
	if err != nil {
		absHome = codexHome
	}
	absBin, err := filepath.Abs(binPath)
	if err != nil {
		absBin = binPath
	}

	mpRoot := filepath.Join(watchDir(absHome), "marketplace")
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
	if err := writePluginBundle(mpPluginDir, absBin, absHome); err != nil {
		return "", err
	}

	// Materialize into ~/.codex/plugins/cache/<marketplace>/<plugin>/<version>/
	cacheParent := filepath.Join(absHome, "plugins", "cache", pluginMarketplaceName, pluginName)
	_ = os.RemoveAll(cacheParent)
	cacheDir := filepath.Join(cacheParent, appVersion)
	if err := writePluginBundle(cacheDir, absBin, absHome); err != nil {
		return "", err
	}

	return mpRoot, nil
}

func writePluginBundle(rootDir, absBin, absHome string) error {
	for _, sub := range []string{
		filepath.Join(rootDir, ".codex-plugin"),
		filepath.Join(rootDir, "assets"),
		filepath.Join(rootDir, "skills", "check-downgrade"),
	} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return err
		}
	}

	pluginManifest := map[string]any{
		"name":        pluginName,
		"version":     appVersion,
		"description": "零额外消耗检测 Codex 有没有降智，几天后一键复测是否恢复。",
		"author": map[string]any{
			"name": "SongZcode",
			"url":  "https://github.com/SongZcode",
		},
		"homepage":   "https://github.com/SongZcode/codex-downgrade-watch",
		"repository": "https://github.com/SongZcode/codex-downgrade-watch",
		"license":    "MIT",
		"keywords":   []string{"codex", "downgrade", "monitor", "zero-cost"},
		"skills":     "./skills/",
		"mcpServers": "./.mcp.json",
		"interface": map[string]any{
			"logo":             "./assets/logo.svg",
			"logoDark":         "./assets/logo.svg",
			"displayName":      "Codex 降智检测",
			"shortDescription": "一眼看懂有没有降智、几天后是否恢复（0 额外消耗）",
			"longDescription":  "在本地 127.0.0.1 透明旁路监听正常对话，不发任何额外测试请求。用大白话告诉你现在有没有被偷偷切到小模型、已持续几天、几天后复测有没有恢复。",
			"developerName":    "SongZcode",
			"category":         "Developer Tools",
			"capabilities":     []string{"Read"},
			"websiteURL":       "https://github.com/SongZcode/codex-downgrade-watch",
			"brandColor":       "#059669",
			"defaultPrompt": []string{
				"我降智了吗？",
				"帮我复测一下有没有恢复",
				"打开独立可视化窗口",
			},
			"screenshots": []string{},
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

	if err := os.WriteFile(filepath.Join(rootDir, "assets", "logo.svg"), []byte(pluginLogoSVG), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rootDir, "skills", "check-downgrade", "SKILL.md"), []byte(strings.TrimSpace(embeddedSkillMarkdown)+"\n"), 0o600); err != nil {
		return err
	}
	return nil
}

func removeNativeCodexPlugin(codexHome string) {
	_ = os.RemoveAll(filepath.Join(watchDir(codexHome), "marketplace"))
	_ = os.RemoveAll(filepath.Join(codexHome, "plugins", "cache", pluginMarketplaceName))
}
