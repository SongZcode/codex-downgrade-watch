# codex-downgrade-watch

**一眼看懂 Codex 有没有降智、降智几天后有没有恢复。**

单文件零运行时依赖（不用装 Python / Node.js / Docker），不发任何额外测试请求，只看你正常对话本身，**彻底 0 额外 Token 消耗**。

---

## 它能帮你做什么？

1. **有没有降智，一眼看懂**：打开网页看板 `http://127.0.0.1:18765/__downgrade_watch/status` 或运行 `codex-downgrade-watch status`，直接用大白话告诉你：
   - ✅ **没有降智，正常使用中**
   - ⚠️ **疑似降智，请再聊 1 句确认**
   - 🚨 **已被降智（偷偷切到小模型了）** — 自动记录**首次降智时间**与**已持续天数**
   - 🎉 **已恢复正常！** — 几天后再测恢复时，自动提示恢复时间与此前降智持续时长
   - ❓ **当前中转站不支持检测** — 自动区分“中转站屏蔽了信号”和“真降智”，不误报
2. **几天后一键复测是否恢复**：点网页上的 **“复测是否恢复”**（或运行 `codex-downgrade-watch retest`），去 Codex 随便发一句对话，页面每 5 秒自动刷新告诉你恢复了没有。
3. **干净无噪音**：默认自动隐藏 `codex-auto-review` / `gpt-5.6-luna` 等辅助/小模型调用，所有协议、响应头、Token 等技术细节全部折叠在底部的“技术详情”抽屉里。

---

## 快速上手（30 秒）

### 1. 下载可执行文件

直接从 [Releases](https://github.com/SongZcode/codex-downgrade-watch/releases) 下载对应系统的单文件（Windows / macOS / Linux），或自行编译：

```bash
go build -trimpath -ldflags "-s -w" -o codex-downgrade-watch ./cmd/codex-downgrade-watch
```

### 2. 一键安装并后台运行（自动备份 `config.toml`，绝不碰 `auth.json`）

```bash
# 自动识别你当前的 Codex 上游（官方 ChatGPT 直连 / 自定义中转站）并启动后台监听
./codex-downgrade-watch install --daemon

# 如果希望电脑开机自动后台运行，加上 --autostart：
./codex-downgrade-watch install --daemon --autostart
```

安装完成后重启 Codex，正常跟 Codex 聊一句话即可开始自动检测。

### 3. 三种可视化查看方式

1. **在 Codex 对话内直接出可视化卡片（MCP App，推荐）**：
   - 在 Codex 的 **插件 → Codex 降智检测** 里直接点 **`我降智了吗？`** 或 **`帮我复测一下有没有恢复`**，对话中会直接渲染交互式绿/红状态卡片（带“复测是否恢复 / 刷新 / 独立窗口 / 换号清空”按钮，自动适配深浅色主题）。
2. **独立桌面小窗口（绝对 0 Token，无浏览器标签栏，每 5 秒自动刷新）**：
   - 直接**双击 `codex-downgrade-watch.exe`**、或在终端运行 `codex-downgrade-watch ui`、或在 Codex 插件页点 **`打开独立可视化窗口`**；也可在浏览器直接访问 `http://127.0.0.1:18765/__downgrade_watch/status`。
3. **命令行（绝对 0 Token）**：
   ```bash
   codex-downgrade-watch status            # 极简人话结果
   codex-downgrade-watch retest            # 几天后复测是否恢复
   codex-downgrade-watch ui                # 弹出独立桌面可视化窗口
   codex-downgrade-watch status --verbose  # 开发者查看完整响应头/协议/Token 详情
   ```

### 4. 一键卸载还原

```bash
codex-downgrade-watch uninstall
```

自动停止后台进程、移除开机自启、完整还原 `config.toml` 原地址并清理插件技能文件。

---

<details>
<summary>技术原理与高级命令（给开发者看）</summary>

### 检测原理
在 OpenAI ChatGPT OAuth Codex 协议（HTTP SSE & WebSocket v2）中，正常账号调用前沿大模型（如 `gpt-6.3-astra`、`gpt-6.2-sol` 等）时，上游会返回 `x-codex-safety-buffering-enabled: true`（WS 为 `codex.response.metadata` 帧）；账号级隐性降智后响应 JSON 仍伪装为原模型名，但该信号消失。本工具在本地 `127.0.0.1:18765` 透明转发并被动观察该信号，原生支持 `zstd`/`br`/`gzip`/`deflate` 压缩、大包流式嗅探、Windows/macOS 系统代理与 SOCKS5 WebSocket、多窗口自动故障转移。

### 常用高级命令
```bash
codex-downgrade-watch daemon start|stop|status   # 管理独立后台代理
codex-downgrade-watch proxy --upstream official  # 仅前台临时运行（不改 config.toml）
codex-downgrade-watch clear                      # 换号时彻底清空全部历史
codex-downgrade-watch status --json              # 导出原始 JSON
```

### 隐私与安全
- 默认仅监听 `127.0.0.1` 回环地址，控制面校验 `Host` 与 `Origin`。
- 本地 `state.json` 不保存对话正文、Prompt、Cookie、Bearer Token 或 API Key。

</details>

## License

MIT
