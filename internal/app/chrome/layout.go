package chrome

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/brand"
	"fx-desktop/internal/prefs"
	"fx-desktop/internal/workspace"
)

// projectAgentCommands is where the palette's "Project & agent" group ends
// and its "View" group begins. It is a constant rather than a magic index
// because the command table is sliced by it.
const projectAgentCommands = 23

// Change is one modified path in the rail's changes section (and, later, the
// review drawer).
type Change = workspace.Change

// SavedSession is one conversation fx saved for the workspace, read from
// `fx sessions --json`. Resuming uses the owning project's window.
type SavedSession struct {
	ID     string
	Title  string
	When   string
	Turns  int
	Active bool
	// Workspace is the conversation's own directory from fx. The rail's
	// resume routes through it, so a conversation saved in another project
	// opens in that project's window instead of this one's.
	Workspace string
}

// Agent is the live state of the embedded fx process. Everything shown here
// comes from fx itself — `fx status --json`, `fx permissions --json` and
// `fx usage --json`. A zero field hides its stat rather than showing a guess.
type Agent struct {
	Status       string // Running, Exited, Attention
	Model        string // fx status: model
	Permission   string // fx permissions: mode (ask, auto, full-access)
	Tokens       string // this conversation's input+output tokens, compacted
	Spend        string // fx usage: spend
	Elapsed      string // session uptime
	Branch       string // git branch
	ContextUsed  int
	ContextTotal int
}

// SessionBar is the context strip above the terminal: which project, which
// branch, how many live windows.
type SessionBar struct {
	Name    string
	Branch  string
	Count   int
	Running bool
}

// Step is one row of a setup checklist.
type Step struct {
	Title string
	Note  string
	State string // "", "done", "active" or "failed"
}

// ShellState is the per-window UI state of the shell.
type ShellState struct {
	History          HistoryState
	HistoryCollapsed bool
	Tools            ManagementState
	SidebarOpen      bool
	SidebarWidth     float32
	PaletteOpen      bool
	paletteOpen      *ui.Signal[bool]
	redraw           *ui.Signal[uint64]
	PaletteQuery     string
	// PaletteHighlight is the row the arrows are on, as an index into the
	// rows the query leaves; -1 is none, which is where a palette that has
	// just opened starts. PaletteScrolled is the row the list was last
	// brought into view for, so the wheel can scroll on past it, and
	// PaletteHover is the row the pointer was on, so entering a row moves
	// the highlight once rather than on every frame it is rested on.
	PaletteHighlight int
	PaletteScrolled  string
	PaletteHover     string
	CommitMsg        string
	GitWriteBusy     bool
	AskOpen          bool
	AskPrompt        string
	// Quick ask is a native form over fx's one-shot surface. The output is
	// parsed from fx ask --json and shown in this sheet, not in a terminal.
	AskBusy             bool
	AskOutput           string
	AskMeta             string
	AskAgents           []DetailFact
	AskAgentsOpen       bool
	AskToolDetails      string
	AskProblem          string
	AskModel            string
	AskEffort           string
	AskAccess           string
	AskFast             string
	AskUltra            string
	AskSystem           string
	AskProviderOrder    string
	AskImages           string
	AskSession          string
	AskAddDirs          string
	AskContextLimits    string
	AskProvider         string
	AskConfig           string
	AskTimeout          string
	AskWaitMinutes      string
	AskStrict           bool
	AskNoSave           bool
	AskNoAdditionalDirs bool
	AskGeneration       uint64
	// ReviewOpen shows the review drawer, and ReviewPath is the file whose
	// diff it has open (§4.3). Both are app state: ⌘R, the rail entry and the
	// status strip all flip the same flag rather than keeping one each.
	ReviewOpen bool
	ReviewPath string
	// ConsoleOpen shows the console drawer, and ConsoleRun is the run whose
	// terminal it draws (§4.7). Both are app state for the same reason: ⌘J,
	// the status strip, the palette and a run that just started all move one
	// flag rather than keeping one each.
	ConsoleOpen, ConsoleExpanded bool
	ConsoleRun                   uint64
	// InspectorOpen shows the right-hand file browser. It is on by
	// default and gives way to the review drawer and to windows that are
	// too narrow to keep a usable conversation beside it.
	InspectorOpen bool
}

func DefaultShell() ShellState {
	return ShellState{
		SidebarOpen:   true,
		SidebarWidth:  float32(sidebarDefaultWide),
		InspectorOpen: true,
		// No row is highlighted until the arrows or typing pick one, which
		// is what makes the first Down land on the first row.
		PaletteHighlight: -1,
	}
}

// OpenPalette puts the ⌘K sheet up from a clean slate: a fresh palette starts
// from every command rather than from whatever was typed last time, and from no
// highlight rather than from the row the last visit left. Every way in — the
// key, the menu, the title bar's magnifier — comes through here, or one of them
// reopens onto the last search and filters the list before a key is pressed.
func (sh *ShellState) requestRefresh() {
	if sh.redraw != nil {
		sh.redraw.Update(func(revision uint64) uint64 { return revision + 1 })
	}
}

func OpenPalette(sh *ShellState) {
	sh.PaletteOpen = true
	sh.PaletteQuery = ""
	sh.PaletteHighlight = -1
	sh.PaletteScrolled = ""
	sh.PaletteHover = ""
	if sh.paletteOpen != nil {
		sh.paletteOpen.Set(true)
	}
}

// clampReviewWidth keeps the drawer useful and leaves the conversation at
// least mainMinWide. window is the width the conversation and the drawer
// share — the caller takes the rail off first — and on a narrow window the
// drawer gives way: the conversation is the work, the drawer is a check on
// it.
func clampReviewWidth(window float32) float32 {
	width := float32(reviewWide)
	if window <= 0 {
		return width
	}
	if limit := window - mainMinWide; limit < width {
		width = limit
	}
	if width < sidebarMinWide {
		width = sidebarMinWide
	}
	return width
}

// clampSidebarWidth applies the app's pane limits on top of ui.Split, which
// only keeps each side at least ~10 DIP wide. The conversation keeps
// mainMinWide, so dragging never leaves an unusable sliver of workspace.
func clampSidebarWidth(width, window float32) float32 {
	maxWide := float32(sidebarMaxWide)
	if window > 0 {
		if limit := window - mainMinWide - 1; limit < maxWide {
			maxWide = limit
		}
	}
	if maxWide < sidebarMinWide {
		maxWide = sidebarMinWide
	}
	if width < sidebarMinWide {
		width = sidebarMinWide
	}
	if width > maxWide {
		width = maxWide
	}
	return width
}

// paneWidths is the sidebar and review widths that fit this window.
// SidebarWidth stays the user's preference; the returned sidebar is the
// clamped position the split and the review drawer both use.
func paneWidths(window float32, h Host, sh *ShellState) (sidebar, review float32) {
	if sh == nil {
		return 0, 0
	}
	inspector := inspectorWidth(window, h, sh)
	if sh.ReviewOpen {
		reserve := float32(0)
		if sh.SidebarOpen {
			reserve = sidebarMinWide
		}
		review = clampReviewWidth(window - reserve - inspector)
	}
	if sh.SidebarOpen {
		sidebar = clampSidebarWidth(sh.SidebarWidth, window-review-inspector)
	}
	return sidebar, review
}

func normalizeSidebarPreference(width float32) float32 {
	if width < sidebarMinWide {
		return sidebarMinWide
	}
	if width > sidebarMaxWide {
		return sidebarMaxWide
	}
	return width
}

// AskRequest is the native Quick ask form's complete fx ask surface. Empty
// values mean "let fx use its default". Ask access uses the console TTY.
type AskRequest struct {
	Prompt           string
	Model            string
	Effort           string
	Access           string
	Fast, Ultra      string
	System           string
	ProviderOrder    string
	Provider         string
	Config           string
	Timeout          string
	WaitMinutes      string
	Images           string
	Session          string
	AddDirs          string
	ContextLimits    string
	Strict           bool
	NoSave           bool
	NoAdditionalDirs bool
}

type Actions struct {
	ManageWorkspace func()
	OpenHistory     func()
	OpenFolder      func()
	OpenProject     func(path string)
	// OpenInFileManager shows a directory in Finder or the platform's file
	// manager. It is deliberately separate from OpenFolder (choose another
	// workspace) and OpenProject (open one): looking at the current folder
	// must not change what the window is working on.
	OpenInFileManager func(path string)
	OpenPreferences   func()
	OpenDocs          func()
	OpenConfig        func()
	RunDoctor         func()
	// SignIn opens the generic fx login flow outside an ACP challenge.
	SignIn func()
	// AttachImage picks image files for the next message; PasteImage takes
	// one off the clipboard. Both are nil where no session could send one.
	AttachImage  func()
	PasteImage   func()
	CheckUpdates func()
	// CompactSession sends /compact when the session has advertised it and is idle.
	CompactSession             func()
	RenameSession, ForkSession func()
	// ContinueSession reopens an interrupted ACP turn through conversation replacement.
	ContinueSession func()
	NewSession      func()
	Commit          func()
	RunCommand      func(id string)
	// ResumeSession opens a saved fx conversation by id, in the workspace
	// fx filed it under ("" means this window's project).
	ResumeSession func(id, workspace string)
	// FocusSession raises the window of an already-open session.
	FocusSession func(id string)
	// ChooseConfig opens an fx config picker; an empty id opens the full overview.
	// Only a native session has one: a terminal window changes its own
	// model with fx's /model.
	ChooseConfig     func(configID string)
	ChooseModel      func()
	InterruptSession func()
	// Ask runs one noninteractive `fx ask` request in its own window.
	Ask func(prompt string)
	// AskAdvanced is the native Quick ask form. When it is set the form
	// uses it; Ask remains the small command-window fallback.
	AskAdvanced func(AskRequest)
	// CancelAsk stops the Quick ask that is running in this window.
	CancelAsk func()
	// SetAppearance persists the selected appearance.
	SetAppearance func(mode string)
	// StageAll stages the working tree.
	StageAll func()
	// ToggleReview opens or closes the review drawer; CloseReview only
	// closes it. Keeping both means the ✕ and ⌘R agree on one flag.
	ToggleReview func()
	CloseReview  func()
	// SelectChange opens one path's diff in the drawer.
	SelectChange func(path string)
	// RefreshChanges re-reads the working tree.
	RefreshChanges func()
	// ToggleConsole opens or closes the console drawer; SelectConsole makes
	// one run the one on screen; CloseConsoleRun ends a run and drops its
	// tab. All three are nil where the window has no console to show.
	OpenConsoleShell func()
	ToggleConsole    func()
	SelectConsole    func(id uint64)
	CloseConsoleRun  func(id uint64)
	ToggleFileDir    func(path string)
	OpenFile         func(path string)
	// OpenFileInEditor opens a file in the platform's default text editor,
	// as distinct from OpenFile's "whatever the file's type opens".
	OpenFileInEditor func(path string)
	ToggleFileSort   func()
	RefreshFiles     func()
	// ToggleInspector shows or hides the right-hand files panel. When set
	// the title-bar control calls it so the window publishes the layout.
	ToggleInspector func()
}

