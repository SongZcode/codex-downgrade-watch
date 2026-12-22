---
name: check-downgrade
description: 当用户询问当前 Codex 是否被降智、是否被静默路由到小模型、或想查看最近对话的 x-codex-safety-buffering-enabled 响应头记录时启用。零额外探测请求。
---

# Codex 零消耗降智检测（check-downgrade）

本技能通过 `codex_downgrade_watch` MCP 工具读取本地透明旁路监听器被动采集的真实对话响应头与 WebSocket `codex.response.metadata` 元数据，**不发起任何额外上游探测请求**。

## 执行步骤

1. 直接调用 MCP 工具 `check_codex_downgrade_status`（如需明细可再调用 `get_codex_recent_turns`）。
2. 根据返回结果用简洁中文向用户汇报：
   - **总体结论**：
     - `normal`：正常（真实旗舰大模型）
     - `suspect`：疑似降智（连续缺失 1/2 次，建议再观察 1 轮）
     - `downgraded`：已确认降智（前沿模型在 24h 内连续缺失 ≥ 2 次 `x-codex-safety-buffering-enabled: true`）
     - `unverified_relay`：中转站未透传 `x-codex-*` 响应头或 WS `codex.response.metadata` 帧，**不能直接判定为降智**，提醒用户确认中转站是否放行该响应头
     - `unsupported_endpoint`：当前上游为 `api.openai.com`（按量付费 API Key 接口），不走 ChatGPT OAuth 安全缓冲机制，不适用该信号
     - `no_data`：暂无经旁路代理的前沿模型记录，先正常发一轮对话即可自动观测
   - **附加告警**：若返回了非空的 `mixed_pool_warning`（多号轮询池混有降智号）或 `stale: true`（最近观测已超过 24 小时），必须明确提示用户。
   - **关键依据**：展示最近几轮的请求模型、响应声明模型、协议（HTTP SSE / WebSocket）、是否返回 `x-codex-safety-buffering-enabled: true`、`faster-model`、推理 Token 数与时间。
3. **不要**自行向模型发起额外探测对话或消耗额外 Token。
