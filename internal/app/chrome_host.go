package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/brand"
	"fx-desktop/internal/prefs"
)

func (c *Coordinator) recentPaths() []string {
	var paths []string
	for _, e := range c.projects.List() {
		paths = append(paths, e.Path)
	}
	return paths
}

// nativeAction ends the surface frame before running an effect that can
// open a window, await a native dialog or report a launch error. OnClick
// runs after the view builds, but is still inside the native draw callback.
func nativeAction(action func()) func() {
	return func() { mygo.App.WhenReady(action) }
}

func (c *Coordinator) chromeActions(parent *mygo.Window) chrome.Actions {
	return chrome.Actions{
		OpenFolder:  func() { c.pickFolder(parent) },
		OpenProject: func(path string) { mygo.App.WhenReady(func() { c.OpenProject(path) }) },
		// Revealing the current folder is not a workspace switch: it opens
		// Finder (or the platform file manager) without touching the ACP
		// session, drafts or running work.
		OpenInFileManager: func(path string) {
			mygo.App.WhenReady(func() { c.openInFileManager(path) })
		},
		OpenPreferences: nativeAction(c.showPreferences),
		OpenDocs:        nativeAction(openDocs),
		OpenConfig:      nativeAction(c.openFxConfig),
		RunDoctor:       nativeAction(func() { c.openCommandSession("fx doctor", "", "doctor") }),
		SignIn:          nativeAction(func() { c.signIn(nil) }),
		CheckUpdates:    nativeAction(c.checkUpdates),
	}
}

func openDocs() {
	if err := mygo.Shell.OpenExternal("https://fx.sh/docs"); err != nil {
		mygo.Dialog.Error("Documentation", err.Error())
	}
}

// openInFileManager reveals a workspace folder in Finder or the platform's
// file manager. It only validates and opens the path: unlike OpenProject it
// never starts, resumes or switches a session.
func (c *Coordinator) openInFileManager(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	target, err := resolveFileManagerPath(path)
	if err != nil {
		mygo.Dialog.Error("Open folder", "The folder is no longer available:\n"+target)
		return
	}
	if err := mygo.Shell.OpenPath(target); err != nil {
		mygo.Dialog.Error("Open folder", "Could not open the folder:\n"+target)
	}
}

// resolveFileManagerPath expands the "~" form used by the UI and checks that
// the target is still a directory before the file manager is asked to open it.
func resolveFileManagerPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("no folder")
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return path, err
		}
		if path == "~" {
			path = home
		} else {
			path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
		}
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return path, err
	}
	if !info.IsDir() {
		return path, fmt.Errorf("%s is not a folder", path)
	}
	return path, nil
}

// signIn opens the generic CLI flow outside an ACP challenge.
// A project window gets that flow in its console drawer, where the login can
// actually be typed into (§4.7); a window with no session to hang a drawer on
// gets a command window, as every command did before.
func (c *Coordinator) signIn(s *ProjectWindow) {
	if s != nil && s.project != "" {
		c.consoleIn(s, "fx login", "login")
		return
	}
	c.openCommandSession("fx login", "", "login")
}

type actionsCacheKey struct {
	valid              bool
	parent             *mygo.Window
	chat               *chatSession
	term               bool
	hasProject         bool
	canTakeImages      bool
	canInterrupt       bool
	canCompact         bool
	canRename, canFork bool
	canContinue        bool
	canChooseConfig    bool
	canChooseModel     bool
	notRepo            bool
}