// WorkspaceState is what the GUI knows about the project's git. The four
// cases are exclusive, and they are not two: "not a repository" is a fact
// about the workspace, not a failure, so a project that simply has no git
// must not read as broken. Any empty or failed panel says which one it is
// rather than guessing.
type WorkspaceState int

const (
	// WorkspaceReading: the first read has not answered yet.
	WorkspaceReading WorkspaceState = iota
	// WorkspaceRepo: git answered. An empty Changes is a clean tree.
	WorkspaceRepo
	// WorkspaceNotRepo: the directory is not inside a git work tree.
	WorkspaceNotRepo
	// WorkspaceFailed: a repository was expected but git could not be read.
	WorkspaceFailed
)

type SidebarData struct {
	ProjectPath       string
	FxVersion         string
	Recent            []string
	Changes           []Change
	ChangesIncomplete bool
	// GitSnap is the accepted working-tree snapshot. The rail subscribes to
	// it instead of formatting every change on a chat publish.
	GitSnap uint64
	Saved   []SavedSession

	// Workspace is the project's git as the rail's Changes line reads it.
	Workspace WorkspaceState

	Welcome     bool
	WelcomeBusy bool
	WelcomeText string
	OnInstall   func()
}

type Host struct {
	Management  ManagementHost
	History     HistoryHost
	Title       string
	Appearance  string
	Subtitle    string
	StatusLeft  []string // status bar, left group, in order
	StatusRight []string // status bar, right group
	StatusHi    string   // one highlighted segment (e.g. "● 4 modified")
	Actions     Actions
	Data        SidebarData
	Agent       Agent
	SessionBar  SessionBar
	// Auth is what fx reports about signing in. The shell shows it in the
	// start state, where a signed-out user lands before opening a folder.
	Auth AuthNotice
	// Sessions is the rail: every session the app has open, already sorted by
	// attention. Active names the one this window draws.
	Sessions []SessionSummary
	Active   string
	// Review is the working tree as the review drawer shows it.
	Review ReviewData
	// Console is the runs this window's console drawer holds (§4.7).
	Console ConsoleData
	// Files is the workspace tree as the right rail's file browser shows it:
	// the rows the user has expanded, already flattened and ordered.
	Files FileBrowserData
	// CenterOnly strips the rail and sidebar: the picker and setup
	// windows are a center page on paper, per the mock — no panels to
	// show, so nothing frames them.
	Conversation bool
	CenterOnly   bool
	Shell        *ShellState
	Main         func()
}

// Command is one entry of the command palette. Every row dispatches by ID
// through Actions.RunCommand — toggle-sidebar is the one local exception.
// Nothing here types text into a terminal: the only terminals a window holds
// run one-shot fx commands (fx doctor, fx login …), which no slash command
// belongs to (§A.6.3).
type Command struct {
	ID    string
	Label string
	Hint  string
	Icon  *ui.SVG
}

var Commands = []Command{
	{ID: "open-folder", Label: "Open Folder…", Hint: "⌘O", Icon: IconExplorer},
	{ID: "workspace-tools", Label: "Workspace tools…", Icon: IconTools},
	{ID: "new-session", Label: "New Session", Hint: "⌘T", Icon: IconPlus},
	{ID: "continue-session", Label: "Continue last session", Hint: "-c", Icon: IconClock},
	{ID: "ask", Label: "Quick ask…", Hint: "fx ask", Icon: IconTerminal},
	{ID: "session-settings", Label: "All session settings…", Icon: IconSettings},
	{ID: "set-model", Label: "Choose model…", Hint: "--model", Icon: IconSettings},
	{ID: "attach-image", Label: "Attach image…", Icon: IconImage},
	{ID: "paste-image", Label: "Paste image", Hint: "⇧⌘V", Icon: IconImage},
	{ID: "draft-pr", Label: "fx: Draft a pull request", Icon: IconChanges},
	{ID: "draft-issue", Label: "fx: Draft an issue", Icon: IconFile},
	{ID: "run-doctor", Label: "fx: Run doctor", Icon: IconTerminal},
	{ID: "sign-in", Label: "fx: Sign in", Hint: "fx login", Icon: IconTerminal},
	{ID: "check-updates", Label: "fx: Upgrade CLI", Icon: IconClock},
	{ID: "show-credits", Label: "fx: Credits and balance", Icon: IconClock},
	{ID: "mcp-list", Label: "fx: List MCP servers", Icon: IconChanges},
	{ID: "open-config", Label: "fx: Open fx state", Icon: IconFile},
	{ID: "refresh-status", Label: "fx: Refresh model and usage", Icon: IconClock},
	{ID: "refresh-git", Label: "Changes: Refresh", Icon: IconChanges},
	{ID: "session-rename", Label: "Generate session title", Hint: "/rename", Icon: IconClock},
	{ID: "session-fork", Label: "Fork current session after turn", Hint: "/fork", Icon: IconClock},
	{ID: "session-compact", Label: "Compact context", Hint: "/compact", Icon: IconClock},
	{ID: "session-continue", Label: "Continue interrupted turn", Icon: IconClock},
	// View group. The table is sliced at projectAgentCommands, so everything
	// below here is what the palette groups as "View".
	{ID: "toggle-sidebar", Label: "Toggle Sidebar", Hint: "⌘B", Icon: IconPanel},
	{ID: "review-changes", Label: "Review Changes", Hint: "⌘R", Icon: IconChanges},
	{ID: "toggle-console", Label: "Toggle Console", Hint: "⌘J", Icon: IconTerminal},
	// Interrupt sends Ctrl-C to the running session. The mock advertises
	// it, so it has to really work.
	{ID: "session-interrupt", Label: "Session: Interrupt", Hint: "⌘.", Icon: IconAlert},
	{ID: "focus-attention", Label: "Focus next session needing you", Hint: "⌘]", Icon: IconAgent},
	{ID: "preferences", Label: "Preferences…", Hint: "⌘,", Icon: IconSettings},
	{ID: "docs", Label: "Documentation", Icon: IconFile},
}

// Frame builds the toolbar, one sidebar, terminal workspace and compact metadata.
func Frame(h Host) {
	c := ui.Current()
	ApplyTheme(h.Appearance)
	mountFrame(func() Host { return h }, func() Palette { return palette(c.Theme()) }, style.Palette.Background)
}

func PreferencesFrame(h Host, appearance *ui.Signal[prefs.Appearance]) {
	ui.Current().SetThemes(shellLightTheme, shellDarkTheme)
	ui.Themed(func() *ui.Theme {
		switch appearance.Get() {
		case prefs.AppearanceDark:
			return shellDarkTheme
		case prefs.AppearanceLight:
			return shellLightTheme
		case prefs.AppearanceEmerald:
			return shellEmeraldTheme
		default:
			return nil
		}
	}).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		renderFrame(h, themedPalette)
	})
}

// FrameFrom mounts the workspace once and updates its regions from the window's
// projection. In particular, refreshing status never restarts a terminal view.
func FrameFrom(snapshot func() Host) {
	ctx := ui.Current()
	ui.Watch(func() string { return snapshot().Appearance }, func(appearance, _ string) {
		ApplyTheme(appearance)
	})
	mountFrame(snapshot, func() Palette { return palette(ctx.Theme()) }, style.Palette.Background)
}

func renderFrame(h Host, p Palette) {
	mountFrame(func() Host { return h }, func() Palette { return p }, p.Window)
}

func mountFrame(snapshot func() Host, colors func() Palette, background style.Color) {
	ctx := ui.Current()
	sh := ui.Untrack(snapshot).Shell
	if sh == nil {
		def := DefaultShell()
		sh = &def
	}
	paletteOpen := ui.NewSignal(sh.PaletteOpen)
	sh.paletteOpen = paletteOpen
	ui.Watch(paletteOpen.Get, func(value, _ bool) { sh.PaletteOpen = value })
	ui.OnCleanup(func() {
		if sh.paletteOpen == paletteOpen {
			sh.paletteOpen = nil
		}
	})
	redraw := ui.NewSignal(uint64(0))
	sh.redraw = redraw
	ui.OnCleanup(func() {
		if sh.redraw == redraw {
			sh.redraw = nil
		}
	})
	read := func() Host {
		redraw.Get()
		h := snapshot()
		h.Shell = sh
		return h
	}
	showConsole := func() bool {
		h := read()
		return sh.ConsoleOpen && h.Actions.ToggleConsole != nil
	}
	theme := func() themeKey {
		read()
		return currentThemeKey(ctx.Theme())
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(background)).Children(func() {
		ui.DynamicOn(func() titleBarKey {
			return titleBarDynamicKey(read(), sh, ctx.Size().Get().Width, theme())
		}, func(titleBarKey) {
			titleBar(read(), colors(), sh)
		})
		ui.Column().Style(
			style.Width(style.Fill), style.MinHeight(0),
			style.Grow(func() float32 {
				if showConsole() && sh.ConsoleExpanded {
					return 0
				}
				return 1
			}),
			style.Dynamic(func() style.Attr {
				if showConsole() && sh.ConsoleExpanded {
					return style.Of(style.Height(0), style.MaxHeight(0), style.Overflow(style.Clip))
				}
				return style.Height(style.Auto)
			}),
		).Children(func() {
			frameBodyFrom(read, colors, sh, theme, redraw.Get)
		})
		ui.Show(showConsole, func() { consoleDrawerFrom(read, colors, sh) })
		ui.DynamicOn(func() statusBarKey {
			return statusBarDynamicKey(read(), theme())
		}, func(statusBarKey) {
			statusBar(read(), colors())
		})
	})
	ui.Show(paletteOpen.Get, func() {
		commandPalette(read, sh, colors)
	})
	ui.DynamicOn(func() askDialogKey {
		return askDialogKeyOf(read(), sh, theme())
	}, func(key askDialogKey) {
		if !key.open {
			return
		}
		askDialog(read(), sh, colors(), read)
	})
	ui.DynamicOn(func() managementDialogKey {
		return managementDialogDynamicKey(read(), sh, theme())
	}, func(key managementDialogKey) {
		if !key.open {
			return
		}
		managementDialog(&sh.Tools, read().Management, colors(), sh.requestRefresh)
	})
	ui.DynamicOn(func() historyDialogKey {
		return historyDialogDynamicKey(read(), sh, theme())
	}, func(key historyDialogKey) {
		if !key.open {
			sh.History.releaseRows()
			return
		}
		historyDialog(&sh.History, func() HistoryHost { return read().History }, colors(), sh.requestRefresh)
	})
}

