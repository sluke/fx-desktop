<p align="center">
  <img src="resources/FH.iconset/icon_256x256.png" width="112" height="112" alt="翠凤凰应用图标">
</p>

<h1 align="center">翠凤凰</h1>

<p align="center"><a href="README.md">English</a> · 简体中文</p>

面向 [fx](https://fx.sh/) 的社区桌面客户端。它使用 [MyGo](https://github.com/egoist/mygo) 构建原生界面，通过 ACP 连接 **fx** agent。对话、工具输出和权限请求均在原生界面中呈现；非交互式 fx 命令通过原生表单运行，窗口内控制台用于交互式认证，也可启动完整的 fx 终端会话，支持 Agent Profile 与多实例。

翠凤凰由社区维护，独立于 Vercel Labs。

**支持平台：**macOS 和 Linux。官方 fx 0.0.18 macOS 二进制要求 macOS 15 或更高版本。

![翠羽主题下的翠凤凰工作区，包含对话、会话历史和文件树](readme-assets/workspace.png)

<details>
<summary>变更面板、工作区工具和内置终端</summary>

### 变更面板

![Git 变更面板中的文件列表、行级差异和提交控件](readme-assets/changes.png)

### 工作区工具

![工作区工具中的 MCP 服务器列表及所选服务器的工具详情](readme-assets/workspace-tools.png)

### 内置终端

![对话下方的内置终端显示命令输出](readme-assets/console.png)

</details>

截图使用示例工作区。

## 名称由来

**Fenghuang** 源自 `fx.sh` 的第一个和第四个字母。略过圆点，取 **F** 和 **H**，分别对应 *Feng*（凤）和 *Huang*（凰），合为简称 **FH**。

**翠凤凰**的英文品牌名是 **Emerald Fenghuang**。「翠」取自图标的青绿色羽翼，凤凰取自中国传统意象。展翼上扬的姿态呼应产品追求的轻快、精准与从容。

**Swift. Sharp. Soaring.** 日常操作轻快，工具与决策清晰，从单轮对话延展到完整的项目工作流。

## 功能

- **原生对话**：流式 Markdown 回复、可展开的工具结果、复制、取消和对话中切换模型。
- **ACP 会话与历史**：浏览、搜索 fx 保存的会话，并在项目窗口中恢复；工具和历史记录由 fx 管理。
- **输入区**：使用 `@` 引用工作区文件；连接的 agent 支持图片时可添加图片附件。
- **内联权限请求**：等待用户明确选择；操作提示显示在对话之外。
- **Quick Ask**：通过原生表单使用 `fx ask`，支持模型、推理强度、访问权限、系统提示词、图片、恢复会话、供应商顺序、上下文限制和额外目录。
- **工作区工具**：原生 Account、MCP、Folders、Details、Sessions、Launch、Models、Rules、Skills、Slack 和 GitHub 页面。
- **实时会话**：列出正在运行的 fx 会话及其子代理，并使用唯一引用；fx 未提供计数时如实显示未知，无法读取的条目会被报告，而不是静默丢弃。
- **可信的 diff**：时间线对被截断的变更标注 `partial`，对未做比较的预览标注 `preview`，不会凭空给出精确的 +/− 计数。
- **模型与启动设置**：供应商顺序、推理强度、Fast／Ultra、上下文限制、额外目录和模型选择器。
- **允许规则编辑器**：添加、删除或重置 fx 状态目录下 `settings.json` 中的用户或工作区权限规则。
- **文件标签页**：在右侧栏浏览工作区、展开文件夹、使用默认应用打开文件，或右键在文本编辑器中打开。
- **变更面板**：实时查看 `git status` 和 `git diff`，并快速提交。
- **常用操作**：命令面板、最近项目、打开文件夹、恢复上次项目和在 Finder 中显示。
- **fx 管理**：安装或升级 fx、运行 `fx doctor`、打开 fx 状态目录。
- **偏好设置**：默认项目目录、主题、终端字体、托盘和更新行为。
- **系统集成**：菜单栏托盘、关闭到托盘、单实例和 `fenghuang://` 深层链接。
- **主题**：跟随系统、浅色、深色，以及取自图标配色的翠羽（Emerald）。在偏好设置中实时预览，保存后全局应用。

### 使用 [fx 0.0.21](https://fx.sh/changelog#v0.0.21)

- **草稿**在停止输入片刻后自动保存。桌面端将未发送的文字和图片以未加密形式保存在本机配置目录的 `drafts/` 下，按 fx 配置、项目和显式恢复的会话区分。发送或清空草稿后会删除本地副本。
- **对话**支持在运行中回答问题和切换权限。选择自定义答案时，桌面端会在同一轮提交 `Other` 和补充文字。发送失败后可选 **Edit** 编辑或 **Retry** 重试。要换供应商，先点 **Provider** 选择，再重试。
- **会话命令**支持用 `/rename` 自动生成标题，用 `/rename 标题` 手动命名。运行中输入 `/fork`，分支会包含本轮回复和工具结果。点击 **Open fork** 切换到分支。Quick Ask 的 **Tool calls** 可查看参数、时间和结果预览。
- **工作区工具**中，输入 `/usage` 可打开 **Details** 查看 Google AI Ultra 用量。**Account** 可配置 Gateway 地址和当前 fx 配置目录中的私有 `.key` 文件名。**Rules** 设置工具加载方式，**Launch** 可用 `shell=on_demand` 等参数单次覆盖。技能请放在项目或用户主目录的 `.fx/skills` 或 `.agents/skills` 下。
- **内置终端**中，提交预填的 `/theme` 即可预览主题，按 Enter 保存或 Esc 取消。使用 Gateway 别名时，可从 **Launch → Open fx terminal** 打开终端，按 Ctrl+O 查看该终端请求实际使用的模型。

## 环境要求

- Go 1.27.3 或更高版本。
- MyGo v1.0.0-beta.16，已在 `go.mod` 中固定；可运行 `go tool mygo doctor` 检查环境。
- Linux 运行 MyGo 需要 GTK 4.14 或更高版本。
- 可选：预先[安装 fx](https://fx.sh/docs/getting-started/installation)，也可使用应用内安装器。

## 开发

```bash
go tool mygo dev
```

直接打开项目：

```bash
go tool mygo dev /path/to/project
```

使用指定的 fx 可执行文件：

```bash
FX_DESKTOP_FX_PATH=/path/to/fx go tool mygo dev
```

## 构建

```bash
go tool mygo build
```

打包后的应用和安装程序位于 `outputs/`（不纳入 Git）。macOS 应用名为 `Fenghuang.app`。本地构建时如不需要 DMG：

```bash
go tool mygo build -skip-dmg
```

在 macOS 上构建分发包需要 Python 3 和系统的 `ar`。

```bash
python3 scripts/package-release.py outputs/package-release
```

输出目录须为空或尚未创建。脚本生成通用 DMG、体积更小的 Apple 芯片和 Intel 专用 DMG，以及 amd64 和 arm64 的 Linux 安装包。其中 DEB 使用 XZ 压缩。

## 测试

```bash
go test ./...
```

测试通过 `internal/testutil` 隔离 `HOME` 和 `PATH`；安装器测试使用 `httptest`，不会访问 GitHub。

## 可靠性与边界

- 文件树刷新按窗口串行，并在关窗时取消；Profile 与 Skills 扫描有固定的字节/行数上限，预览按完整 UTF-8 边界截断，刷新或关闭时立即停止。
- 无效的 `FX_HOME`（相对路径、文件系统根、家目录或已存在的文件）会明确报错，而不是被静默使用；尚不存在的目录会被接受，供首次创建。
- Profile 扫描会解析符号链接：状态目录内部的链接照常读取，逃逸到外部的链接被拒绝，FIFO 等特殊文件被跳过并给出可见提示。
- `fx doctor` 接受其以退出码 1 表示“存在检查项”的报告；stdout 与 stderr 保持分离，命令输出被截断时明确报错，而不是静默缩短结果。
- 退出时会等待最后一次用量统计写入；重复的退出请求不能跳过这段等待。

## 项目结构

```text
main.go                 程序入口
internal/app/           应用协调、窗口和会话
internal/app/chrome/    使用 MyGo 构建的原生界面
internal/app/presenter/ 界面展示适配
internal/acp/           ACP JSON-RPC 客户端及进程生命周期
internal/conversation/  对话模型和文本处理
internal/history/       已保存会话的历史记录
internal/management/    fx 管理操作
internal/workspace/     工作区文件、引用和变更
internal/fxcli/         fx 命令执行
internal/fxbin/         fx 可执行文件的安装和升级
internal/fxhome/        fx 状态目录根校验
internal/fxlive/        实时会话与子代理 JSON
internal/fxprofile/     agent profile 与提示词扫描
internal/fxsessions/    已保存会话的查看和删除
internal/projects/      最近项目及持久化
internal/prefs/         应用偏好设置
internal/configdir/     各平台配置目录
internal/sessionstats/  每个会话的用量记录
resources/FH.iconset/icon_256x256.png  跨平台桌面图标
resources/FH-Dock.icns      macOS 应用包图标
```

## 深层链接

升级后请使用 `fenghuang://` 打开项目链接。

```text
fenghuang://open?path=/Users/you/myproject
```

## 许可证

[MIT](LICENSE) © 2026 Lu Weiqing