// sessionActions extends the shared actions with the ones only a project
// session offers: new sessions, palette dispatch, commits, slash commands
// typed into the terminal, and the fx launch options.
func (c *Coordinator) sessionActions(s *ProjectWindow) chrome.Actions {
	parent := s.winSnapshot()
	key := actionsCacheKey{
		valid:      true,
		parent:     parent,
		chat:       s.chat,
		term:       s.term != nil,
		hasProject: s.project != "",
	}
	if s.chat != nil {
		s.chat.mu.Lock()
		key.canTakeImages = s.chat.images
		key.canInterrupt = s.chat.busy && !s.chat.stopping && s.chat.client != nil
		key.canRename = !s.chat.forking && s.chat.renameAdvertised && s.chat.ready && !s.chat.busy && !s.chat.configuring
		key.canFork = s.chat.ready && !s.chat.stopping && !s.chat.forkAfter && !s.chat.forking && !s.chat.compacting && !s.chat.configuring && s.chat.sessionID != ""
		key.canCompact = !s.chat.forking && s.chat.compactAdvertised && s.chat.ready && !s.chat.busy && !s.chat.stopping && !s.chat.compacting && s.chat.client != nil && s.chat.sessionID != ""
		key.canContinue = !s.chat.ready && !s.chat.busy && s.chat.resumableSessionIDLocked() != "" && s.chat.problem != ""
		if s.chat.ready && !s.chat.busy && !s.chat.configuring && len(s.chat.configs) > 0 {
			key.canChooseConfig = true
			for _, opt := range s.chat.configs {
				if opt.ID == "model" && len(opt.Options) > 0 {
					key.canChooseModel = true
					break
				}
			}
		}
		s.chat.mu.Unlock()
	} else if s.term != nil {
		s.mu.Lock()
		key.canInterrupt = !s.exited
		s.mu.Unlock()
	}
	if s.project != "" {
		key.notRepo = s.workspace.state() == chrome.WorkspaceNotRepo
	}
	if s.actionsKey == key {
		return s.actionsCache
	}

	a := c.chromeActions(parent)
	a.NewSession = nativeAction(func() {
		if s.chat != nil {
			s.replaceConversation(nil)
		} else {
			c.showPicker()
		}
	})
	a.RunCommand = func(id string) { mygo.App.WhenReady(func() { c.runCommand(s, id) }) }
	// The palette only offers the attach rows where fx really takes images
	// and there is a native session to send them from: a row that opens
	// nothing is a lie (§A.8).
	if key.canTakeImages {
		a.AttachImage = nativeAction(func() { c.pickImage(s) })
		a.PasteImage = nativeAction(func() { c.pasteImage(s) })
	}
	a.SetAppearance = func(mode string) { c.setAppearance(mode) }
	// The rail raises an already-open session's window in every window kind,
	// command sessions included: the rail is the app's map, not a project
	// affordance.
	a.FocusSession = func(id string) { mygo.App.WhenReady(func() { c.focusSession(id) }) }
	// A command window (fx pr, fx doctor …) has no workspace. Binding the
	// git and fx-session actions here would offer buttons that cannot
	// work; left nil, the rail hides them instead.
	if s.chat != nil {
		if key.canInterrupt {
			a.InterruptSession = s.chat.stopTurn
		}
		if key.canRename {
			a.RenameSession = func() { s.chat.submit("/rename", nil, nil) }
		}
		if key.canFork {
			a.ForkSession = func() { s.chat.requestFork() }
		}
		if key.canCompact {
			a.CompactSession = func() { _ = s.chat.send("/compact", nil, nil, true) }
		}
		if key.canContinue {
			a.ContinueSession = func() { s.continueInterrupted() }
		}
		if key.canChooseConfig {
			a.ChooseConfig = s.openConfig
		}
		if key.canChooseModel {
			a.ChooseModel = func() { s.openConfig("model") }
		}
	} else if s.term != nil && key.canInterrupt {
		a.InterruptSession = func() { s.term.Send([]byte{3}) }
	}
	if s.project == "" {
		s.actionsKey = key
		s.actionsCache = a
		return a
	}
	a.ManageWorkspace = func() { c.openManagement(s) }
	a.OpenHistory = func() { mygo.App.WhenReady(func() { c.openHistory(s) }) }
	a.Commit = nativeAction(func() { c.commitChanges(s) })
	a.RefreshChanges = nativeAction(func() { s.startGitRefresh(true) })
	// The review drawer reads one workspace's tree. A command window has
	// none, so it gets no entry point — not even a status-strip button.
	// A project that is not a git repository has nothing the drawer could
	// ever show either: the rail's Changes line says so, and neither the
	// strip nor the palette offers a dead end. The menu item stays, as the
	// console's does, and opens that same answer.
	if !key.notRepo {
		a.ToggleReview = nativeAction(func() { c.toggleReview(s) })
	}
	a.CloseReview = nativeAction(func() { c.closeReview(s) })
	a.SelectChange = func(path string) { mygo.App.WhenReady(func() { c.selectChange(s, path) }) }
	// The right rail's Files tab browses this window's workspace. It is
	// wired here rather than in chromeActions because its rows name a
	// workspace path: a command window has none to show.
	a.ToggleFileDir = func(path string) { c.toggleFileDir(s, path) }
	a.OpenFile = func(path string) { c.openFileWithDefaultApp(s, path) }
	a.OpenFileInEditor = func(path string) { c.openFileInTextEditor(s, path) }
	a.ToggleFileSort = func() { c.reloadFiles(s, true) }
	a.RefreshFiles = func() { c.refreshFiles(s) }
	a.ToggleInspector = func() { c.toggleInspector(s) }
	// The console belongs to a project window: it is where the runs that
	// need the workspace (fx doctor, fx pr, fx login) report back (§4.7).
	a.OpenConsoleShell = nativeAction(func() { c.openConsoleShell(s) })
	a.ToggleConsole = nativeAction(func() { c.toggleConsole(s) })
	a.SelectConsole = func(id uint64) { mygo.App.WhenReady(func() { c.selectConsole(s, id) }) }
	a.CloseConsoleRun = func(id uint64) { mygo.App.WhenReady(func() { c.closeConsoleRun(s, id) }) }
	// The CLI that signs in runs in the drawer too, so the sign-in the
	// conversation offers is the one the console can carry.
	a.SignIn = nativeAction(func() { c.signIn(s) })
	a.ResumeSession = func(id, workspace string) { c.sessionManagement(s).Resume(id, workspace) }
	a.Ask = func(prompt string) {
		mygo.App.WhenReady(func() { c.consoleIn(s, "fx ask", "ask", prompt) })
	}
	a.AskAdvanced = func(req chrome.AskRequest) {
		mygo.App.WhenReady(func() { c.runAsk(s, req) })
	}
	a.CancelAsk = func() {
		mygo.App.WhenReady(func() { c.cancelAsk(s) })
	}
	// The picker belongs to the conversation, so opening it is UI state and
	// not a session call: the strip and the palette must open the same panel
	// rather than keep one each.
	a.StageAll = nativeAction(func() { c.stageAll(s) })
	s.actionsKey = key
	s.actionsCache = a
	return a
}

