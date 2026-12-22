---
name: check-downgrade
description: 当用户问“我降智了吗”“有没有被切到小模型”“我的号恢复了吗”“帮我复测一下”“打开可视化面板/窗口”时启用。直接在 Codex 内渲染可视化卡片或弹出独立窗口，零额外探测消耗。
---

# Codex 降智检测（check-downgrade）

通过 MCP 工具 `codex_downgrade_watch` 直接读取本地检测结果并在 Codex 对话内渲染可视化卡片（或弹出独立桌面小窗），不发起任何额外上游探测请求。

## 回复原则（务必极简、说人话！）

1. 根据用户意图调用对应工具：
   - 问有没有降智 / 查看状态 → 调用 `check_codex_downgrade_status`
   - 要求复测是否恢复 → 调用 `start_codex_recovery_retest`
   - 要求打开可视化窗口 / 面板 → 调用 `open_codex_downgrade_dashboard`
2. **只用 2~3 句大白话直接回答两件事**：
   - **现在降智了没有**：正常 / 疑似降智（再聊 1 句确认）/ 已确认降智 / 当前中转站不支持检测 / 还没有检测记录。
   - **持续与恢复情况**：如果曾经降智，直接告诉用户已经持续了多久、现在有没有恢复（有 `recovered_at` 就报喜）；如果 `mixed_pool_warning` 非空，顺手提醒一句中转号池里可能混有降智号。
3. **除非用户主动追问技术原理或明细**，否则**不要**输出 `x-codex-safety-buffering-enabled`、`faster-model`、`reasoning_tokens`、`codex-auto-review`、`websocket` 等晦涩参数。
4. **不要**自行向模型发起额外探测请求。
