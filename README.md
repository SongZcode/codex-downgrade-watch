# Codex 降智检测

照常使用 Codex。发现可疑变化时，插件会在回复末尾提醒一次。

> ⚠️ **疑似降智** · 已连续两轮检测到异常。

正常、恢复或信息不足时，对话保持原样。无需打开面板，也不会自动发题。**“疑似”表示有异常迹象，不能证明服务端实际更换了模型。**

## 安装或升级

**Windows** 用户下载 [v1.7.0 双击升级包](https://github.com/SongZcode/codex-downgrade-watch/releases/download/v1.7.0/Codex-Downgrade-Watch-v1.7.0-Windows-x64.zip)。完全退出 Codex，解压后双击 EXE，按回车安装，再打开 Codex。已经安装的用户也可以在终端运行 `codex-downgrade-watch update`。

**macOS 和 Linux** 用户在 [发布页](https://github.com/SongZcode/codex-downgrade-watch/releases/latest) 选择对应系统和架构。以 Apple Silicon 为例。

```sh
chmod +x ./codex-downgrade-watch-darwin-arm64
./codex-downgrade-watch-darwin-arm64 install --daemon
```

安装后不自动弹窗。需要查看时，再次双击同版本程序或运行 `codex-downgrade-watch ui`。小窗只给出「暂未发现降智」「疑似降智」「暂时无法判断」三种结果。点右上角铃铛可以关闭或开启对话提醒。

切换提供商或登录路径后，重新运行安装向导。默认接入当前提供商。官方按量 API 暂不支持此项检测。卸载请运行 `codex-downgrade-watch uninstall`。

<details>
<summary>更多选项与排查</summary>

默认只在发现异常时提醒一次。同一异常持续期间不会重复。选择持续提醒后，插件会显示异常持续时间，并在恢复时通知一次。

```sh
codex-downgrade-watch status                # 查看结果
codex-downgrade-watch alerts changes        # 仅异常，默认
codex-downgrade-watch alerts all            # 持续提醒
codex-downgrade-watch alerts off            # 关闭对话提醒
codex-downgrade-watch alerts on             # 恢复上次设置
codex-downgrade-watch retest                # 等待下一轮重新计数，保留历史
codex-downgrade-watch simulate downgraded   # 在下一条适合的回复里预览一次
codex-downgrade-watch simulate off          # 取消预览
codex-downgrade-watch doctor                # 本机自检，不联系上游
codex-downgrade-watch status --verbose      # 排查兼容性
codex-downgrade-watch clear                 # 清除所有账号的本机记录
```

安装程序会备份 `config.toml`。双击安装默认只监听本机，启动后台检测，并注册本地 Codex 插件。`--autostart` 可选登录自启，`--no-path` 禁止修改用户 PATH。自定义提供商可以指定 `--upstream`。本机中转须明确指定不同于插件的端口。多个配置档单独覆盖的路由需要分别核对。

</details>

<details>
<summary>检测依据与隐私</summary>

- 只观察已有的 Codex Responses 对话。同一账号、上游路径、请求模型和协议在相邻两轮间隔不超过 24 小时且存在可比较元数据时，连续两轮缺少 `x-codex-safety-buffering-enabled` 才会提醒。单次缺失、明确关闭、值冲突、无效数据或没有可核对的元数据均不会单独触发提醒。
- 如果上游报告了较低的 GPT 版本或明确的轻量型号，可以单独触发一次提醒。同版本后缀差异、日期快照和不明别名不触发这类提醒。字段可能被过滤，型号可能是别名，检测不能验证实际模型身份或推理能力。同一中转密钥后面的不同账号无法由客户端可靠区分。
- 合并同一回复的多帧信息，跳过预热、工具中间步骤、取消、失败和辅助模型。有回合 ID 时按哈希去重。流式对话仅在成功结束后处理有限大小的末尾事件。结构化输出、纯 JSON、代码围栏或无法安全修改的回复保持原样。检测结果仍可在小窗查看。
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