// openConfig keeps palette configuration and inline configuration on one state.
// An empty id opens the complete list, including the hidden permission mode.
func (s *ProjectWindow) openConfig(configID string) {
	s.chatUI.AdvancedOpen = false
	s.chatUI.ConfigListOpen = configID == ""
	s.chatUI.ConfigOpen = configID
	s.chatUI.ConfigQuery = ""
	s.invalidate()
}

// setAppearance persists the appearance choice and repaints every live
// window so the change is visible immediately.
func (c *Coordinator) setAppearance(mode string) {
	switch mode {
	case "System":
		c.prefs.Appearance = prefs.AppearanceSystem
	case "Dark":
		c.prefs.Appearance = prefs.AppearanceDark
	case "Light":
		c.prefs.Appearance = prefs.AppearanceLight
	case "Emerald":
		c.prefs.Appearance = prefs.AppearanceEmerald
	default:
		return
	}
	_ = c.prefs.Save()
	c.invalidateFxWindows()
}

// shellFor returns the ShellState a window draws, falling back to the
// picker, welcome and preferences windows. It is what lets a menu
// accelerator act on the window that has focus.
// focusAttentionFocused resolves the window an accelerator came from to its
// session, then raises the next session that wants the user.
func (c *Coordinator) focusAttentionFocused(w *mygo.Window) {
	c.focusNextAttention(c.sessionForWindow(w))
}

func (c *Coordinator) shellFor(w *mygo.Window) *chrome.ShellState {
	sh, _ := c.shellTargetFor(w)
	return sh
}