type themeKey struct {
	dark bool
	bg   style.Color
}

func currentThemeKey(t *ui.Theme) themeKey {
	if t == nil {
		return themeKey{}
	}
	return themeKey{dark: t.Dark, bg: t.Background}
}

type titleBarKey struct {
	theme           themeKey
	title           string
	subtitle        string
	centerOnly      bool
	conversation    bool
	reviewOpen      bool
	inspectorOpen   bool
	showSubtitle    bool
	showFilesButton bool
	hasToggleFiles  bool
}

func titleBarDynamicKey(h Host, sh *ShellState, width float32, theme themeKey) titleBarKey {
	showFiles := false
	if !h.CenterOnly && !sh.ReviewOpen {
		probe := ShellState{InspectorOpen: true}
		showFiles = inspectorWidth(width, h, &probe) > 0
	}
	return titleBarKey{
		theme:           theme,
		title:           h.Title,
		subtitle:        h.Subtitle,
		centerOnly:      h.CenterOnly,
		conversation:    h.Conversation,
		reviewOpen:      sh.ReviewOpen,
		inspectorOpen:   sh.InspectorOpen,
		showSubtitle:    h.Subtitle != "" && !h.CenterOnly && width >= 900,
		showFilesButton: showFiles,
		hasToggleFiles:  h.Actions.ToggleInspector != nil,
	}
}

type statusBarKey struct {
	theme          themeKey
	statusHi       string
	projectPath    string
	hasOpenFolder  bool
	hasToggleRev   bool
	hasConsole     bool
	consoleRunning bool
	statusHash     uint64
}

func statusBarDynamicKey(h Host, theme themeKey) statusBarKey {
	hash := fnvInit()
	hash = fnvInt(hash, len(h.StatusLeft))
	for _, s := range h.StatusLeft {
		hash = fnvStr(hash, s)
	}
	hash = fnvByte(hash, 0x1f)
	hash = fnvInt(hash, len(h.StatusRight))
	for _, s := range h.StatusRight {
		hash = fnvStr(hash, s)
	}
	return statusBarKey{
		theme:          theme,
		statusHi:       h.StatusHi,
		projectPath:    h.Data.ProjectPath,
		hasOpenFolder:  h.Actions.OpenFolder != nil,
		hasToggleRev:   h.Actions.ToggleReview != nil,
		hasConsole:     len(h.Console.Runs) > 0 && h.Actions.ToggleConsole != nil,
		consoleRunning: consoleRunning(h.Console),
		statusHash:     hash,
	}
}

type askDialogKey struct {
	open        bool
	theme       themeKey
	hasAdvanced bool
	hasAsk      bool
}

func askDialogKeyOf(h Host, sh *ShellState, theme themeKey) askDialogKey {
	if !sh.AskOpen || (h.Actions.AskAdvanced == nil && h.Actions.Ask == nil) {
		return askDialogKey{}
	}
	return askDialogKey{
		open:        true,
		theme:       theme,
		hasAdvanced: h.Actions.AskAdvanced != nil,
		hasAsk:      h.Actions.Ask != nil,
	}
}

func askDialogDynamicKey(h Host, sh *ShellState, theme themeKey) string {
	if !sh.AskOpen || (h.Actions.AskAdvanced == nil && h.Actions.Ask == nil) {
		return "closed"
	}
	// Visibility, theme, and which actions are mounted. The answer, tool
	// progress, errors, and the subagent table update through bindings so a
	// long body does not rebuild the sheet or its key.
	return fmt.Sprintf("open\x1e%t:%d:%d:%d:%d\x1e%t\x1e%t",
		theme.dark, theme.bg.R, theme.bg.G, theme.bg.B, theme.bg.A,
		h.Actions.AskAdvanced != nil, h.Actions.Ask != nil)
}

type managementDialogKey struct {
	open  bool
	theme themeKey
	hash  uint64
}

func managementDialogDynamicKey(h Host, sh *ShellState, theme themeKey) managementDialogKey {
	if !sh.Tools.Open || h.Actions.ManageWorkspace == nil {
		return managementDialogKey{}
	}
	t := &sh.Tools
	hash := fnvInit()
	hash = fnvBool(hash, t.Busy)
	hash = fnvStr(hash, t.Page)
	hash = fnvStr(hash, t.Project)
	hash = fnvUint64(hash, t.Generation)
	hash = fnvStr(hash, t.Output)
	hash = fnvStr(hash, t.Completion)
	hash = fnvInt(hash, len(t.Details))
	hash = fnvInt(hash, len(t.Doctor))
	hash = fnvStr(hash, t.Credits)
	hash = fnvBool(hash, t.SlackLoaded)
	hash = fnvBool(hash, t.Slack.Installed)
	hash = fnvStr(hash, t.Slack.AppID)
	hash = fnvStr(hash, t.Slack.TeamID)
	hash = fnvStr(hash, t.Slack.BotUserID)
	hash = fnvStr(hash, t.Slack.Expires)
	hash = fnvStr(hash, t.Slack.RefreshExpires)
	hash = fnvStr(hash, t.SlackProblem)
	hash = fnvInt(hash, len(t.Models))
	hash = fnvStr(hash, t.ModelsProblem)
	hash = fnvInt(hash, len(t.MCPServers))
	hash = fnvStr(hash, t.MCPProblem)
	if t.MCPDetail != nil {
		hash = fnvStr(hash, t.MCPDetail.Name)
		hash = fnvInt(hash, len(t.MCPDetail.Tools))
	}
	if t.SessionView != nil {
		hash = fnvStr(hash, t.SessionView.ID)
		hash = fnvStr(hash, t.SessionView.Updated)
		hash = fnvInt(hash, t.SessionView.HistoryLen)
		hash = fnvInt(hash, len(t.SessionView.Turns))
	}
	hash = fnvStr(hash, t.SessionProblem)
	hash = fnvStr(hash, t.ForkID)
	hash = fnvStr(hash, t.ForkWorkspace)
	hash = fnvInt(hash, len(t.Live))
	hash = fnvStr(hash, t.LiveProblem)
	hash = fnvInt(hash, len(t.Profiles))
	hash = fnvInt(hash, len(t.AllowRules))
	hash = fnvStr(hash, t.AllowProblem)
	hash = fnvInt(hash, len(t.Skills))
	hash = fnvStr(hash, t.SkillProblem)
	hash = fnvStr(hash, t.Directory)
	hash = fnvUint64(hash, t.GitHub.Generation)
	hash = fnvBool(hash, t.GitHub.Busy)
	hash = fnvStr(hash, t.GitHub.Problem)
	hash = fnvStr(hash, t.GitHub.Output)
	hash = fnvBool(hash, h.Management.Run != nil)
	hash = fnvBool(hash, h.Management.Allowlist != nil)
	hash = fnvBool(hash, h.Management.PickDirectory != nil)
	hash = fnvBool(hash, h.Management.Resume != nil)
	hash = fnvBool(hash, h.Management.OpenPath != nil)
	hash = fnvBool(hash, t.ThemeSupported)
	hash = fnvUint64(hash, t.ThemeRevision)
	hash = fnvBool(hash, t.GeminiAPIKeySet)
	return managementDialogKey{open: true, theme: theme, hash: hash}
}

type historyDialogKey struct {
	open  bool
	theme themeKey
}

func historyDialogDynamicKey(h Host, sh *ShellState, theme themeKey) historyDialogKey {
	if !sh.History.Open || h.Actions.OpenHistory == nil {
		return historyDialogKey{}
	}
	return historyDialogKey{open: true, theme: theme}
}

func frameBodyFrom(read func() Host, colors func() Palette, sh *ShellState, theme func() themeKey, shellRedraw func() uint64) {
	ui.DynamicOn(func() frameLayoutKey {
		shellRedraw()
		h := read()
		return frameLayoutKey{
			centerOnly: h.CenterOnly, conversation: h.Conversation, sidebarOpen: sh.SidebarOpen,
			theme: theme(),
		}
	}, func(frameLayoutKey) {
		frameBody(read, colors(), sh)
	})
}

type frameLayoutKey struct {
	centerOnly   bool
	conversation bool
	sidebarOpen  bool
	theme        themeKey
}

func frameBody(host func() Host, p Palette, sh *ShellState) {
	c := ui.Current()
	size := c.Size()
	h := host()
	if h.CenterOnly {
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			// A start screen is exactly where a signed-out user lands,
			// so fx's own sign-in guidance belongs at the top of it —
			// above the page, not buried in a menu.
			ui.Show(func() bool { return host().Auth.NeedsSignIn() }, func() {
				h := host()
				ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(Space9, Space12, Space0, Space12), style.Justify(style.Center)).
					Children(func() { AuthNoticeCard(h.Auth, h.Actions.SignIn) })
			})
			mainPanel(host, p)
		})
	} else {
		ui.Row().Style(style.Grow(1), style.MinHeight(0), style.Align(style.Stretch)).Children(func() {
			if sh.SidebarOpen {
				sidebarSplit(host, p, sh).Style(style.Grow(1), style.MinWidth(0), style.Width(style.Fill), style.Height(style.Fill))
			} else {
				ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Width(style.Fill), style.Height(style.Fill)).Children(func() { mainPanel(host, p) })
			}
			// The drawer sits beside the work rather than over it: the
			// change under review stays readable while the agent keeps
			// going in the conversation next to it.
			ui.Show(func() bool { host(); return sh.ReviewOpen }, func() {
				reviewDrawer(host, sh, p)
			})
			ui.Show(func() bool {
				return inspectorWidth(size.Get().Width, host(), sh) > 0
			}, func() {
				inspectorPanel(host, sh, p)
			})
		})
	}
}

