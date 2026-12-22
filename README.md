# codex-downgrade-watch

**纯代码、0 Token 开销的 Codex 降智自动报警插件。**

不带任何 AI 技能（Skill），不向模型暴露任何工具定义（0 Prompt Token 占用），不发任何额外测试请求。

---

## 怎么工作？装完就忘掉它

1. **平时正常时 → 彻底隐身**
   - 正常在 Codex 里写代码、聊天，插件在后台纯代码监听响应头与 WebSocket 元数据，**不修改一个字，完全零打扰**。
2. **一发生降智 → 立刻在 Codex 回复最底部自动报警**
   - 一旦确认当前账号被偷偷切到小模型（前沿模型连续 2 轮缺失 `x-codex-safety-buffering-enabled: true`），插件会在刚刚那条回复最下方直接亮起警报：
     > 🚨 **【降智警报】当前账号已被偷偷切到小模型**（发现于 今天 13:27）。刚才这条回答未命中真实旗舰大模型，建议先换号或停用；过几天随便发一句会自动检测是否恢复。
   - 后续只要还没恢复，每轮末尾会附带一行超短红标 `🔴 仍处于降智状态（已持续 X 分钟 / X 天）`，绝不让人误以为已经恢复。
3. **几天后恢复 → 随便聊一句自动报喜**
   - 过几天正常发一句对话，只要恢复为真实旗舰大模型，回复末尾自动弹出喜报：
     > 🎉 **【已恢复正常】当前账号已恢复为真实旗舰大模型！**（此前降智共持续 3 天 2 小时，现在可以放心正常使用了。）
   - 之后重新恢复完全隐身。

---

## 快速安装（30 秒）

从 [Releases](https://github.com/SongZcode/codex-downgrade-watch/releases) 下载对应系统的单文件（Windows / macOS / Linux），或本地编译：

```bash
go build -trimpath -ldflags "-s -w" -o codex-downgrade-watch ./cmd/codex-downgrade-watch
```

一键接入本机 Codex（自动备份 `config.toml`，绝不触碰 `auth.json`，并注册为 Codex 原生插件）：

```bash
# 自动识别当前 Codex 上游（官方 ChatGPT OAuth 直连 / 自定义中转站）
./codex-downgrade-watch install --daemon --autostart
```

重启 Codex 后即刻生效。

### 端到端演练（立即在 Codex 里看到降智警报效果）

```bash
# 武装一次模拟降智警报（只在下一条 Codex 对话触发一次，触发后自动解除，不污染真实记录）
codex-downgrade-watch simulate downgraded

# 也可演练 3 天未恢复 / 恢复喜报：
codex-downgrade-watch simulate still
codex-downgrade-watch simulate recovered
```

### 可选被动查看命令（彻底 0 Token）

```bash
codex-downgrade-watch status            # 极简人话结果
codex-downgrade-watch status --verbose  # 开发者技术详情
codex-downgrade-watch ui                # 弹出独立网页看板小窗（或直接访问 http://127.0.0.1:18765/__downgrade_watch/status）
codex-downgrade-watch clear             # 切换账号时清空历史
codex-downgrade-watch uninstall         # 一键卸载并完整还原 config.toml
```

---

## 防误报与协议保障

- **区分“中转站未透传头”与“真降智”**：若中转站剥离了全部 `x-codex-*` 协议头或 `codex.response.metadata`，绝不在 Codex 对话里乱报警。
- **不干扰工具调用与辅助模型**：自动忽略 `codex-auto-review`、`gpt-5.6-luna` 等辅助/小模型，绝不往 `function_call` 中间步骤插字。
- **完整协议与压缩兼容**：原生支持 HTTP SSE + WebSocket v2、`zstd`/`br`/`gzip`/`deflate` 压缩、大包零截断、单调递增 `sequence_number`、Windows/macOS 系统代理与 SOCKS5 WebSocket。
- **隐私与安全**：默认仅监听 `127.0.0.1` 回环地址；`state.json` 绝不保存任何对话内容、Prompt、Cookie、Bearer Token 或 API Key。

## License

MIT