func (c *Coordinator) shellTargetFor(w *mygo.Window) (*chrome.ShellState, *mygo.Window) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w != nil {
		for _, s := range c.sessions {
			if s.winSnapshot() == w {
				return &s.shell, w
			}
		}
	}
	if c.pickerWin != nil && w == c.pickerWin {
		return &c.pickerState.shell, c.pickerWin
	}
	if c.welcomeWin != nil && w == c.welcomeWin {
		return &c.welcomeState.shell, c.welcomeWin
	}
	if c.prefsWin != nil && w == c.prefsWin {
		return &c.prefsShell, c.prefsWin
	}
	// No window identified (or the shortcut arrived without one): act on
	// the frontmost session rather than doing nothing.
	for _, s := range c.sessions {
		if win := s.winSnapshot(); win != nil && !win.IsDestroyed() {
			return &s.shell, win
		}
	}
	if len(c.sessions) > 0 {
		return &c.sessions[0].shell, c.sessions[0].winSnapshot()
	}
	return nil, nil
}

func (c *Coordinator) toggleSidebar(w *mygo.Window) {
	sh, target := c.shellTargetFor(w)
	if sh == nil {
		return
	}
	sh.SidebarOpen = !sh.SidebarOpen
	c.invalidateWin(target)
}

func (c *Coordinator) openPalette(w *mygo.Window) {
	sh, target := c.shellTargetFor(w)
	if sh == nil {
		return
	}
	// A fresh ⌘K starts from every command rather than from whatever was
	// typed last time: the palette is a launcher, not a sticky search box.
	// The rule lives in chrome so that the magnifier obeys it too.
	chrome.OpenPalette(sh)
	c.invalidateWin(target)
}

func (c *Coordinator) invalidateWin(w *mygo.Window) {
	if w == nil || w.IsDestroyed() {
		return
	}
	switch w {
	case c.pickerWin:
		c.pickerRefresh.publish()
	case c.welcomeWin:
		c.welcomeRefresh.publish()
	case c.prefsWin:
		c.prefsRefresh.publish()
	default:
		for _, session := range c.sessionsSnapshot() {
			if session.winSnapshot() == w {
				session.invalidate()
				return
			}
		}
	}
}

func (c *Coordinator) runCommand(s *ProjectWindow, id string) {
	switch id {
	case "workspace-tools":
		c.openManagement(s)
	case "open-folder":
		c.pickFolder(s.winSnapshot())
	case "new-session":
		if s.chat != nil {
			s.replaceConversation(nil)
		} else {
			c.showPicker()
		}
	case "continue-session":
		s.mu.Lock()
		var latest FxSession
		for _, saved := range s.saved {
			if latest.ID == "" || saved.UpdatedAtMS > latest.UpdatedAtMS {
				latest = saved
			}
		}
		s.mu.Unlock()
		if latest.ID != "" {
			c.sessionManagement(s).Resume(latest.ID, latest.WorkspaceRoot)
		}
	case "ask":
		s.shell.AskOpen = true
		s.invalidate()
	case "session-settings":
		if s.chat != nil {
			s.openConfig("")
		}
	case "set-model":
		if s.chat != nil {
			s.openConfig("model")
		}
	case "draft-pr":
		c.openManagementPage(s, "GitHub")
		s.shell.Tools.GitHub.Kind = "pr"
	case "draft-issue":
		c.openManagementPage(s, "GitHub")
		s.shell.Tools.GitHub.Kind = "issue"
	case "show-credits":
		c.openManagementPage(s, "Account")
		c.runManagement(s, "credits")
	case "mcp-list":
		c.openManagementPage(s, "MCP")
		c.runManagement(s, "mcp-list")
	case "run-doctor":
		if s.project == "" {
			c.openCommandSession("fx doctor", "", "doctor")
			return
		}
		c.openManagementPage(s, "Details")
		c.runManagement(s, "doctor")
	case "toggle-console":
		c.toggleConsole(s)
	case "sign-in":
		// The palette offers the general account picker.
		c.signIn(s)
	case "attach-image":
		c.pickImage(s)
	case "paste-image":
		c.pasteImage(s)
	case "check-updates":
		c.checkUpdates()
	case "open-config":
		c.openFxConfig()
	case "preferences":
		c.showPreferences()
	case "docs":
		openDocs()
	case "refresh-git":
		s.startGitRefresh(true)
	case "review-changes":
		c.toggleReview(s)
	case "session-interrupt":
		// Ctrl-C, as typed in the terminal: fx owns what it interrupts.
		if s.chat != nil {
			s.chat.stopTurn()
		} else if s.term != nil {
			s.term.Send([]byte{0x03})
		}
	case "session-rename":
		if s.chat != nil {
			s.chat.submit("/rename", nil, nil)
		}
	case "session-fork":
		if s.chat != nil {
			s.chat.requestFork()
		}
	case "session-compact":
		if s.chat != nil {
			_ = s.chat.send("/compact", nil, nil, true)
		}
	case "session-continue":
		s.continueInterrupted()
	case "refresh-status":
		s.startFxRefresh()
	case "focus-attention":
		c.focusNextAttention(s)
	}
}