// sidebarSplit keeps MyGo's native splitter input and accessibility. Split
// captures its theme when constructed; only its divider gets Hairline, while
// the panes and the rest of the frame keep Edge for accessible control borders.
func sidebarSplit(host func() Host, p Palette, sh *ShellState) ui.Element {
	base := ui.Current().Theme()
	divider := *base
	divider.Border = p.Hairline
	sh.SidebarWidth = normalizeSidebarPreference(sh.SidebarWidth)
	width := ui.NewSignal(sh.SidebarWidth)
	size := ui.Current().Size()
	applyWidth := func(effective float32) {
		if width.Peek() != effective {
			width.Set(effective)
		}
	}
	ui.Watch(width.Get, func(now, _ float32) {
		// A layout clamp publishes the effective width of the current
		// preference. Only a different value is the user moving the split.
		sidebar, _ := paneWidths(size.Get().Width, host(), sh)
		if now == sidebar && now != sh.SidebarWidth {
			return
		}
		sh.SidebarWidth = normalizeSidebarPreference(now)
		sidebar, _ = paneWidths(size.Get().Width, host(), sh)
		applyWidth(sidebar)
	})
	ui.Watch(func() float32 {
		sidebar, _ := paneWidths(size.Get().Width, host(), sh)
		return sidebar
	}, func(effective, _ float32) {
		applyWidth(effective)
	})
	return ui.Themed(&divider).Children(func() {
		ui.Split(width, func() {
			ui.Themed(base).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.DynamicOn(func() uint64 { return sidebarFingerprint(host()) }, func(uint64) {
					sidebarPanel(host(), p)
				})
			})
		}, func() {
			ui.Themed(base).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				mainPanel(host, p)
			})
		}).Style(style.Width(style.Fill), style.Height(style.Fill))
	})
}

// titleBar draws the unified 52pt app toolbar. With TitleBarHidden the window
// controls overlay the left edge, so pad by the room they take and make
// the whole strip drag the window.
func titleBar(h Host, p Palette, sh *ShellState) {
	c := ui.Current()

	bar := c.TitleBar()

	width := c.Size().Get().Width

	ui.Row().Style(style.NoShrink(true), style.Height(titleBarHeight), style.Align(style.Center), style.Gap(Space4), style.Background(p.Window), style.BorderColor(p.Hairline), style.Padding(func() style.Edges {
		system := bar.Get()
		return style.Pad(Space0, system.Right+Space6, Space0, system.Left+Space7)
	}), style.BorderWidth(0, 0, 1, 0)).
		DragWindow().
		Children(func() {
			title := h.Title
			if title == "" {
				title = brand.Name
			}
			if !h.CenterOnly {

				ui.Button("").Label("Toggle Sidebar").Tooltip("Toggle Sidebar (⌘B)").
					Style(style.Padding(Space3), style.Radius(controlRadius), style.BorderWidth(0), style.Background(p.Window)).
					OnClick(func() { sh.SidebarOpen = !sh.SidebarOpen; sh.requestRefresh() }).
					Children(func() {

						ui.Icon(IconPanel).Style(style.FontSize(IconLarge), style.TextColor(p.InkMuted))
					})
				brandMark(p)
			}
			ui.Column().Style(style.MinWidth(0), style.Gap(Space0)).Children(func() {
				windowTitle(title, p.InkStrong)

				if h.Subtitle != "" && !h.CenterOnly && width >= 900 {

					mono(ui.Text(h.Subtitle)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted), style.SingleLine(true))
				}
			})
			ui.Box().Style(style.Grow(1))
			if !h.CenterOnly {

				ui.Button("").Label("Commands").Tooltip("Commands (⌘K)").Style(style.Padding(Space3), style.BorderWidth(0), style.Background(p.Window)).
					OnClick(func() { OpenPalette(sh) }).
					Children(func() {

						ui.Icon(IconSearch).Style(style.FontSize(IconLarge), style.TextColor(p.InkMuted))
					})
			}

			if !h.CenterOnly && !sh.ReviewOpen {
				// A narrow probe, not a copy of the shell: the panel state
				// carries a live list, and copying it is not what this
				// question is about.
				probe := ShellState{InspectorOpen: true}
				if inspectorWidth(width, h, &probe) > 0 {
					active := sh.InspectorOpen

					btn := ui.Button("").Label("Toggle Files").Tooltip("Toggle Files").
						Style(style.Padding(Space3), style.Radius(controlRadius), style.BorderWidth(0), style.Background(p.Window)).
						OnClick(func() {
							if h.Actions.ToggleInspector != nil {
								h.Actions.ToggleInspector()
								return
							}
							sh.InspectorOpen = !sh.InspectorOpen
							sh.requestRefresh()
						})
					if active {

						btn.Style(style.Background(p.Surface))
					}
					btn.Children(func() {
						col := p.InkMuted
						if active {
							col = p.Accent
						}

						ui.Icon(IconExplorer).Style(style.FontSize(IconLarge), style.TextColor(col))
					})
				}
			}
		})
}

// brandMark is the small bordered FH tile at the head of the toolbar: the
// product's signature, not another menu.
func brandMark(p Palette) {

	ui.Row().Style(style.Width(24), style.Height(24), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Edge)).Children(func() {

		ui.Text(brand.Monogram).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.FontWeight(600), style.TextColor(p.InkStrong))
	})
}

// inspectorWidth answers whether the file panel belongs in this frame.
// It gives way to the review drawer — one side panel at a time — and to a
// window too narrow to keep a usable conversation beside it.
func inspectorWidth(window float32, h Host, sh *ShellState) float32 {
	if !h.Conversation || sh.ReviewOpen || !sh.InspectorOpen {
		return 0
	}
	if window < float32(sidebarMinWide+mainMinWide+inspectorWide+24) {
		return 0
	}
	return inspectorWide
}

func navigationButton(p Palette, icon *ui.SVG, label, hint string, active bool, action func()) {
	btn := ui.Button("").Label(label).Tooltip(label).Style(style.Width(style.Fill), style.Height(32), style.Padding(Space0, Space5), style.Radius(controlRadius), style.BorderWidth(0)).OnClick(action)
	col := p.InkMuted
	if active {

		btn.Style(style.Background(p.SurfaceHi)).Style(style.BorderWidth(0, 0, 0, 2)).Style(style.BorderColor(p.Accent))
		col = p.Accent
	} else {

		btn.Style(style.Background(p.Surface))
	}
	btn.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(Space4)).Children(func() {

			ui.Icon(icon).Style(style.FontSize(IconLarge), style.TextColor(col))
			// Sidebar actions belong to the workbench body, not the
			// top-level chrome: keep them on the same mono face as the
			// section labels and rows around them.

			ui.Text(label).Style(style.Font(MonoFont), style.FontSize(TypeInput), style.FontWeight(500), style.TextColor(p.Ink))
			ui.Box().Style(style.Grow(1))
			if hint != "" {

				mono(ui.Text(hint)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
			}
		})
	})
}

// mainPanel gives the terminal the full work surface between two compact context rows.
func mainPanel(host func() Host, p Palette) {
	h := host()

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0), style.Background(p.Window)).Children(func() {
		if h.CenterOnly || h.Conversation {
			ui.Box().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0)).Children(func() {
				if h.Conversation {
					if host().Main != nil {
						host().Main()
					}
					return
				}
				ui.Dynamic(func() {
					if host().Main != nil {
						host().Main()
					}
				})
			})
			return
		}
		ui.DynamicOn(func() SessionBar { return host().SessionBar }, func(sb SessionBar) {
			sessionBar(sb, p)
		})

		ui.Box().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Padding(terminalInset, Space10), style.Background(p.TermBG)).Children(func() {
			ui.DynamicOn(func() bool { return host().Main != nil }, func(hasMain bool) {
				if hasMain && host().Main != nil {
					host().Main()
				} else {

					ui.Text("No session").Style(style.TextColor(p.InkMuted))
				}
			})
		})
		ui.Show(func() bool { return host().Agent.Status != "" }, func() {
			ui.DynamicOn(func() Agent { return host().Agent }, func(a Agent) { agentBar(a, p) })
		})
	})
}

// sessionBar is the 36px context strip. It is deliberately thin: it
// answers only "is the agent live, and on what branch" — the project name
// is already in the title bar and the new-session action already sits
// there too. When there is nothing contextual to say (no branch, nothing
// running) the strip is not drawn at all.
func sessionBar(sb SessionBar, p Palette) {
	if sb.Branch == "" && !sb.Running {
		return
	}

	ui.Row().Style(style.NoShrink(true), style.Height(sessionBarHeight), style.Align(style.Center), style.Background(p.Window), style.BorderColor(p.Hairline), style.Padding(Space0, Space7), style.Gap(Space4), style.BorderWidth(0, 0, 0, 0)).
		Children(func() {
			dot := p.InkFaint
			if sb.Running {
				dot = p.OK
			}
			signalDot(dot, 6)

			mono(ui.Text(liveLabel(sb))).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
			if sb.Branch != "" {

				ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(Space2), style.Padding(Space0, Space3), style.Radius(RadiusChip), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline)).Children(func() {

					mono(ui.Text(sb.Branch)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted), style.SingleLine(true))
				})
			}
			if sb.Name != "" {

				mono(ui.Text(sb.Name)).Style(style.FontSize(TypeLabel), style.TextColor(p.InkFaint), style.SingleLine(true))
			}
			ui.Box().Style(style.Grow(1))
			if sb.Count > 0 {

				mono(ui.Text(itoa(sb.Count)+" open")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted), style.SingleLine(true))
			}
		})
}

func liveLabel(sb SessionBar) string {
	if sb.Running {
		return "agent live"
	}
	return "idle"
}

