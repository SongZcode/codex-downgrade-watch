---
name: check-downgrade
description: 当用户询问当前 Codex 是否被降智、是否被静默路由到小模型、或想查看最近对话的 x-codex-safety-buffering-enabled 响应头记录时启用。零额外模型调用、零 Token 消耗。
---

# Codex 零消耗降智检测（check-downgrade）

本技能通过 `codex_downgrade_watch` MCP 工具读取本地透明旁路监听器被动采集的真实对话响应头与 WebSocket `codex.response.metadata` 元数据，**不发送任何额外上游请求，零 Token 消耗**。

## 执行步骤

1. 直接调用 MCP 工具 `check_codex_downgrade_status`（如需明细可再调用 `get_codex_recent_turns`）。
2. 根据返回结果用简洁中文向用户汇报：
   - **总体结论**：`正常`（前沿大模型）/ `疑似降智`（连续缺失 1 次）/ `已确认降智`（前沿模型连续缺失 ≥ 2 次 `x-codex-safety-buffering-enabled: true`）/ `暂无观测记录`（提示尚未有经旁路代理的前沿模型对话，先正常发一轮消息即可自动观测）。
   - **关键依据**：展示最近几轮的请求模型、响应声明模型、协议（HTTP SSE / WebSocket）、是否返回 `x-codex-safety-buffering-enabled: true`、`faster-model`、推理 Token 数与时间。
   - **说明原理**：前沿大模型（如 `gpt-6.3-astra`、`gpt-6.2-sol`、`gpt-6-astra` 等非 `luna` 型号）在正常账号上会返回 `x-codex-safety-buffering-enabled: true`；若账号被静默路由到小模型，该响应头会消失，但响应体 `model` 字段仍伪装为原模型名。
3. **不要**自行向模型发起额外探测对话或消耗额外 Token。
