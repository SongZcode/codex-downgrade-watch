# codex-downgrade-watch

**单文件零运行时依赖**、**零额外探测请求**的 OpenAI Codex 降智被动检测插件（Zero-Extra-Probe Passive Downgrade Observer for OpenAI Codex）。

支持 **OpenAI 官方 ChatGPT OAuth 直连** 及 **透传 `x-codex-*` 响应头的第三方中转网关**，同时覆盖 **HTTP SSE**（含 `zstd` / `br` / `gzip` / `deflate` 压缩与超长流式响应）与 **WebSocket v2（`codex.response.metadata` / `response.metadata`）** 两种传输协议。

---

## 检测原理

在 OpenAI ChatGPT OAuth Codex 协议中：

- 正常账号请求前沿大模型（如 `gpt-6.3-astra`、`gpt-6.2-astra`、`gpt-6-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-sol` 等非 `luna`/`mini`/`fast` 型号）时，上游会在 HTTP 响应头或 WebSocket `codex.response.metadata` 帧中返回安全缓冲信号：
  - `x-codex-safety-buffering-enabled: true`
  - `x-codex-safety-buffering-faster-model: gpt-6-luna`
- 而小模型（如 `gpt-6-luna`、`gpt-5.6-luna`）不经过安全缓冲审查层，不会返回这两个字段。
- 当某个账号触发**账号级隐性降智**被静默路由到小模型时，尽管响应 JSON 里的 `response.model` 仍伪装为原模型名（例如 `"gpt-6.3-astra"`），但实际推理落在小模型管线上，上述信号会**完全消失**。

本工具在本地回环地址 `127.0.0.1:18765` 启动轻量透明转发监听器，仅旁路读取你**正常对话本身**返回的响应头与 WS 元数据帧，**不发任何额外探测请求**。

### 核心防误报与稳定性保障（v1.1+）

- **区分“中转站未透传头”与“真正降智”**：如果第三方中转站默认剥离了全部 `x-codex-*` 响应头（或 WS 不发 `codex.response.metadata`），插件会明确报告 `unverified_relay` 而非误报降智；针对 `api.openai.com`（按量付费 API Key 接口）则提示 `unsupported_endpoint`。
- **多号轮询池混合告警 + 24h TTL**：单号偶发 1 次仅标 `suspect`（24h 内连续缺失 2 次才标 `downgraded`）；若近期同时出现正常与缺失信号，自动输出 `mixed_pool_warning` 提醒号池可能混入降智号。
- **多窗口自动接管 + 后台常驻守护**：多窗口关闭主窗口时，其他窗口的 MCP 实例会在 ~2 秒内自动接管监听端口；也支持 `daemon start` / `install --autostart` 彻底脱离窗口生命周期。
- **完整协议与压缩兼容**：原生支持 Codex 的 `zstd`/`gzip` 压缩请求体、`br`/`zstd`/`gzip`/`deflate` 压缩响应体、超 64MB 请求零截断、超 2MB 流式 SSE 零丢 Token 统计，以及 Windows 注册表 + macOS `scutil --proxy` + SOCKS5 WebSocket 自动代理。
- **单文件零运行时依赖**：Go 静态编译单文件，开箱即用，无需 Python / Node.js / Docker。

---

## 安装与使用

### 1. 下载或源码编译

直接从 [Releases](https://github.com/SongZcode/codex-downgrade-watch/releases) 下载对应平台二进制，或本地编译：

```bash
go build -trimpath -ldflags "-s -w" -o codex-downgrade-watch ./cmd/codex-downgrade-watch
```

### 2. 一键接入本机 Codex（自动备份 `config.toml`，绝不触碰 `auth.json`）

```bash
# 自动识别当前 Codex 配置的上游（官方直连 / 自定义 model_provider，完整保留原路径前缀）
./codex-downgrade-watch install

# 推荐：同时启动后台常驻代理（或加 --autostart 注册用户级开机自启，彻底避免窗口切换/codex exec 断连）
./codex-downgrade-watch install --daemon
./codex-downgrade-watch install --daemon --autostart

# 显式指定上游
./codex-downgrade-watch install --upstream official
./codex-downgrade-watch install --upstream https://your-relay.example.com/api/v1
```

### 3. 三种查看方式与 Token 消耗说明

1. **浏览器状态面板（绝对 0 Token 消耗）**：访问 `http://127.0.0.1:18765/__downgrade_watch/status`
2. **命令行查看（绝对 0 Token 消耗）**：
   ```bash
   codex-downgrade-watch status
   ```
3. **在 Codex 对话内询问（0 额外探测请求）**：输入“检查一下当前有没有被降智”，会调用内置 MCP 工具 `check_codex_downgrade_status` 直接读取本地监听状态（注：不发任何额外测试请求，仅你这句提问与工具返回值本身计入当前对话上下文）。

### 4. 后台守护管理 & 独立运行代理

```bash
# 管理后台常驻代理（脱离 Codex 窗口生命周期）
codex-downgrade-watch daemon start
codex-downgrade-watch daemon status
codex-downgrade-watch daemon stop

# 或前台独立运行（不修改 ~/.codex/config.toml）
codex-downgrade-watch proxy --listen 127.0.0.1:18765 --upstream official
```

### 5. 一键卸载还原

```bash
codex-downgrade-watch uninstall
```

自动停止后台守护、移除开机自启项、还原 `config.toml` 原 `base_url` / `openai_base_url`，并清理 `[mcp_servers.codex_downgrade_watch]` 与技能目录。

---

## 插件目录结构

```text
.codex-plugin/plugin.json        # Codex 原生插件清单（含 skills 与 mcpServers）
.mcp.json                        # MCP Server 定义
skills/check-downgrade/SKILL.md  # Codex 内置检查技能
cmd/codex-downgrade-watch/       # CLI / TOML 安全编辑器 / 后台守护 / 安装器
internal/observer/               # 透明 HTTP SSE + WebSocket 旁路监听、压缩流式解析、跨平台系统代理
internal/mcp/                    # 零运行时依赖 stdio MCP Server（兼容 NDJSON 与 Content-Length）
```

## 隐私与安全说明

- 默认仅绑定 `127.0.0.1` 回环地址（拒绝非回环监听，除非显式传 `--allow-remote`）。
- 本地控制面校验 `Host` 与 `Origin`，防止网页 DNS Rebinding 与跨站清除。
- 本地状态文件 `state.json` **绝不记录**对话正文、Prompt、Cookie、Bearer Token 或 API Key，仅保留时间戳、模型名、协议、响应头布尔状态与 Token 计数。

## License

MIT
