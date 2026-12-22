# codex-downgrade-watch

Codex 降智检测 v1.6.0 是一个本地代理。它观察已有对话的 HTTP 和 WebSocket 响应，不会自动发题、发送探测请求或向模型注册工具。

## 如何理解提醒

- `x-codex-safety-buffering-enabled` 描述安全缓冲状态。`true` 表示观察到开启，`false` 表示上游明确关闭。两者都不能证明实际运行的模型。字段缺失、值无效、值冲突分别记录。
- 有可比较元数据时，第一次缺失只记入看板。同一账号、上游、模型和协议在 24 小时内连续两轮缺失，插件会在适合显示的文本回复末尾提醒一次。继续缺失不会重复刷屏。重新观察到开启时可收到一次信号恢复提示。
- 上游报告的模型名和请求名不一致时，单独提示核对别名与路由。技术详情依次显示请求模型、响应 JSON 模型和 `OpenAI-Model` 或 `X-OpenAI-Model` 报告的模型。`faster_model` 是备选型号，不能当成实际执行型号。
- 第三方中转只返回配额或剥离元数据时，显示“检测信息不足”。中转返回的字段也可能被改写。同一 API Key 后的多个上游账号无法在客户端区分。官方按量 API（`api.openai.com`）不适用这项检测。
- Codex 0.179.0 选择持续模式 `persistent` 时，实际请求的 `reasoning.effort` 是 `disabled`。这里的 `disabled` 与安全缓冲开关无关。插件保留原始请求参数。上游明确拒绝该值或 `persistent` 时，看板单独提示“推理参数不兼容”，请求失败不累计缺失次数。

单个字段或模型自报名称都不足以验证服务端模型身份。请结合路由、供应商记录和实际任务表现判断。

## 安装和升级

1. 先完全退出 Codex。使用本地构建产物或 [Releases](https://github.com/SongZcode/codex-downgrade-watch/releases) 中对应系统的版本。Windows 双击 `codex-downgrade-watch-windows-amd64.exe`，按回车选择安装或升级。也可在文件所在目录运行以下命令。

   ```powershell
   .\codex-downgrade-watch-windows-amd64.exe install --daemon
   ```

   macOS 和 Linux 使用相应架构的文件。以下以 Apple Silicon 为例。

   ```bash
   chmod +x ./codex-downgrade-watch-darwin-arm64
   ./codex-downgrade-watch-darwin-arm64 install --daemon
   ```

2. 重新打开 Codex。看板右上角显示 `v1.6.0` 即可确认代理版本。v1.5.1 的历史记录会保留在技术详情里，旧判断不参与新版计数。全新安装后，首次观察到信号开启时可以看到一次生效提示。
3. 如果模型提供商或登录路径变更，重新运行安装程序以接入当前默认提供商。多个配置档单独覆盖的路由需要分别核对。在默认提供商上使用官方按量 API 时，指定 `install --daemon --upstream openai-api`。默认官方上游为 ChatGPT。

安装时会备份 `config.toml`，默认只监听本机回环地址。`--autostart` 可选开机自启，`--no-path` 禁止修改用户 PATH。运行 `update` 获取的是 GitHub 已发布版本。

## 日常使用

```bash
codex-downgrade-watch ui                   # 打开本地看板
codex-downgrade-watch status --verbose     # 检查型号、推理参数、元数据帧、信号值和判断依据
codex-downgrade-watch alerts off           # 静音并取消待执行的提醒演练
codex-downgrade-watch alerts on            # 恢复提醒
codex-downgrade-watch retest               # 保留历史，重新开始观察
codex-downgrade-watch simulate downgraded  # 下次普通文本回复演练一次提醒
codex-downgrade-watch doctor               # 核对路由、版本和连通性
codex-downgrade-watch clear                # 清空所有账号观测记录
codex-downgrade-watch uninstall            # 恢复仍由插件管理的路由并移除插件
```

## 检测范围与隐私

- 同一回复中多个元数据帧会逐项合并。缺少目标字段的后续帧不会清空先前的值。看板显示元数据帧数、字段值数量和忽略的无关覆盖次数。
- 跳过 `generate=false` 预热、工具中间步骤、取消、失败、未完成流和辅助模型。可读取到 Codex 回合 ID 时会对其做哈希去重。流式输出的文本增量正常转发，只在收到成功结束事件后处理有限大小的结束帧。结构化响应、纯 JSON、以代码围栏开头的回复不插入提醒。
- 本地记录保留最近 32 个账号、每个账号最多 100 条记录。账号指纹由上游和登录标识生成，Team 账号在可用时还会区分用户。记录包含型号、时间、配额、协议及状态，不保存对话、完整错误正文、原始回合 ID、Token 或 Key。请勿把密钥放入上游 URL。
- 可解析的后续请求和上下文压缩请求会去除历史助手回复尾部的插件提示。对于超出解析上限或不能解码的请求，优先原样转发。

实现依据见 Codex 0.179.0 的 [安全缓冲处理](https://github.com/openai/codex/blob/rust-v0.179.0/codex-rs/codex-api/src/safety_buffering.rs)、[流式模型名称](https://github.com/openai/codex/blob/rust-v0.179.0/codex-rs/codex-api/src/sse/responses.rs) 和 [持续模式参数映射](https://github.com/openai/codex/blob/rust-v0.179.0/codex-rs/protocol/src/openai_models/reasoning_effort.rs)。

## License

MIT