func agentBar(a Agent, p Palette) {

	row := ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Height(agentBarHeight), style.Align(style.Center), style.Background(p.Window), style.BorderColor(p.Hairline), style.BorderWidth(1, 0, 0, 0))
	// Width comes from the pane that owns the strip, after layout.
	rowSize := row.Size()
	row.Children(func() {
		ui.DynamicOn(func() float32 { return rowSize.Get().Width }, func(room float32) {
			if agentStripRoom != nil {
				agentStripRoom(room)
			}
			fit := fitAgent(a, room)
			statBlock(p, "", a.Status, false)
			if fit.Model != "" {
				// No Grow: the one flexible child in this row is the spacer (or
				// the meter). A content block that grows competes with it, and
				// the row then ellipsises "Model" to "Mo…" while a hole as wide
				// as the model name sits before Elapsed.
				statBlock(p, "Model", fit.Model, false)
			}
			if fit.Permission {
				// Quiet by default: ask/auto is the normal state and does
				// not need to be said. full-access turns fx's permission
				// checks off, which does, so it shows in the danger tone.
				statBlockValue(p, "Permission", a.Permission, false, p.Danger)
			}
			if fit.Tokens {
				statBlock(p, "Tokens", a.Tokens, false)
			}
			if fit.Spend {
				statBlock(p, "Spend", a.Spend, false)
			}

			if fit.Context {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Justify(style.Center), style.Padding(Space0, statPad), style.Gap(Space1)).Children(func() {

					mono(ui.Text(contextText(a))).
						Style(style.FontSize(statLabelSize), style.FontWeight(400), style.TextColor(p.InkMuted))
					segmentedMeter(p, a.ContextUsed, a.ContextTotal, 24)
				})
			} else {
				ui.Box().Style(style.Grow(1))
			}
			if a.Elapsed != "" {
				statBlock(p, "Elapsed", a.Elapsed, false)
			}
		})
	})
}

// agentStripRoom, when a test sets it, receives the width the strip measured
// for itself on the frame it drew. It exists because that number — the pane's
// width after the rail and the drawer took their share — is the premise of the
// fixed-width layout tests, and a test must read it from the layout rather than
// assume it from the window width. It is nil in the app.
var agentStripRoom func(float32)

// agentFit is what the agent strip shows of the run: the model name to print
// (empty for none) and which optional blocks fit beside it.
type agentFit struct {
	Model                              string
	Permission, Tokens, Spend, Context bool
}

// fitAgent decides the strip from the room it has. Blocks are whole: an
// optional block is shown complete or left out, never squeezed until its
// label reads "Mo…" — the row is a readout, and a half-word in it reads as a
// bug. The model is the one block that shortens before it goes: fx names a
// model by a long path and the tail is the part that identifies it, so the
// strip prints the tail before it prints nothing.
//
// room is the strip's box from the frame before; 0 means nothing has been
// measured yet, and the width ladder that used to decide on its own answers
// for that one frame — the window is the widest the pane can be, so a block
// that used to appear at a given window width certainly had room then.
func fitAgent(a Agent, room float32) agentFit {
	c := ui.Current()
	fit := agentFit{
		Model:      a.Model,
		Permission: a.Permission != "" && !isDefaultPermission(a.Permission),
		Tokens:     a.Tokens != "",
		Spend:      a.Spend != "",
		Context:    a.ContextTotal > 0,
	}
	if room <= 0 {

		width := c.Size().Get().Width
		fit.Tokens = fit.Tokens && width >= 1000
		fit.Spend = fit.Spend && width >= 1120
		fit.Context = fit.Context && width >= 1280
		return fit
	}
	// What the strip keeps when it can keep only one thing: what the session
	// is doing, and how long it has run. Then, in the order the rule used to
	// reveal them, the blocks that fit beside those.
	used := statWidth("", a.Status)
	if a.Elapsed != "" {
		used += statWidth("Elapsed", a.Elapsed)
	}
	// A non-default mode is a warning, not trivia: it is reserved before the
	// model, so a long model name never costs the row its safety notice.
	if fit.Permission {
		if w := statWidth("Permission", a.Permission); used+w <= room {
			used += w
		} else {
			fit.Permission = false
		}
	}
	switch model := a.Model; {
	case model == "":
		fit.Model = ""
	case used+statWidth("Model", model) <= room:
		used += statWidth("Model", model)
	case used+statWidth("Model", shortChoice(model)) <= room:
		fit.Model = shortChoice(model)
		used += statWidth("Model", fit.Model)
	default:
		// When even the short model name cannot fit, keep the strip to
		// session state and elapsed time. Later readouts must not displace
		// the model in this compact layout.
		fit.Model = ""
		fit.Tokens, fit.Spend, fit.Context = false, false, false
	}
	if fit.Tokens {
		if w := statWidth("Tokens", a.Tokens); used+w <= room {
			used += w
		} else {
			fit.Tokens = false
		}
	}
	if fit.Spend {
		if w := statWidth("Spend", a.Spend); used+w <= room {
			used += w
		} else {
			fit.Spend = false
		}
	}
	if fit.Context {
		// The meter needs room to read as a meter: a bar squeezed to a few
		// points says less than nothing, so the block waits for the width
		// that makes it legible.
		if w := contextWidth(a) + contextMeterMin; used+w <= room {
			used += w
		} else {
			fit.Context = false
		}
	}
	return fit
}

// contextText is the meter's caption: the one count the strip shows. It is
// written once and measured by the same function, so a caption the fit did
// not measure cannot appear.
func contextText(a Agent) string {
	return fmt.Sprintf("Context %s / %s", countText(a.ContextUsed), countText(a.ContextTotal))
}

// countText renders a token count the way fx does — 1.2k, 34k, 1.8M — so the
// context caption and the Tokens block beside it read in one unit system
// (§4.8.4 W2). The same rule the app's compactCount applies to `fx usage
// --json`; a raw integer in this strip sat next to "128.4k" and read as a
// different quantity.
func countText(n int) string {
	switch {
	case n < 0:
		return "0"
	case n < 1000:
		return itoa(n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

// contextWidth is the room the caption takes; the meter beside it is
// flexible, so only its floor is counted.
func contextWidth(a Agent) float32 {

	text := ui.ShapeText(contextText(a), style.Of(style.Font(MonoFont), style.FontSize(statLabelSize)), 0).Width
	return text + 2*statPad
}

// contextMeterMin is the narrowest a context meter is still worth drawing.
const contextMeterMin = 56

// isDefaultPermission reports whether a mode is the unremarkable one.
// fx asks before acting unless told otherwise, so "ask" and "auto" are
// the silent states; anything else means checks are relaxed.
func isDefaultPermission(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "ask", "auto", "default", "":
		return true
	}
	return false
}

// statusBar is the ink strip at the bottom, and it is deliberately quiet:
// the version, then the working-tree state highlighted; the project path on
// the right. The branch lives in the session bar, the permission mode in the
// agent strip, and the font and encoding were dropped as IDE habits — all
// three used to sit here and made the strip noisy. Segments join with
// middots like the mock.
func statusBar(h Host, p Palette) {
	c := ui.Current()

	ui.Row().Style(style.NoShrink(true), style.Height(statusBarHeight), style.Align(style.Center), style.Background(p.Window), style.BorderColor(p.Hairline), style.Padding(Space0, Space6), style.Gap(Space4), style.BorderWidth(1, 0, 0, 0)).
		Children(func() {
			signalDot(p.OK, 5)
			sep := false
			emit := func(s string, hi bool) {
				if s == "" {
					return
				}
				if sep {

					mono(ui.Text("·")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkFaint))
				}
				sep = true
				col := p.InkMuted
				if hi {
					col = p.Accent
				}

				text := mono(ui.Text(s)).Style(style.FontSize(TypeBadge), style.TextColor(col), style.SingleLine(true))
				if hi {

					text.Style(style.FontWeight(500))
				}
			}
			for _, s := range h.StatusLeft {
				emit(s, false)
			}
			emit(h.StatusHi, true)
			ui.Box().Style(style.Grow(1))
			// The groups sit at the two ends of the bar, so the separator
			// starts over: a middot belongs between two segments, and the
			// one that opened the right group had the whole gap on its left.
			sep = false
			for _, s := range h.StatusRight {

				if s != "" && h.Data.ProjectPath != "" && s == ProjectSubtitle(h.Data.ProjectPath) && h.Actions.OpenFolder != nil {
					if sep {

						mono(ui.Text("·")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkFaint))
					}
					sep = true

					ui.Button("").Label("Switch workspace (status bar)").Tooltip(h.Data.ProjectPath+"\nSwitch workspace (⌘O)").
						Style(style.Height(statusBarHeight-2), style.MaxWidth(func() float32 { return c.Size().Get().Width / 3 }), style.MinWidth(0), style.Overflow(style.ClipX), style.Padding(Space0, Space2), style.BorderWidth(0), style.Background(p.Window), style.Radius(RadiusChip)).OnClick(h.Actions.OpenFolder).
						Children(func() {

							mono(ui.Text(s)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted), style.SingleLine(true), style.MinWidth(0))
						})
				} else {
					emit(s, false)
				}
			}
			if h.Actions.ToggleReview != nil {

				ui.Button("Review").Label("Review changes ⌘R").Tooltip("Review changes (⌘R)").
					Style(style.Font(MonoFont), style.FontSize(TypeBadge), style.BorderWidth(0), style.Background(p.Window), style.TextColor(p.Ink), style.Padding(Space0, Space3)).OnClick(h.Actions.ToggleReview)
			}
			if len(h.Console.Runs) > 0 && h.Actions.ToggleConsole != nil {
				// The console is the only place a window's runs are listed,
				// so hiding it must not lose them: the strip keeps the way
				// back, and takes the "hi" tone while a process is still
				// going, which is the one thing worth noticing from here.
				col := p.Ink
				if consoleRunning(h.Console) {
					col = p.Accent
				}

				ui.Button("Console").Label("Console ⌘J").Tooltip("Show or hide the console (⌘J)").
					Style(style.Font(MonoFont), style.FontSize(TypeBadge), style.BorderWidth(0), style.Background(p.Window), style.TextColor(col), style.Padding(Space0, Space3)).OnClick(h.Actions.ToggleConsole)
			}
			if !sep {

				mono(ui.Text("Ready")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
			}
		})
}

// sheet supplies one surface and one border for palettes and small dialogs.
// The panel is given a definite width rather than a maximum: every row in it
// fills the width it is given, so a panel sized by its content would collapse
// to the widest thing inside it — a text field's own width, on a palette —
// and leave the list to find its own. label names the dialog for assistive
// technology.
func sheet(open *bool, p Palette, label string, content func()) {
	sheetWithHeight(open, p, label, 0, content)
}

