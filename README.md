<p align="center">
  <img src="resources/FH.iconset/icon_256x256.png" width="112" height="112" alt="Fenghuang app icon">
</p>

<h1 align="center">Fenghuang</h1>

<p align="center"><a href="README.zh-CN.md">简体中文</a></p>

Community desktop client for [fx](https://fx.sh/) — a native [MyGo](https://github.com/egoist/mygo) app that connects to the **fx** agent over ACP. Conversations, tool output and permissions are rendered natively; noninteractive fx commands run behind native forms, and the in-window console runs interactive authentication or a full fx terminal session with optional agent profiles and multiple instances.

Fenghuang is maintained independently of Vercel Labs.

**Platforms:** macOS and Linux. The official fx 0.0.18 macOS binary requires macOS 15 or later.

![Fenghuang workspace with a conversation, session history, and the file tree in the Emerald theme](readme-assets/workspace.png)

<details>
<summary>Changes, Workspace tools, and Console</summary>

### Changes

![Git changes panel showing a file list, an inline diff, and commit controls](readme-assets/changes.png)

### Workspace tools

![Workspace tools showing configured MCP servers and the selected server’s tools](readme-assets/workspace-tools.png)

### Console

![Embedded console showing command output below the conversation](readme-assets/console.png)

</details>

Screenshots show a sample workspace.

## The name

The name **Fenghuang** comes from the first and fourth letters of `fx.sh`, counting only letters. **F** and **H** form **FH**, the initials of *Feng* and *Huang*.

**Emerald Fenghuang** (翠凤凰) draws on the fenghuang of Chinese tradition. Its emerald plumage and rising silhouette express a quick, precise and composed style.

**Swift. Sharp. Soaring.** Swift in everyday interaction, sharp in how it presents tools and decisions, and ready to move from a single conversation to a full project workflow.

## Features

- **Native conversation UI** — streaming Markdown replies, expandable tool results, copy controls, cancellation and in-place model switching
- **ACP sessions and history** — browse and search saved fx sessions, then resume them in a project window; tools and history stay owned by fx
- **Composer** — reference workspace files with `@` and attach images when the connected agent supports them
- **Inline permissions** — requests wait for an explicit choice; operational notices stay outside the conversation
- **Quick Ask** — a native form for `fx ask` (model, effort, access, system prompt, images, resume, provider order, context limits, extra directories)
- **Workspace tools** — native Account, MCP, Folders, Details, Sessions, Launch, Models, Rules, Skills, Slack and GitHub pages
- **Live sessions** — list running fx sessions and their subagents with unique refs; an omitted count is shown as unknown, and entries that cannot be read are reported instead of silently dropped
- **Honest diffs** — timeline diffs mark truncated changes as `partial` and uncompared previews as `preview`, so an exact +/− count is never invented
- **Model and launch controls** — provider order, effort, fast/Ultra, context limits, additional directories and a live model picker
- **Allowlist editor** — add, remove and reset user or workspace fx permission rules in the fx state directory's `settings.json`
- **Files tab** — browse the workspace in the right rail, expand folders in place, open with the default application, or right-click a file to open it in the text editor
- **Changes panel** — live `git status` / `git diff` tree and a quick commit box
- **Everyday shell** — command palette, recent projects, open-folder, restore-last-project, reveal-in-Finder
- **fx management** — install or upgrade fx, run `fx doctor`, open the fx state directory
- **Preferences** — default project folder, theme, terminal font, tray and update behavior
- **System integration** — menu-bar tray, close-to-tray, single instance and `fenghuang://` deep links
- **Themes** — System, Light, Dark, and the icon-inspired Emerald. Preview live in Preferences and save to apply everywhere.

### Working with [fx 0.0.21](https://fx.sh/changelog#v0.0.21)

- **Drafts** save automatically after a short pause. The desktop stores unsent text and image data unencrypted in its local configuration directory under `drafts/`, scoped to the fx profile, project and explicitly resumed session. Sending or clearing a draft removes the saved copy.
- **Conversation** supports inline questions and permission changes during a turn. A custom choice sends `Other` with your clarification in the same turn. If a prompt fails, choose **Edit** or **Retry**. To change providers, choose **Provider**, select a provider, then retry.
- **Session commands** include `/rename` to generate a title, `/rename Title` to set one and `/fork` to branch after the current reply and tool results. Choose **Open fork** to switch. Quick Ask exposes tool arguments, timing and result previews under **Tool calls**.
- **Workspace tools** shows Google AI Ultra usage in **Details** via `/usage`. **Account** accepts a Gateway URL and a private `.key` filename in the active fx profile. **Rules** sets tool placement defaults and **Launch** accepts overrides such as `shell=on_demand`. Keep skills in `.fx/skills` or `.agents/skills` in the project or home directory.
- **Terminal features** use the embedded fx terminal. Submit the prefilled `/theme` to preview themes, then press Enter to save or Esc to cancel. For Gateway aliases, use **Launch → Open fx terminal** and press Ctrl+O to inspect the model answering a request in that terminal.

## Requirements

- Go 1.27.3+
- MyGo v1.0.0-beta.19, pinned in `go.mod`. Check your environment with `go tool mygo doctor`.
- Linux: GTK 4.14 or later for the MyGo runtime
- Optional: an existing [fx](https://fx.sh/docs/getting-started/installation) install, or use the in-app installer

## Development

```bash
go tool mygo dev
```

Open a project directly:

```bash
go tool mygo dev /path/to/project
```

Use another fx binary:

```bash
FX_DESKTOP_FX_PATH=/path/to/fx go tool mygo dev
```

## Build

```bash
go tool mygo build
```

The packaged app and installer land in `outputs/` (gitignored). On macOS the bundle is named `Fenghuang.app`. For a local build without the DMG:

```bash
go tool mygo build -skip-dmg
```

To build distribution packages on macOS, use Python 3 and the system `ar`.

```bash
python3 scripts/package-release.py outputs/package-release
```

Use a new or empty output directory. The script builds the universal DMG, smaller DMGs for Apple silicon and Intel Macs, and Linux installers for amd64 and arm64 with XZ-compressed Debian packages.

## Testing

```bash
go test ./...
```

Tests isolate `HOME` and `PATH` through `internal/testutil`; installer tests use `httptest` and never call GitHub.

## Reliability and limits

- File-tree refreshes are serialized per window and cancelled when the window closes; profile and skill scans are bounded to fixed byte and line limits, cut previews at a valid UTF-8 boundary, and stop when the user refreshes or closes.
- An invalid `FX_HOME` (relative path, filesystem root, home folder, or an existing file) is reported instead of silently used; a folder that does not exist yet is accepted for creation.
- Profile scanning resolves symlinks: links inside the state directory are followed, links that escape it are rejected, and FIFOs or other special files are skipped with a visible note.
- `fx doctor` accepts its exit-1 "findings" report; stdout and stderr stay separate, and truncated command output is an explicit error rather than a silently shortened result.
- Quitting waits for the final usage-stats flush, and repeated quit requests cannot bypass waiting for it.

## Project layout

```text
main.go
internal/app/          application coordination, windows and sessions
internal/app/chrome/   native UI built with MyGo
internal/app/presenter/ presentation adapters
internal/acp/          ACP JSON-RPC client and process lifecycle
internal/conversation/ conversation models and text
internal/history/      saved-session history
internal/management/   fx management operations
internal/workspace/    workspace files, mentions and changes
internal/fxcli/        fx command execution
internal/fxbin/        fx binary install and upgrade
internal/fxhome/       fx state-directory root validation
internal/fxlive/       live-session and subagent JSON
internal/fxprofile/    agent profile and prompt scanning
internal/fxsessions/   saved-session inspection and removal
internal/projects/     recent projects and persistence
internal/prefs/        application preferences
internal/configdir/    platform config paths
internal/sessionstats/ per-conversation usage records
resources/FH.iconset/icon_256x256.png  desktop icon for cross-platform packaging
resources/FH-Dock.icns      macOS bundle icon
```

## Deep link

Use `fenghuang://` for project links after upgrading.

```text
fenghuang://open?path=/Users/you/myproject
```

## License

[MIT](LICENSE) © 2026 Lu Weiqing
