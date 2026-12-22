# codex-downgrade-watch

**纯代码、0 Token 开销的 Codex 降智自动报警插件。**

不带任何 AI 技能（Skill），不向模型暴露任何工具定义（0 Prompt Token 占用），不发任何额外测试请求；历史警报文本会在下一轮转发前自动剥离，上游模型永远看不到，真正做到零上下文污染。

---

## 怎么工作？装完就忘掉它

1. **刚装完发第一句话 → 轻柔报到一次**
   - 全新安装后，第一次在 Codex 正常对话命中真实旗舰模型时，末尾提示一次 `🛡️ Codex 降智检测已生效`，让你立刻安心确认已经跑通；之后正常时**彻底隐身，不改一个字**。
2. **一发生降智 → 立刻在 Codex 回复最底部自动报警**
   - 一旦确认当前账号被偷偷切到小模型（前沿模型连续 2 轮缺失 `x-codex-safety-buffering-enabled: true`），插件在回复末尾直接亮起警报：
     > 🚨 **【降智警报】当前账号已被偷偷切到小模型**（发现于 今天 13:27）。刚才这条回答未命中真实旗舰大模型，建议先换号或停用；过几天随便发一句会自动检测是否恢复。
   - 后续只要还没恢复，每轮最终回复末尾附带一行超短红标 `🔴 仍处于降智状态（已持续 X 分钟 / X 天）`（自动跳过多步编程工具调用的中间过程提示，不刷屏）。
3. **换号不串台，几天后切回老号 → 随便聊一句自动报喜**
   - 自动按账号单向哈希指纹隔离状态（不存任何明文 Token/Key）：换新号不会误报“已恢复”，几天后切回原号复测自动接续计时；恢复真实旗舰模型时自动弹出喜报：
     > 🎉 **【已恢复正常】当前账号已恢复为真实旗舰大模型！**（此前降智共持续 3 天 2 小时，现在可以放心正常使用了。）
   - 之后重新恢复完全隐身。

---

## 快速安装（30 秒）

### 方式一：一行命令自动安装（最推荐，自动校验 SHA256 + 加入 PATH）

**Windows（PowerShell）：**
```powershell
irm https://raw.githubusercontent.com/SongZcode/codex-downgrade-watch/main/scripts/install.ps1 | iex
```

**macOS / Linux（自动处理 macOS Gatekeeper 权限）：**
```bash
curl -fsSL https://raw.githubusercontent.com/SongZcode/codex-downgrade-watch/main/scripts/install.sh | sh
```

### 方式二：直接下载单文件（Windows 支持双击向导安装）

从 [Releases](https://github.com/SongZcode/codex-downgrade-watch/releases) 下载对应系统的单文件：
- **Windows**：下载 `codex-downgrade-watch-windows-amd64.exe` 后**直接双击运行**，按回车即可完成一键安装并自动打开状态看板（安装后再次双击即为打开看板）。
- **macOS**：下载 `darwin-arm64`（M 系列芯片）或 `darwin-amd64`（Intel）后运行：
  ```bash
  chmod +x ./codex-downgrade-watch-darwin-arm64
  xattr -dr com.apple.quarantine ./codex-downgrade-watch-darwin-arm64
  ./codex-downgrade-watch-darwin-arm64 install --daemon
  ```
- **Linux**：下载 `linux-amd64` 或 `linux-arm64`，`chmod +x` 后运行 `./codex-downgrade-watch-* install --daemon`。

> **关于开机自启与杀软提示**：默认安装随 Codex 原生插件自动启停，**不写任何开机注册表**，更加轻量安全；如果希望脱离 Codex 窗口长期后台常驻，安装时可追加 `--autostart`（Windows 采用无黑框后台静默拉起）。所有发布包均由 GitHub Actions 公开自动编译并附带 `SHA256SUMS.txt` 可验真。

重启 Codex 后即刻生效。

---

## 常用命令（全部 0 Token）

安装完成后已自动配置命令行快捷路径（新开终端可直接运行）：

```bash
codex-downgrade-watch ui                 # 打开独立可视化状态看板（支持暗黑模式、试看警报、一键静音、查看 5h/7d 配额）
codex-downgrade-watch status             # 极简人话结论（加 --verbose 看技术详情）
codex-downgrade-watch alerts off|on      # 临时静音 / 恢复对话内提醒（后台仍保持静默检测）
codex-downgrade-watch doctor             # 一键自检排障（查路由、代理、上游连通性、日志）
codex-downgrade-watch update             # 一键检查、校验 SHA256 并升级到最新版
codex-downgrade-watch simulate downgraded # 在下一条 Codex 对话演练一次降智警报（自动解除，不污染真实记录）
codex-downgrade-watch clear              # 手动清空本地观测记录
codex-downgrade-watch uninstall          # 一键还原 config.toml 直连并卸载插件（加 --purge 彻底清理数据与 PATH）
```

---

## 防误报与协议保障

- **零上下文污染**：上行转发时自动剥离历史回复中由本插件插入的警报尾标，上游模型完全看不到，既不占后续 Token，也不会被小模型复读模仿。
- **区分“中转站未透传”与“真降智”**：若第三方中转站剥离了全部 `x-codex-*` 协议头，绝不误报降智，而是温和提示一次“当前中转站未透传检测信号”，避免虚假安全感；遇到多号混池中转站单轮命中降智号时，给出轻提示。
- **自动学习未来新模型**：不局限于硬编码型号列表，只要任意新旗舰模型正常返回过 `x-codex-safety-buffering-enabled: true`，自动记入旗舰模型白名单，面向未来免升级。
- **不干扰工具调用与辅助模型**：自动忽略 `codex-auto-review`、`gpt-5.6-luna` 等辅助/小模型，绝不往 `function_call` 中间步骤插字；端口 18765 若被其他程序占用会自动避让。
- **完整协议与压缩兼容**：原生支持 HTTP SSE + WebSocket v2、`zstd`/`br`/`gzip`/`deflate` 压缩、大包零截断、单调递增 `sequence_number`、Windows/macOS 系统代理与 SOCKS5 WebSocket。
- **隐私与安全**：默认仅监听 `127.0.0.1` 回环地址；绝不触碰 `auth.json`；`state.json` 仅存单向哈希账号指纹与统计状态，绝不保存任何对话内容、Prompt、Cookie、Bearer Token 或 API Key。

## License

MIT