// sheetWithHeight is sheet with an optional fixed panel height. DialogBase
// centers the panel, so a sheet whose height follows its content jumps up
// and down whenever that content changes size — exactly what a tabbed sheet
// with eleven very different pages does. A fixed height plus a scroll
// viewport that Grows inside it keeps the dialog still. panelHeight 0 keeps
// the content-sized behavior for sheets with a single, stable page.
func sheetWithHeight(open *bool, p Palette, label string, panelHeight float32, content func()) {
	sheetWithSignal(open, p, label, panelHeight, func(_ *ui.Signal[bool]) { content() })
}

func sheetWithSignal(open *bool, p Palette, label string, panelHeight float32, content func(*ui.Signal[bool])) {
	sheetWithClose(open, p, label, panelHeight, nil, content)
}

func sheetWithClose(open *bool, p Palette, label string, panelHeight float32, onClose func(), content func(*ui.Signal[bool])) {
	visible := ui.NewSignal(*open)
	ui.Watch(visible.Get, func(value, previous bool) {
		*open = value
		if !value && previous && onClose != nil {
			onClose()
		}
	})
	drawSheet(visible, func() Palette { return p }, label, panelHeight, content)
}

func drawSheet(visible *ui.Signal[bool], colors func() Palette, label string, panelHeight float32, content func(*ui.Signal[bool])) {
	size := ui.Current().Size()
	ui.DialogBase(visible, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(func() style.Color { return colors().Scrim }))
		panel.Label(label).Style(
			style.Padding(Space0), style.Gap(Space0), style.Radius(sheetRadius),
			style.Background(func() style.Color { return colors().Window }), style.BorderWidth(sheetBorderWidth), style.BorderColor(func() style.Color { return colors().Hairline }),
			style.Overflow(style.Clip), style.Shadow(func() style.BoxShadow { return style.BoxShadow{Y: 18, Blur: 48, Color: colors().SheetShadow} }),
			style.Width(func() float32 { return min(float32(contentMaxWidth), size.Get().Width-48) }),
			style.MaxHeight(func() float32 { return size.Get().Height - 48 }),
		)
		if panelHeight < 0 {
			panel.Style(style.Height(func() float32 { return size.Get().Height - 48 }))
		} else if panelHeight > 0 {
			panel.Style(style.Height(func() float32 { return min(panelHeight, size.Get().Height-48) }))
		}
		content(visible)
	})
}

// paletteRow is one command as the palette shows it: a stable key the list
// and the highlight can be held by, plus the command itself.
type paletteRow struct {
	Key string
	Command
}

// paletteGroup is one heading of the palette with the rows under it. The
// title travels with the rows rather than being looked up by position
// afterwards: a query that empties a group drops it, and the group after it
// must not inherit its heading.
type paletteGroup struct {
	Title string
	Rows  []paletteRow
}

// paletteGroupRows are the commands fx would let this window run, in groups,
// filtered by the query. A group with nothing left in it disappears rather
// than leaving an empty heading behind.
func paletteGroupRows(h Host, query string) []paletteGroup {
	q := strings.ToLower(strings.TrimSpace(query))
	groups := []paletteGroup{
		{Title: "Project & agent", Rows: paletteRows(h, q, "cmd:", Commands[:projectAgentCommands])},
		{Title: "View", Rows: paletteRows(h, q, "cmd:", Commands[projectAgentCommands:])},
	}
	out := make([]paletteGroup, 0, len(groups))
	for _, g := range groups {
		if len(g.Rows) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// paletteCount is how many rows all the groups hold together, which is what
// the highlight moves through and what tells an empty query's list from a
// query that matched nothing.
func paletteCount(groups []paletteGroup) int {
	n := 0
	for _, g := range groups {
		n += len(g.Rows)
	}
	return n
}

// paletteHighlighted resolves the flat row index the arrows move through back
// to the row a group holds, heading by heading.
func paletteHighlighted(groups []paletteGroup, index int) (paletteRow, bool) {
	if index < 0 {
		return paletteRow{}, false
	}
	for _, g := range groups {
		if index < len(g.Rows) {
			return g.Rows[index], true
		}
		index -= len(g.Rows)
	}
	return paletteRow{}, false
}

// paletteListMax caps the palette's list so the sheet stays a sheet: about
// 70% of the window, with the field above it and the key hints below both
// left in place while the list scrolls.
func paletteListMax(height float32) float32 {
	return min(float32(340), max(float32(120), height*0.7-90))
}

func paletteRows(h Host, query, prefix string, cmds []Command) []paletteRow {
	rows := make([]paletteRow, 0, len(cmds))
	for _, cmd := range cmds {
		if !commandAvailable(h, cmd) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(cmd.Label), query) {
			continue
		}
		rows = append(rows, paletteRow{Key: prefix + cmd.ID, Command: cmd})
	}
	return rows
}

// commandPalette is the ⌘K sheet: every command this window may run, a few
// keystrokes away. The field, the list and the key hints are one panel (§4.6)
// rather than a list floating over one: the panel is one width, the list
// scrolls inside it, and the arrows belong to the field that has the focus.
//
// The keys are the shell's rather than a widget's because the widget a list
// of choices comes from — a combobox — shows its choices in a popup of its
// own, sized to its anchor and hung over the window. A command palette is one
// surface with a list in it, so the shell does the four keys itself.
func paletteGroupsEqual(a, b []paletteGroup) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Title != b[i].Title || len(a[i].Rows) != len(b[i].Rows) {
			return false
		}
		for j := range a[i].Rows {
			if a[i].Rows[j] != b[i].Rows[j] {
				return false
			}
		}
	}
	return true
}

func commandPalette(read func() Host, sh *ShellState, colors func() Palette) {
	windowSize := ui.Current().Size()
	query := ui.NewSignal(sh.PaletteQuery)
	highlight := ui.NewSignal(sh.PaletteHighlight)
	groups := ui.NewMemoFunc(func() []paletteGroup { return paletteGroupRows(read(), query.Get()) }, paletteGroupsEqual)
	count := ui.NewMemo(func() int { return paletteCount(groups.Get()) })
	visibleRows := make(map[int]ui.Element)
	setHighlight := func(i int, reveal bool) {
		sh.PaletteHighlight = i
		highlight.Set(i)
		if item, ok := visibleRows[i]; ok && reveal {
			item.ScrollIntoView(ui.ScrollIntoViewOptions{})
		}
	}
	drawSheet(sh.paletteOpen, colors, "Command palette", 0, func(open *ui.Signal[bool]) {
		run := func(cmd Command) {
			runCommand(read(), sh, cmd)
			open.Set(sh.PaletteOpen)
			if cmd.ID == "toggle-sidebar" || cmd.ID == "ask" {
				sh.requestRefresh()
			}
		}
		ui.Column().Style(style.Width(style.Fill)).Children(func() {
			ui.TextInputBase(query).Placeholder("Search commands…").
				OnChange(func() {
					sh.PaletteQuery = query.Peek()
					setHighlight(min(0, count.Get()-1), false)
				}).
				OnSubmit(func() {
					if row, ok := paletteHighlighted(groups.Get(), highlight.Peek()); ok {
						run(row.Command)
					}
				}).
				Label("Search commands").Style(style.FontSize(TypeTitle), style.Padding(Space6, panelPad), style.Radius(RadiusNone), style.BorderColor(func() style.Color { return colors().Hairline }), style.Background(func() style.Color { return colors().Window }), style.Width(style.Fill), style.BorderWidth(0, 0, 1, 0)).
				AutoFocus().
				OnShortcut(0, ui.KeyDown, func() {
					if n := count.Get(); n > 0 {
						setHighlight(min(highlight.Peek()+1, n-1), true)
					}
				}).
				OnShortcut(0, ui.KeyUp, func() {
					setHighlight(max(highlight.Peek()-1, -1), true)
				})

			ui.Show(func() bool { return count.Get() == 0 }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(Space10, panelPad)).Children(func() {
					ui.Text("No matching command").Style(style.FontSize(TypeInput), style.TextColor(func() style.Color { return colors().InkMuted }))
				})
			}, func() {
				ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(func() float32 {
					return paletteListMax(windowSize.Get().Height)
				})).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(Space3), style.Gap(Space1)).Children(func() {
						ui.Dynamic(func() {
							p := colors()
							index := 0
							for _, group := range groups.Get() {
								ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, panelPad, Space2, panelPad), style.Align(style.Center)).Children(func() {
									labelText(group.Title, p.InkMuted)
									ui.Box().Style(style.Grow(1), style.MinWidth(0))
									mono(ui.Text(itoa(len(group.Rows)))).Style(style.FontSize(TypeBadge), style.TextColor(p.Accent))
								})
								for _, row := range group.Rows {
									i := index
									index++
									item := ui.Row().Key(row.Key).Label(row.Label).
										Style(style.Width(style.Fill), style.Padding(Space4, panelPad), style.Radius(RadiusChip), style.Align(style.Center), style.Gap(Space5)).
										OnClick(func() { run(row.Command) }).
										OnHover(func(in bool) {
											if in {
												setHighlight(i, false)
											}
										})
									visibleRows[i] = item
									ui.OnCleanup(func() {
										if visibleRows[i] == item {
											delete(visibleRows, i)
										}
									})
									stateSurfaceWhen(item, p, func() bool { return i == highlight.Get() })
									item.Children(func() {
										ui.Icon(row.Icon).Style(style.FontSize(IconLarge), style.TextColor(func() style.Color {
											if i == highlight.Get() {
												return p.Accent
											}
											return p.InkMuted
										}))
										ui.Text(row.Label).Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.SingleLine(true))
										ui.Box().Style(style.Grow(1), style.MinWidth(0))
										if row.Hint != "" {
											mono(ui.Text(row.Hint)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkFaint))
										}
										ui.Show(func() bool { return i == highlight.Get() }, func() {
											ui.Icon(IconReturn).Label("Run selected command").Style(style.FontSize(IconCompact), style.TextColor(p.Accent))
										})
									})
								}
							}
						})
					})
				})
			})
			ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, panelPad), style.Align(style.Center), style.Background(func() style.Color { return colors().Surface }), style.BorderColor(func() style.Color { return colors().Hairline }), style.BorderWidth(1, 0, 0, 0)).Label("Command palette footer").
				Children(func() {
					ui.Box().Style(style.Grow(1), style.MinWidth(0))
					mono(ui.Text(func() string { return itoa(count.Get()) + " commands" })).Style(style.FontSize(TypeBadge), style.TextColor(func() style.Color { return colors().InkFaint }))
				})
		})
	})
}