// commitChanges stages the working tree and commits it with the message
// typed in the changes panel.
//
// Two things matter here beyond the git calls themselves. First, `git add
// -A` stages everything in the tree, so it is a human-in-the-loop action:
// the user confirms before anything is staged. Second, git runs off the UI
// thread — a 30s commit must not freeze the window — and reports back
// through the app loop, where alone a dialog may be shown.
func (c *Coordinator) commitChanges(s *ProjectWindow) {
	if s.shell.GitWriteBusy {
		return
	}
	draft := s.shell.CommitMsg
	msg := strings.TrimSpace(draft)
	if msg == "" {
		mygo.Dialog.Error("Commit", "Write a commit message first")
		return
	}
	git, _ := s.workspace.gitSnapshot()
	detail := "This stages every change in the working tree and commits it."
	if git != nil && !git.ListTruncated && len(git.Changes) > 0 {
		detail = fmt.Sprintf("This stages all %d changed file(s) and commits them.", len(git.Changes))
	}
	s.shell.GitWriteBusy = true
	s.invalidate()
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:        s.winSnapshot(),
		Type:          mygo.MessageQuestion,
		Title:         "Commit",
		Message:       "Stage everything and commit?",
		Detail:        detail,
		Buttons:       []string{"Commit", "Cancel"},
		DefaultButton: 1, CancelButton: 1,
	})
	if err != nil || res.Button != 0 {
		s.shell.GitWriteBusy = false
		s.invalidate()
		return
	}
	go func() {
		out, err := runGitCommand(s.lifetime(), s.project, "add", "-A")
		if err == nil {
			out, err = runGitCommand(s.lifetime(), s.project, "commit", "-m", msg)
		}
		finalOut, finalErr := out, err
		s.dispatch(func() {
			s.shell.GitWriteBusy = false
			s.startGitRefresh(false)
			s.invalidate()
			if finalErr != nil {
				mygo.Dialog.Error("Commit", firstLineWith(finalOut, finalErr.Error()))
				return
			}
			if s.shell.CommitMsg == draft {
				s.shell.CommitMsg = ""
				s.invalidate()
			}
		})
	}()
}

// runGitCommand runs one git command with a bounded lifetime. It never runs on
// the UI thread.
func runGitCommand(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, err
	}
	return out, err
}

// stageAll stages the working tree without committing.
//
// `git add -A` is recoverable (a reset undoes it), so it sits one rung
// below the irreversible actions — but it still stages everything, so it
// asks first rather than silently restaging files the user had kept out.
func (c *Coordinator) stageAll(s *ProjectWindow) {
	if s.shell.GitWriteBusy {
		return
	}
	git, _ := s.workspace.gitSnapshot()
	detail := "Every change in the working tree will be staged."
	if git != nil && !git.ListTruncated && len(git.Changes) > 0 {
		detail = fmt.Sprintf("All %d changed file(s) will be staged.", len(git.Changes))
	}
	s.shell.GitWriteBusy = true
	s.invalidate()
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:        s.winSnapshot(),
		Type:          mygo.MessageQuestion,
		Title:         "Stage all",
		Message:       "Stage every change?",
		Detail:        detail,
		Buttons:       []string{"Stage", "Cancel"},
		DefaultButton: 1, CancelButton: 1,
	})
	if err != nil || res.Button != 0 {
		s.shell.GitWriteBusy = false
		s.invalidate()
		return
	}
	go func() {
		out, err := runGitCommand(s.lifetime(), s.project, "add", "-A")
		finalOut, finalErr := out, err
		s.dispatch(func() {
			s.shell.GitWriteBusy = false
			s.startGitRefresh(false)
			s.invalidate()
			if finalErr != nil {
				mygo.Dialog.Error("Stage all", firstLineWith(finalOut, finalErr.Error()))
				return
			}
		})
	}()
}

