# codex-downgrade-watch

**零额外 Token 消耗**的 Codex 降智被动检测插件（Zero-Token Passive Downgrade Observer for OpenAI Codex）。

支持 **OpenAI 官方 ChatGPT OAuth 直连** 及 **任意第三方中转 / OpenAI 兼容网关**，同时覆盖 **HTTP SSE** 与 **WebSocket v2（`codex.response.metadata`）** 两种传输协议。

---

## 检测原理

在 OpenAI Codex 协议中：

- 正常账号请求前沿大模型（如 `gpt-6.3-astra`、`gpt-6.2-astra`、`gpt-6-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-sol` 等非 `luna` 型号）时，上游会在 HTTP 响应头或 WebSocket `codex.response.metadata` 帧里返回安全缓冲信号：
  - `x-codex-safety-buffering-enabled: true`
  - `x-codex-safety-buffering-faster-model: gpt-6-luna`
- 而小模型（如 `gpt-6-luna`、`gpt-5.6-luna`）不经过安全缓冲审查层，不会返回这两个字段。
- 当某个账号触发**账号级隐性降智**被静默路由到小模型时，尽管响应 JSON 里的 `response.model` 仍伪装为原模型名（例如 `"gpt-6.3-astra"`），但实际推理落在小模型管线上，上述响应头会**完全消失**。

本插件在本地 `127.0.0.1:18765` 启动轻量透明转发监听器，只旁路读取你**正常对话本身**返回的响应头与 WS 元数据帧，**不发任何额外探测请求，严格 0 Token 消耗**。

---

## 安装与使用

### 1. 编译（或从 Releases 下载预编译二进制）

```bash
go build -trimpath -ldflags "-s -w" -o codex-downgrade-watch ./cmd/codex-downgrade-watch
```

### 2. 一键接入本机 Codex（自动备份 `config.toml`，绝不触碰 `auth.json`）

```bash
# 自动识别当前 Codex 配置的上游（官方直连 / 自定义 model_provider）
./codex-downgrade-watch install

# 或显式指定上游
./codex-downgrade-watch install --upstream official
./codex-downgrade-watch install --upstream https://your-relay.example.com/v1
```

安装完成后重启 Codex，Codex 拉起 `[mcp_servers.codex_downgrade_watch]` 时会自动在同进程内启动 `127.0.0.1:18765` 透明监听代理（多窗口自动复用同一监听端口）。

### 3. 三种零消耗查看方式

1. **浏览器状态面板（彻底 0 消耗）**：访问 `http://127.0.0.1:18765/__downgrade_watch/status`
2. **命令行查看（彻底 0 消耗）**：
   ```bash
   codex-downgrade-watch status
   ```
3. **在 Codex 对话内直接询问**：例如输入“检查一下当前有没有被降智”，会调用内置 MCP 工具 `check_codex_downgrade_status` 直接读取本地观测记录，不发起任何额外上游请求。

### 4. 独立运行代理（不修改 `~/.codex/config.toml`）

```bash
./codex-downgrade-watch proxy --listen 127.0.0.1:18765 --upstream official
```

### 5. 一键卸载还原

```bash
./codex-downgrade-watch uninstall
```

自动恢复 `config.toml` 原 `base_url` / 移除 `openai_base_url` 与 `[mcp_servers.codex_downgrade_watch]`。

---

## 插件目录结构

```text
.codex-plugin/plugin.json        # Codex 原生插件清单
.mcp.json                        # MCP Server 定义
skills/check-downgrade/SKILL.md  # Codex 内置检查技能
cmd/codex-downgrade-watch/       # CLI / MCP / 安装器入口
internal/observer/               # 透明 HTTP SSE + WebSocket 旁路监听器与状态存储
internal/mcp/                    # 零依赖 stdio MCP Server（兼容 NDJSON 与 Content-Length）
```

## License

MIT