// commandAvailable reports whether this window can actually run a palette
// entry. A command window has no workspace, so it has no model to choose
// and no repository to ask about — and a row that opens nothing is a lie.
func commandAvailable(h Host, cmd Command) bool {
	a := h.Actions
	switch cmd.ID {
	case "toggle-sidebar":
		return !h.CenterOnly
	case "workspace-tools":
		return h.Data.ProjectPath != "" && a.ManageWorkspace != nil
	case "ask":
		return h.Data.ProjectPath != "" && (a.AskAdvanced != nil || a.Ask != nil)
	case "continue-session":
		return h.Data.ProjectPath != "" && len(h.Data.Saved) > 0 && a.RunCommand != nil
	case "draft-pr", "draft-issue", "mcp-list", "show-credits":
		return h.Data.ProjectPath != "" && a.RunCommand != nil
	case "run-doctor", "sign-in", "check-updates":
		return !h.Data.Welcome && paletteAction(a, cmd.ID) != nil
	case "refresh-status":
		return h.Data.ProjectPath != "" && a.RunCommand != nil
	case "focus-attention":
		for _, session := range h.Sessions {
			if session.ID != h.Active && session.Status.NeedsAttention() && a.FocusSession != nil {
				return true
			}
		}
		return false
	default:
		return paletteAction(a, cmd.ID) != nil
	}
}

func paletteAction(a Actions, id string) func() {
	switch id {
	case "open-folder":
		return a.OpenFolder
	case "new-session":
		return a.NewSession
	case "run-doctor":
		return a.RunDoctor
	case "workspace-tools":
		return a.ManageWorkspace
	case "sign-in":
		return a.SignIn
	case "session-settings":
		if a.ChooseConfig != nil {
			return func() { a.ChooseConfig("") }
		}
	case "set-model":
		return a.ChooseModel
	case "paste-image":
		return a.PasteImage
	case "attach-image":
		return a.AttachImage
	case "preferences":
		return a.OpenPreferences
	case "docs":
		return a.OpenDocs
	case "refresh-git":
		return a.RefreshChanges
	case "open-config":
		return a.OpenConfig
	case "check-updates":
		return a.CheckUpdates
	case "review-changes":
		return a.ToggleReview
	case "toggle-console":
		return a.ToggleConsole
	case "session-interrupt":
		return a.InterruptSession
	case "session-rename":
		return a.RenameSession
	case "session-fork":
		return a.ForkSession
	case "session-compact":
		return a.CompactSession
	case "session-continue":
		return a.ContinueSession
	}
	return nil
}

// askDialog is the native front end for fx ask. It keeps the one-shot
// request out of a terminal: the result is parsed from --json and shown here,
// while the prompt and the console stay available for the main conversation.
func askDialog(h Host, sh *ShellState, p Palette, live func() Host) {
	size := ui.Current().Size()
	watchAsk := func() *ShellState {
		if live != nil {
			if shell := live().Shell; shell != nil {
				return shell
			}
		}
		return sh
	}
	askDisabled := func() bool { return watchAsk().AskBusy }
	if sh.AskAccess == "" {
		sh.AskAccess = "auto"
	}
	if sh.AskFast == "" {
		sh.AskFast = "default"
	}
	if sh.AskUltra == "" {
		sh.AskUltra = "default"
	}
	sheetWithClose(&sh.AskOpen, p, "Quick ask", 0, sh.requestRefresh, func(open *ui.Signal[bool]) {

		ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentMaxWidth), style.Background(p.Window), style.Radius(sheetRadius)).
			Children(func() {

				ui.Column().Style(style.Width(style.Fill), style.Padding(Space7, panelPad, Space6, panelPad), style.BorderColor(p.Hairline), style.BorderWidth(0, 0, 1, 0)).
					Children(func() {
						// The title, the fields and Run are the whole
						// explanation; a lede would restate the form.
						sheetTitle("Quick ask", p.InkStrong)
					})

				ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(func() float32 {
					return min(float32(430), max(float32(120), size.Get().Height-230))
				})).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(Space6, panelPad, Space4, panelPad), style.Gap(Space4)).Children(func() {
						field := func(label string, build func()) {
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {

								mono(ui.Text(label)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
								build()
							})
						}
						field("Prompt", func() {

							ui.TextArea(bindFormValue(&sh.AskPrompt)).Lines(2, 5).Label("Prompt").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Model override", func() {

							ui.TextInput(bindFormValue(&sh.AskModel)).Placeholder("provider/model").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Reasoning effort", func() {

							ui.TextInput(bindFormValue(&sh.AskEffort)).Placeholder("auto, minimal, low, medium, high, xhigh").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Additional directories", func() {
							// The format rides in the empty control, where
							// it belongs, instead of a paragraph beside it.

							ui.TextArea(bindFormValue(&sh.AskAddDirs)).Placeholder("one absolute path per line").Lines(1, 3).Label("Additional directories").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Context limit overrides", func() {

							ui.TextArea(bindFormValue(&sh.AskContextLimits)).Placeholder("NAME=BYTES|off, one per line").Lines(1, 3).Label("Context limit overrides").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})
						ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {

							mono(ui.Text("Access")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
							ui.RadioGroup(func() {
								choiceAskAccess := bindFormValue(&sh.AskAccess)

								ui.Radio(choiceAskAccess, "auto", "Auto · rules, then review").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAskAccess, "ask", "Ask in terminal").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAskAccess, "full-access", "Full access").Style(style.FontSize(TypeControl))
							})
						})
						ui.Row().Style(style.Width(style.Fill), style.Gap(Space9)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(Space1)).Children(func() {

								mono(ui.Text("Fast mode")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
								ui.RadioGroup(func() {
									choiceAskFast := bindFormValue(&sh.AskFast)

									ui.Radio(choiceAskFast, "default", "Default").Style(style.FontSize(TypeControl))

									ui.Radio(choiceAskFast, "on", "On").Style(style.FontSize(TypeControl))

									ui.Radio(choiceAskFast, "off", "Off").Style(style.FontSize(TypeControl))
								})
							})
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(Space1)).Children(func() {

								mono(ui.Text("Ultra mode")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
								ui.RadioGroup(func() {
									choiceAskUltra := bindFormValue(&sh.AskUltra)

									ui.Radio(choiceAskUltra, "default", "Default").Style(style.FontSize(TypeControl))

									ui.Radio(choiceAskUltra, "on", "On").Style(style.FontSize(TypeControl))

									ui.Radio(choiceAskUltra, "off", "Off").Style(style.FontSize(TypeControl))
								})
							})
						})
						ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {

							ui.Checkbox(bindFormValue(&sh.AskNoSave), "Do not save this request as a session").Style(style.FontSize(TypeControl)).Disabled(askDisabled)

							ui.Checkbox(bindFormValue(&sh.AskStrict), "Restrict gateway providers to the order below").Style(style.FontSize(TypeControl)).Disabled(askDisabled)

							ui.Checkbox(bindFormValue(&sh.AskNoAdditionalDirs), "Ignore saved additional directories").Style(style.FontSize(TypeControl)).Disabled(askDisabled)
						})
						field("Provider override", func() {

							ui.TextInput(bindFormValue(&sh.AskProvider)).Placeholder("gateway, google, codex, grok").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Config overrides", func() {

							ui.TextArea(bindFormValue(&sh.AskConfig)).Placeholder("key=value, one per line").Lines(1, 3).Label("Config overrides").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("fx timeout (seconds)", func() {

							ui.TextInput(bindFormValue(&sh.AskTimeout)).Placeholder("fx --timeout").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Wait limit (minutes)", func() {

							ui.TextInput(bindFormValue(&sh.AskWaitMinutes)).Placeholder("10").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Provider order (optional, comma-separated)", func() {

							ui.TextInput(bindFormValue(&sh.AskProviderOrder)).Placeholder("gateway-a,gateway-b").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Resume session (last or id, optional)", func() {

							ui.TextInput(bindFormValue(&sh.AskSession)).Placeholder("last").Style(style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("System prompt override (optional)", func() {

							ui.TextArea(bindFormValue(&sh.AskSystem)).Lines(1, 3).Label("System prompt").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})
						field("Image paths (one per line, optional)", func() {

							ui.TextArea(bindFormValue(&sh.AskImages)).Lines(1, 3).Label("Image paths").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(askDisabled)
						})

						ui.Show(func() bool { return watchAsk().AskBusy }, func() {
							ui.Text("Running fx ask…").Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted))
						})
						ui.Show(func() bool { return watchAsk().AskProblem != "" }, func() {
							ui.Text(func() string { return watchAsk().AskProblem }).Style(style.FontSize(TypeControl), style.TextColor(p.Danger)).Selectable()
						})
						ui.Show(func() bool {
							s := watchAsk()
							return s.AskOutput != "" || s.AskMeta != ""
						}, func() {
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
								mono(ui.Text("Result")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
								ui.Show(func() bool { return watchAsk().AskMeta != "" }, func() {
									ui.Text(func() string { return watchAsk().AskMeta }).Style(style.Font(MonoFont), style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
								})
								ui.Show(func() bool { return watchAsk().AskOutput != "" }, func() {
									ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(180)).Children(func() {
										ui.Text(func() string { return watchAsk().AskOutput }).Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.Padding(Space4, Space5), style.Background(p.Sunken)).Selectable()
									})
								})
							})
						})
						ui.Show(func() bool { return watchAsk().AskToolDetails != "" }, func() {
							open := ui.NewSignal(false)
							ui.Button("Tool calls").Style(style.FontSize(TypeControl)).OnClick(func() { open.Set(!open.Peek()) })
							ui.Show(open.Get, func() {
								ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(180)).Children(func() {
									ui.Text(func() string { return watchAsk().AskToolDetails }).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(p.InkMuted)).Selectable()
								})
							})
						})
						ui.DynamicOn(func() uint64 {
							s := watchAsk()
							return s.AskGeneration<<32 | uint64(len(s.AskAgents))
						}, func(uint64) {
							s := watchAsk()
							if len(s.AskAgents) == 0 {
								return
							}
							agentsOpen := ui.NewSignal(s.AskAgentsOpen)
							ui.Watch(agentsOpen.Get, func(value, _ bool) { s.AskAgentsOpen = value })
							ui.Button(fmt.Sprintf("Subagent usage (%d)", len(s.AskAgents))).Style(style.FontSize(TypeControl)).OnClick(func() {
								agentsOpen.Set(!agentsOpen.Peek())
							})
							ui.Show(agentsOpen.Get, func() {
								ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(180)).Children(func() {
									ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
										for _, agent := range s.AskAgents {
											ui.Text(agent.Label+" · "+agent.Value).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted)).Selectable()
										}
									})
								})
							})
						})
					})
				})

				ui.Row().Style(style.Width(style.Fill), style.Padding(Space5, panelPad, Space6, panelPad), style.Gap(Space4), style.Justify(style.End), style.BorderColor(p.Hairline), style.BorderWidth(1, 0, 0, 0)).Children(func() {

					ui.Button("Cancel").Style(style.Padding(Space3, Space7), style.Radius(controlRadius), style.TextColor(p.Ink)).
						Disabled(func() bool { return watchAsk().AskBusy && h.Actions.CancelAsk == nil }).
						OnClick(func() {
							if sh.AskBusy {
								if h.Actions.CancelAsk != nil {
									h.Actions.CancelAsk()
								}
								return
							}
							sh.AskOpen = false
							open.Set(false)
						})

					ui.PrimaryButton("Run").Style(style.Background(p.Ink), style.Padding(Space3, Space7)).Disabled(askDisabled).
						OnClick(func() {
							if sh.AskBusy {
								return
							}
							prompt := strings.TrimSpace(sh.AskPrompt)
							if prompt == "" {
								return
							}
							if h.Actions.AskAdvanced != nil {
								sh.AskBusy = true
								sh.AskProblem = ""
								sh.AskOutput = ""
								sh.AskMeta = ""
								sh.AskToolDetails = ""
								sh.AskAgents = nil
								sh.AskAgentsOpen = false
								sh.requestRefresh()
								h.Actions.AskAdvanced(AskRequest{
									Prompt: prompt, Model: sh.AskModel, Effort: sh.AskEffort,
									Access: sh.AskAccess, Fast: sh.AskFast, Ultra: sh.AskUltra,
									System: sh.AskSystem, ProviderOrder: sh.AskProviderOrder, Provider: sh.AskProvider,
									Config: sh.AskConfig, Timeout: sh.AskTimeout, WaitMinutes: sh.AskWaitMinutes,
									Images:  sh.AskImages,
									Session: sh.AskSession, AddDirs: sh.AskAddDirs, ContextLimits: sh.AskContextLimits,
									Strict: sh.AskStrict, NoSave: sh.AskNoSave,
									NoAdditionalDirs: sh.AskNoAdditionalDirs,
								})
								return
							}
							sh.AskPrompt = ""
							sh.AskOpen = false
							open.Set(false)
							if h.Actions.Ask != nil {
								h.Actions.Ask(prompt)
							}
						})
				})
			})
	})
}