// firstLine reports the first line of a command's output as a dialog
// message. The fallback is supplied by the caller: a command that printed
// nothing must still say which command failed rather than guess.
func firstLine(b []byte) string {
	return firstLineWith(b, "git failed")
}

func firstLineWith(b []byte, fallback string) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		s = fallback
	}
	return s
}

func (c *Coordinator) sidebarData(project string, welcome *welcomeModel) chrome.SidebarData {
	d := chrome.SidebarData{
		ProjectPath: project,
		FxVersion:   c.fxVersionSnapshot(),
		Recent:      c.recentPaths(),
	}
	if welcome != nil {
		d.Welcome = true
		d.WelcomeBusy = welcome.busy
		d.WelcomeText = welcome.status
		d.OnInstall = func() {
			welcome.busy = true
			welcome.status = "Downloading…"
			go c.runInstall()
		}
	}
	return d
}

// sessionData feeds the rail: the workspace's changes from git, fx's saved
// conversations, and the models the session can switch to.
func (c *Coordinator) sessionData(s *ProjectWindow) chrome.SidebarData {
	d := chrome.SidebarData{
		ProjectPath: s.project,
		FxVersion:   c.fxVersionSnapshot(),
		Recent:      c.recentPaths(),
	}
	git, gitErr, snap := s.workspace.gitView()
	d.GitSnap = snap
	if git != nil {
		d.Changes = git.Changes
		d.ChangesIncomplete = git.incomplete()
	}
	d.Workspace = workspaceState(git, gitErr)
	now := time.Now()
	s.mu.Lock()
	for _, x := range s.saved {
		d.Saved = append(d.Saved, chrome.SavedSession{
			ID:        x.ID,
			Title:     x.Title,
			When:      relTime(x.UpdatedAtMS, now),
			Turns:     x.HistoryLen,
			Active:    false,
			Workspace: x.WorkspaceRoot,
		})
	}
	s.mu.Unlock()
	if s.chat != nil {
		id := s.chat.status().SessionID
		for i := range d.Saved {
			d.Saved[i].Active = d.Saved[i].ID == id
		}
	}
	return d
}

// focusSession raises an open session's window. The shell keeps one window
// per session, so "focus" is a raise: the rail's active row is the window
// that already has focus.
func (c *Coordinator) focusSession(id string) {
	for _, s := range c.sessionsSnapshot() {
		if s.railID() != id {
			continue
		}
		if w := s.winSnapshot(); w != nil && !w.IsDestroyed() {
			w.Show()
			w.Focus()
		}
		return
	}
}

// focusNextAttention raises the top-most session that wants the user, which
// is what ⌘] and the palette's "Focus next session needing you" promise.
func (c *Coordinator) focusNextAttention(current *ProjectWindow) {
	active := ""
	if current != nil {
		active = current.railID()
	}
	for _, sum := range c.sessionSummaries() {
		if !sum.Status.NeedsAttention() || sum.ID == active {
			continue
		}
		c.focusSession(sum.ID)
		return
	}
}

func sessionTitle(project string) string {
	base := filepath.Base(project)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return brand.Name
	}
	return brand.Name + " — " + base
}

func (c *Coordinator) newSession(w *mygo.Window) {
	for _, s := range c.sessionsSnapshot() {
		if w != nil && s.winSnapshot() == w && s.chat != nil {
			s.replaceConversation(nil)
			return
		}
	}
	c.showPicker()
}
