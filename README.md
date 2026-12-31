# Codex 降智检测

照常使用 Codex。降智期间，每条回复末尾都会出现这一行。

> ⚠️ **已检测到降智**

恢复后的第一条正常回复末尾只提醒一次。

> ✅ **已恢复正常**

之后只要状态正常，就不再提醒。检测复用已有对话，不额外调用模型。

## 安装或升级

**Windows** 用户下载 [v1.7.5 双击升级包](https://github.com/SongZcode/codex-downgrade-watch/releases/download/v1.7.5/Codex-Downgrade-Watch-v1.7.5-Windows-x64.zip)。完全退出 Codex，解压后双击 EXE，按回车安装，再打开 Codex。从旧版升级请按下方说明启用自动跟随。

**macOS 和 Linux** 用户在 [发布页](https://github.com/SongZcode/codex-downgrade-watch/releases/latest) 选择对应系统和架构。以 Apple Silicon 为例。

```sh
chmod +x ./codex-downgrade-watch-darwin-arm64
./codex-downgrade-watch-darwin-arm64 install --daemon
```

安装后不自动弹窗。需要查看时，再次双击同版本程序或运行 `codex-downgrade-watch ui`。小窗直接显示「已检测到降智」或「状态正常」，并标明检测时间。点右上角铃铛可以关闭或开启对话提醒。

Windows 上使用独立小窗，按显示器缩放比例排版。重复打开会回到同一个窗口。没有可用的 WebView2 运行时时，会改用浏览器。

## 官方登录和中转站

**ChatGPT 官方登录**使用你当前的登录账号。插件将 Codex 的 Responses 请求经本机回环地址转发到 OpenAI，不需要复制登录令牌。请求和回复会经过本机插件。请勿将监听地址暴露到局域网或互联网。官方按量 API 不适用此检测。

**使用中转站**时，在 Codex 中配置好兼容 Responses 的提供商，再运行安装程序即可。默认安装会在本机为官方线路和已配置的 Responses 提供商分别分配路径，保留各自的上游地址。切换默认提供商后，检测结果会等新线路的首个有效回复。重新打开对话即可使用新线路。

例如，选择了 `gpt-5.4`，中转站却返回 `gpt-5.4-mini`，插件会在回复下方显示「已检测到降智」。

从旧版本升级，请下载新版并重新运行安装，或在命令行升级后再运行 `codex-downgrade-watch install --upstream auto --daemon` 开启自动跟随。显式指定 `--upstream URL` 会固定上游。外部配置工具若移除插件注册，需要重新安装。使用 `codex-downgrade-watch doctor` 可在本机检查配置，无需请求模型。卸载请运行 `codex-downgrade-watch uninstall`。

<details>
<summary>更多选项与排查</summary>

默认在降智期间逐条提醒。也可选择只在首次降智时提醒。两种模式都会在恢复正常时提醒一次。首次使用时状态正常、切到另一个正常账号或正常线路，都不会触发恢复提醒。原来关闭提醒的用户升级后仍保持静音。

```sh
codex-downgrade-watch status                # 查看结果
codex-downgrade-watch alerts all            # 降智期间逐条提醒，默认
codex-downgrade-watch alerts changes        # 降智和恢复各提醒一次
codex-downgrade-watch alerts off            # 关闭对话提醒
codex-downgrade-watch alerts on             # 恢复上次设置
codex-downgrade-watch retest                # 等待下一轮重新计数，保留历史
codex-downgrade-watch simulate downgraded   # 在下一条适合的回复里预览一次
codex-downgrade-watch simulate off          # 取消预览
codex-downgrade-watch doctor                # 本机自检，不联系上游
codex-downgrade-watch status --verbose      # 排查兼容性
codex-downgrade-watch clear                 # 清除所有账号的本机记录
```

安装程序会备份 `config.toml`。双击安装默认只监听本机，启动后台检测，并注册本地 Codex 插件。`--autostart` 可选登录自启，`--no-path` 禁止修改用户 PATH。本机中转须使用不同于插件的端口。自动模式会把提供商名称和原地址写入本机配置，方便恢复。多个配置档单独覆盖的路由需要分别核对。

</details>

<details>
<summary>检测依据与隐私</summary>

- 只观察已有的 Codex Responses 对话。同一账号、上游路径、请求模型和协议在相邻两轮间隔不超过 24 小时且存在可比较元数据时，连续两轮缺少 `x-codex-safety-buffering-enabled` 即从第二轮开始逐条提醒。单次缺失、明确关闭、值冲突、无效数据或没有可核对的元数据均不会单独触发提醒。
- 如果上游报告了较低的 GPT 版本或明确的轻量型号，当轮即提醒，此后每次返回较低型号都会提醒。同版本后缀差异、日期快照和不明别名不触发这类提醒。插件按中转站返回的型号与字段判定。共用同一个中转密钥的账号按一组统计。
- 合并同一回复的多帧信息，跳过预热、工具中间步骤、取消、失败和辅助模型。有回合 ID 时按哈希去重。流式对话在成功结束后追加提醒。非流式 Responses 也支持普通文本回复。代码块的提醒放在结束标记之后。结构化输出、纯 JSON、未闭合的代码块或无法安全追加提醒的回复保持原样。若此时恢复正常，提醒顺延到同一检测窗口内下一条可追加文字的正常回复。检测结果仍可在小窗查看。
- 本机测试的 Codex CLI 0.180.0-alpha.5.1 在选择 `persistent` 时发送 `reasoning.effort=disabled`。插件保留该参数，上游拒绝参数不算降智。
- 本地保存每个账号最近 100 条记录，最多 32 个账号。`state.json` 和 `state.json.turns` 只记录诊断所需的时间、型号、配额、协议、处理状态及不可逆标识等信息。插件不记录对话正文、原始登录令牌、完整错误正文或原始回合 ID。请勿把密钥写入上游地址。
- 正常转发时会移除历史助手消息末尾的插件提醒，并保留用户自己引用的文字。超过解析上限或无法解码的请求优先原样转发。

</details>

<details>
<summary>开发与性能验证</summary>

```sh
go test -race ./...
go vet ./...
GOMAXPROCS=4 go test -run '^$' -bench . -benchtime=450ms -benchmem -count 5 ./internal/observer
```

对比旧版时，将本版两个 `*benchmark_test.go` 驱动复制到 v1.6.1 的 `internal/observer` 目录，使用同一 Go 版本和参数。Windows 本机五次中位数，两个 HTTP 回环连接、请求解析与历史落盘一起计时。2048 段连续输出约从 70.0 ms 降到 2.9 ms，单段约从 3.30 ms 降到 0.69 ms。结果只表示本机代理测试，不包含外网和模型生成耗时。

</details>

MIT License