func runCommand(h Host, sh *ShellState, cmd Command) {
	sh.PaletteOpen = false
	if !commandAvailable(h, cmd) {
		return
	}
	switch cmd.ID {
	case "toggle-sidebar":
		sh.SidebarOpen = !sh.SidebarOpen
	case "focus-attention":
		for _, session := range h.Sessions {
			if session.ID != h.Active && session.Status.NeedsAttention() {
				h.Actions.FocusSession(session.ID)
				return
			}
		}
	case "ask":
		sh.AskOpen = true
	default:
		if h.Actions.RunCommand != nil {
			h.Actions.RunCommand(cmd.ID)
		} else if action := paletteAction(h.Actions, cmd.ID); action != nil {
			action()
		}
	}
}

// PrimaryButton is the neutral primary action; always use it instead of
// ui.PrimaryButton, whose fill follows the system accent.
func PrimaryButton(label string, onClick func()) ui.Element {
	c := ui.Current()

	return ui.PrimaryButton(label).Style(style.Background(palette(c.Theme()).Ink), style.TextColor(palette(c.Theme()).OnInk)).OnClick(onClick)
}

// AppearanceChoices edits the Preferences draft.
func AppearanceChoices(selectedSignal *ui.Signal[prefs.Appearance]) {
	p := themedPalette
	ui.RadioGroup(func() {
		for _, option := range []struct {
			name  string
			value prefs.Appearance
		}{
			{"System", prefs.AppearanceSystem},
			{"Dark", prefs.AppearanceDark},
			{"Light", prefs.AppearanceLight},
			{"Emerald", prefs.AppearanceEmerald},
		} {

			segment := ui.RadioBase(selectedSignal, option.value).Key(option.value).Label(option.name).
				Style(style.Height(26), style.Padding(Space0, ButtonPadX), style.Radius(RadiusControl), style.Align(style.Center), style.Justify(style.Center))

			stateSurfaceWhen(segment, p, func() bool { return selectedSignal.Get() == option.value }).Children(func() {

				ui.Text(option.name).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.SingleLine(true))
			})
		}
	}).Style(style.Direction(style.Horizontal), style.Gap(Space1), style.Padding(Space1), style.Radius(RadiusBubble), style.Background(p.Sunken), style.NoShrink(true)).Label("Theme")
}

func CenterPage(index, title, subtitle string, primaryLabel string, onPrimary func()) {
	CenterSteps(index, title, subtitle, nil, primaryLabel, onPrimary, nil)
}

// CenterSteps renders a center page with an optional setup
// checklist (the setup screen) and optional secondary rows.
func CenterSteps(index, title, subtitle string, steps []Step, primaryLabel string, onPrimary func(), secondary []struct {
	Label   string
	OnClick func()
}) {
	c := ui.Current()
	p := palette(c.Theme())

	height := c.Size().Get().Height
	ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		// FillWidth capped at contentMaxWidth: a fixed 560 column overflows
		// its parent in a narrow window, as the first real run showed.

		ui.Column().Style(style.Width(style.Fill), style.MinHeight(max(0, height-titleBarHeight-statusBarHeight)), style.Align(style.Center), style.Justify(style.Center), style.Padding(Space16, Space12)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentMaxWidth), style.Gap(Space6), style.Align(style.Start)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(Space4)).Children(func() {

					ui.Row().Style(style.Width(30), style.Height(30), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Edge)).Children(func() {

						ui.Text(brand.Monogram).Style(style.Font(MonoFont), style.FontSize(TypeInput), style.FontWeight(600), style.TextColor(p.InkStrong))
					})

					ui.Text(brand.Name).Style(style.Font(MonoFont), style.FontSize(DisplayTitle), style.FontWeight(600), style.LetterSpacing(-0.6), style.TextColor(p.InkStrong))
					ui.Box().Style(style.Grow(1))
					if index != "" {
						badge(p, index, p.Accent)
					}
				})

				ui.Text(title).Style(style.Font(SansFont), style.FontSize(DisplayTitle), style.FontWeight(500), style.LetterSpacing(-0.6), style.TextColor(p.InkStrong))
				if subtitle != "" {

					ui.Text(subtitle).Style(style.FontSize(TypeTitle), style.TextColor(p.InkMuted))
				}
				if len(steps) > 0 {
					ui.Column().Style(style.Width(style.Fill), style.Padding(Space8, Space0, Space0, Space0)).Children(func() {
						hairlineH(p)
						for i, st := range steps {
							st := st
							numCol := p.InkMuted
							switch st.State {
							case "done":
								numCol = p.OK
							case "active":
								numCol = p.Accent
							case "failed":
								numCol = p.Danger
							}

							ui.Row().Style(style.Width(style.Fill), style.Padding(Space5, Space0), style.Align(style.Center), style.Gap(Space7), style.BorderColor(p.Hairline), style.BorderWidth(0, 0, 1, 0)).
								Children(func() {

									mono(ui.Textf("%02d", i+1)).Style(style.FontSize(TypeLabel), style.TextColor(numCol))

									ui.Text(st.Title).Style(style.FontSize(TypeInput), style.FontWeight(500), style.TextColor(p.InkStrong))
									ui.Box().Style(style.Grow(1))
									if st.Note != "" {

										ui.Text(st.Note).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted), style.SingleLine(true))
									}
								})
						}
					})
				}

				if primaryLabel != "" && onPrimary != nil {

					ui.PrimaryButton(primaryLabel).Style(style.Background(p.Ink), style.TextColor(p.OnInk)).OnClick(onPrimary)
				}
				for _, s := range secondary {
					s := s
					if s.OnClick == nil {
						continue
					}

					ui.Button(s.Label).Style(style.Padding(Space3, Space7), style.Radius(controlRadius), style.TextColor(p.Ink)).OnClick(s.OnClick)
				}
			})
		})
	})
}

// RecentGrid is the picker's list of recent project folders.
func RecentGrid(recents []string, onOpen func(path string)) {
	c := ui.Current()
	p := palette(c.Theme())
	ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentMaxWidth), style.Gap(Space2)).Children(func() {
		for i, path := range recents {
			if i >= 6 {
				break
			}
			path := path

			row := ui.ButtonBase().Key(path).Label("Open recent "+path).Style(style.Width(style.Fill), style.Padding(Space5, Space6), style.Gap(Space5), style.Radius(RadiusChip), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline)).Tooltip(ProjectSubtitle(path)).OnClick(func() {
				if onOpen != nil {
					onOpen(path)
				}
			})

			stateSurface(row, p, false)
			row.Children(func() {

				ui.Icon(IconExplorer).Style(style.FontSize(IconXL), style.TextColor(p.InkMuted))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(Space1)).Children(func() {

					ui.Text(filepath.Base(path)).Style(style.FontSize(TypeInput), style.FontWeight(500), style.TextColor(p.InkStrong), style.SingleLine(true))

					mono(ui.Text(ProjectSubtitle(path))).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted), style.SingleLine(true))
				})

				ui.Icon(IconChevron).Style(style.FontSize(IconSmall), style.TextColor(p.InkMuted))
			})
		}
	})
}

func ProjectSubtitle(path string) string {
	if path == "" {
		return ""
	}
	home := os.Getenv("HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home != "" && strings.HasPrefix(path, home) {
		if len(path) > len(home) && path[len(home)] == filepath.Separator {
			rest := path[len(home)+1:]
			if rest != "" && !strings.Contains(rest, "..") && !strings.Contains(rest, "//") && rest[len(rest)-1] != filepath.Separator {
				return "~/" + rest
			}
		}
		rel, err := filepath.Rel(home, path)
		if err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return "~/" + rel
		}
	}
	return path
}
