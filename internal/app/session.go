package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	sizing "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/app/presenter"
	"fx-desktop/internal/prefs"
)

// ProjectWindow is one window of the app. It owns a window handle, a workspace and
// (for a project window) one live conversation; each of those has its own
// generation, so a late result from an older workspace, conversation or
// history query can never be published as if it were current (§4.4).
type ProjectWindow struct {
	drafts      *draftSlot
	viewRefresh viewRefresh
	// toolsJob is true while a Workspace tools mutation (an fx command that
	// changes something) is running. It is read and written on the app loop.
	// The sheet's Busy flag alone is not enough: it is also set by reads,
	// which closing the sheet cancels.
	toolsJob     bool
	pickingImage bool
	// projectInfo identifies the project folder as it was when the window
	// opened. It is set once, before the window is registered, and lets
	// sessionFor recognise the folder under another spelling without reading
	// this window's volume again. Nil means the identity is unknown and the
	// window is matched by its path alone.
	projectInfo os.FileInfo

	// windowID names this window for the lifetime of the app. It is assigned
	// on the app loop and never reused, so a queued closure that names a
	// window cannot reach a different one.
	windowID uint64
	// ctx is the window's lifetime. Every background task — history, git,
	// files, fx queries, submit preparation — derives from it, so closing
	// the window cancels them all instead of leaving each to invent its own
	// scope.
	ctx    context.Context
	cancel context.CancelFunc
	// swap serializes conversation replacement and owns the conversation
	// generation and the process barrier (§B1, §B4).
	swap conversationSwap
	// loop is the app loop a test owns. When nil, dispatch uses the toolkit's
	// loop (or runs inline for a window that has none); a test sets it to a
	// queue it drains itself, so "UI work happens on one goroutine" is a
	// property the test can actually observe rather than inherit from the
	// inline fallback (§2.1).
	loop func(func())
	// confirmContinue answers the dialog that keeps an unsent draft and a
	// paused queue when an interrupted turn is continued. Nil uses the
	// native dialog. A test supplies the answer.
	confirmContinue func(message string) bool
	// confirmRecoverMissingDir answers the dialog that offers to resume a
	// saved session whose original workspace disappeared inside the current
	// project. Nil uses the native dialog.
	confirmRecoverMissingDir func(original, current, message string) bool
	// draftVersion names submissions; draftRevision counts composer edits and
	// draftSeen is the text the last count was taken at (§B5). App loop only,
	// like chatUI.
	draftVersion  uint64
	draftRevision uint64
	draftSeen     string
	// draftEditGen counts every actual composer change — text or
	// attachments — and invalidates a draft restore queued before it. It is
	// deliberately separate from draftRevision, which tracks text ownership
	// for submissions: adding an image must not keep sent text in the field.
	draftEditGen    uint64
	preparing       *submitRequest
	conversationKey uint64
	// chatRevision follows chat and shell view publishes for conversation projections.
	chatRevision func() uint64
	actionsKey   actionsCacheKey
	actionsCache chrome.Actions
	convCache    convHostCache
	coord        *Coordinator
	appearance   terminalAppearance
	// win is assigned by the app loop and read by terminal callbacks that
	// run on their own goroutine, so it carries a lock of its own. It is
	// deliberately not guarded by mu: sessionData holds mu while it reads
	// the window list, which would deadlock.
	winMu sync.Mutex
	win   *mygo.Window

	chat    *chatSession
	chatUI  chrome.ConversationState
	term    *terminal.Terminal
	project string
	// attachmentSeq names the composer's attachments. It is only touched on
	// the app loop, alongside chatUI.
	attachmentSeq uint64
	// images are the attachment reads this window started and has not
	// published yet. A conversation swap or a close retires them, so a result
	// that arrives later is not attached to another draft (N1).
	images []*imageBatch
	// imageBudget is how much decoded image memory this window holds at once
	// and how many images it decodes in parallel (R5). Every batch, the
	// clipboard paste included, shares this one budget: per-batch accounting
	// cannot bound the window.
	imageBudget imageDecodeBudget
	// imagePending is the window's admission for the compressed bytes of
	// images that are being added: the files a batch is reading, the clipboard
	// bytes a paste holds, and the reads waiting to be adopted. It sits in
	// front of imageBudget, so several drops share one ceiling instead of
	// each taking a batch's worth (S5).
	imagePending imagePendingBudget
	// console is the command drawer this window owns (§4.7). It is app-loop
	// state, like chatUI: a terminal's goroutine reports to it by asking the
	// app to run the change.
	console consoleController
	// scopes holds one cancellable child of ctx per feature (git, history,
	// fx queries, review, …), so a newer query retires the older one.
	scopes featureScopes
	// title is the command session's window title (fx doctor, fx ask …). A
	// project session leaves it empty and derives its name from the path.
	title string
	shell chrome.ShellState
	// historyDelete is the History deletion this window is running. It
	// outlives the panel's own state, which is rebuilt on every open.
	historyDelete historyDeleteGate

	started time.Time
	model   string

	mu    sync.Mutex
	fx    *FxStatus
	usage *FxUsage
	perms *FxPermissions
	saved []FxSession
	// fxGen names the newest fx status/usage/permission read; savedGen names
	// the newest read that may write `saved`, whichever feature started it.
	// A feature's cancel retires the command, but a result already computed
	// still arrives — the generation is the admission check, and it lives
	// beside the state it publishes (N4).
	fxGen     uint64
	savedGen  uint64
	attention bool
	exited    bool
	exitCode  int
	// workspace is everything read about this window's directory. It has its
	// own lock; the fields above are the window's own facts.
	workspace workspaceController

	stop chan struct{}
}

func (s *ProjectWindow) mountView() {
	shell, shellRevision, chatRevision := s.viewRefresh.bindShell()
	s.chatRevision = chatRevision
	ui.DynamicOn(shell, func(shellKey) {
		snapshot := ui.NewMemoFunc(func() chrome.Host {
			shellRevision()
			return ui.Untrack(s.windowHost)
		}, nil)
		chrome.FrameFrom(snapshot.Get)
	})
}

func (s *ProjectWindow) view() {
	chrome.Frame(s.windowHost())
}

type convHostCache struct {
	ready   bool
	coord   *Coordinator
	chat    *chatSession
	project string
	base    chrome.ConversationHost
}

func (s *ProjectWindow) conversationHostBase(c *Coordinator, chat *chatSession) chrome.ConversationHost {
	if s.convCache.ready && s.convCache.coord == c && s.convCache.chat == chat && s.convCache.project == s.project {
		return s.convCache.base
	}
	project := s.project
	base := chrome.ConversationHost{
		Project:          filepath.Base(project),
		MentionRoot:      project,
		LoadOlderHistory: chat.loadOlderHistory,
		CancelConfig:     chat.cancelConfig,
		ResumeQueued:     s.resumeQueued,
		DiscardQueued:    s.discardQueued,
		SetAdvanced:      chat.setAdvanced,
		SwitchWorkspace:  func() { c.pickFolder(s.winSnapshot()) },
		SignIn:           func() { mygo.App.WhenReady(func() { c.signIn(s) }) },
		AttachFiles:      func(paths []string) { c.attachImageFiles(s, paths) },
		PickImage:        func() { c.pickImage(s) },
		RemoveAttachment: func(id uint64) { c.removeAttachment(s, id) },
		MentionAccepted:  func(path string) { c.recordRecentMention(project, path) },
		OpenMentions:     func() { c.openMentions(s) },
		Send:             s.sendDraft,
		DraftEdited:      s.draftEdited,
		Stop:             chat.stopTurn,
		ChoosePermission: chat.choosePermission,
		AnswerForm:       chat.answerForm,
		SetConfig:        chat.setConfig,
		Changed:          s.invalidate,
	}
	s.convCache = convHostCache{
		ready:   true,
		coord:   c,
		chat:    chat,
		project: project,
		base:    base,
	}
	return base
}

func (s *ProjectWindow) conversationHost() chrome.ConversationHost {
	c := s.coord
	chat := s.chat
	snapshot := chat.snapshotForView()
	mentionFiles, mentionLoading, mentionProblem, mentionEpoch := c.sessionMentionFiles(s)
	mentionRecent, mentionRecentEpoch := c.sessionRecentMentionFiles(s)
	host := s.conversationHostBase(c, chat)
	host.Model = snapshot.Model
	host.Problem = snapshot.Problem
	host.Messages = snapshot.Messages
	host.TranscriptSeq = snapshot.TranscriptSeq
	host.Notices = snapshot.Notices
	host.Ready = snapshot.Ready
	host.Busy = snapshot.Busy
	host.Stopping = snapshot.Stopping
	host.ConfigChanging = snapshot.ConfigChanging
	host.Permission = snapshot.Permission
	host.HasOlderHistory = snapshot.HasOlderHistory
	host.HistoryLoading = snapshot.HistoryLoading
	host.HistoryDamaged = snapshot.HistoryDamaged
	host.HistoryProblem = snapshot.HistoryProblem
	host.HistoryCursorKey = snapshot.HistoryCursorKey
	host.CanSteer = snapshot.Steering
	host.Queued = snapshot.Queued
	host.PausedQueued = snapshot.PausedQueued
	host.Recovery = snapshot.Recovery
	host.Thought = snapshot.Thought
	host.Configs = snapshot.Configs
	host.Modes = snapshot.Modes
	host.Mode = snapshot.Mode
	host.Effort = snapshot.Effort
	host.Fast = snapshot.Fast
	host.Ultra = snapshot.Ultra
	host.AdvancedProblem = snapshot.AdvancedProblem
	host.Auth = s.authNotice()
	host.CanAttach = snapshot.Images
	host.MentionFiles = mentionFiles
	host.MentionLoading = mentionLoading
	host.MentionProblem = mentionProblem
	host.MentionEpoch = mentionEpoch
	host.MentionRecent = mentionRecent
	host.MentionRecentEpoch = mentionRecentEpoch
	host.CanMention = snapshot.Files
	host.Preparing = s.preparingSubmit()
	host.LastUsage = snapshot.lastUsage
	host.ForkPending = snapshot.forkPending
	if snapshot.login != nil {
		host.Auth = chrome.AuthNotice{}
		for _, m := range snapshot.login.methods {
			host.LoginNames = append(host.LoginNames, m.Name)
		}
		host.LoginRunning = snapshot.loginRunning
		host.Login = func(i int) { s.startLogin(chat, snapshot.login, i) }
	}
	if f := snapshot.failed; f != nil {
		host.EditFailed = func() { s.editFailed(chat, f) }
		host.RetryFailed = func() { chat.retryFailed(f, false) }
		if len(f.images) > 0 && f.text != "" {
			host.RetryText = func() { chat.retryFailed(f, true) }
		}
		if _, ok := findConfigOption(snapshot.Configs, "provider"); ok {
			host.SwitchProvider = func() { s.openConfig("provider") }
		}
	}
	if f := snapshot.fork; f.ID != "" {
		host.OpenFork = func() {
			if s.chat == chat {
				c.resumeSavedSession(s, f.ID, f.Workspace)
			}
		}
	}
	return host
}

func (s *ProjectWindow) windowHost() chrome.Host {
	// Every pass sees the draft the composer will render, so an edit since
	// the last frame is counted even if the user submits before it repaints
	// (§B5).
	ctx := ui.Current()
	s.observeDraft()
	term := s.term
	c := s.coord
	appearance := c.prefs.Appearance
	emerald := appearance == prefs.AppearanceEmerald
	if !s.appearance.known || s.appearance.emerald != emerald {
		light, dark := terminalThemes(appearance)
		if term != nil {
			term.SetTheme(light, dark)
		}
		for _, run := range s.console.runs {
			if run.term != nil {
				run.term.SetTheme(light, dark)
			}
		}
	}
	agent := s.agentState()
	// The rail is computed here anyway, so the Dock badge and the "someone
	// needs you" notifications ride on this pass rather than on a poll of
	// their own. It also puts them on the app loop, where they belong.
	summaries := c.sessionSummaries()
	c.notifyAttention(summaries)
	// Only the panels the shell will actually draw get projected. Frame hides
	// a closed panel by its switch, and a hidden panel reads none of its Host
	// data, so building all of them every frame was pure waste (§4.2).
	review, files, management, history := s.optionalHosts(c)
	host := chrome.Host{
		Title:        sessionTitle(s.project),
		Conversation: s.chat != nil,
		Appearance:   string(appearance),
		Subtitle:     chrome.ProjectSubtitle(s.project),
		StatusLeft:   s.statusLeft(c.fxVersionSnapshot()),
		StatusRight:  s.statusRight(),
		StatusHi:     s.statusHi(),
		Actions:      c.sessionActions(s),
		Data:         c.sessionData(s),
		Agent:        agent,
		SessionBar: chrome.SessionBar{
			Name:    filepath.Base(s.project),
			Branch:  agent.Branch,
			Count:   c.sessionCount(),
			Running: agent.Status == "Running",
		},
		Sessions: summaries,
		Active:   s.railID(),
		Shell:    &s.shell,
		Review:   review,
		// Console is the exception: the title bar, the inspector's telemetry
		// tab and the status strip read h.Console.Runs even when the drawer is
		// closed, so its projection is always needed.
		Console:    c.sessionConsole(s),
		Files:      files,
		Management: management,
		History:    history,
		Main: func() {
			if s.chat != nil {
				rev := s.chatRevision
				if rev == nil {
					rev = func() uint64 { return 0 }
				}
				chrome.ConversationFrom(&s.chatUI, func() uint64 {
					rev()
					return s.conversationKey
				}, rev, s.conversationHost)
				return
			}
			terminal.View(term).Style(sizing.Width(sizing.Fill), sizing.Height(sizing.Fill)).AutoFocus()
		},
	}
	// Every terminal this window shows — the window's own, and each console
	// run's — is told whether the window is dark: fx reads that report to
	// match the chrome it sits in. It is hoisted out of Main because a
	// project window's Main is the conversation, while its console drawer
	// still holds terminals of its own.
	s.syncTerminalAppearance(ctx.Theme().Dark, emerald)
	return host
}

// optionalHosts projects the panels Frame draws only when a switch is on.
// A closed review drawer never reads h.Review, a closed tools dialog never
// reads h.Management, a closed history dialog never reads h.History, and a
// hidden inspector never reads h.Files. Their projections can therefore stay
// zero values until their switch flips — which also keeps the per-frame work
// of sessionHistory's live-session map copy and sessionFiles' tree walk out
// of the common case.
func (s *ProjectWindow) optionalHosts(c *Coordinator) (
	chrome.ReviewData, chrome.FileBrowserData, chrome.ManagementHost, chrome.HistoryHost,
) {
	var review chrome.ReviewData
	var files chrome.FileBrowserData
	var management chrome.ManagementHost
	var history chrome.HistoryHost
	if s.shell.ReviewOpen {
		review = c.sessionReview(s)
	}
	if s.shell.InspectorOpen && s.chat != nil && !s.shell.ReviewOpen {
		files = c.sessionFiles(s)
	}
	if s.shell.Tools.Open {
		management = c.sessionManagement(s)
	} else {
		// The native sheet can also be dismissed by the backdrop or Escape,
		// which never reaches the Close button. Stop the scans that panel
		// owns when it is not showing (P5).
		s.cancelFeature("skills")
		s.cancelFeature("management-read")
		s.cancelFeature("theme-read")
	}
	if s.shell.History.Open {
		history = c.sessionHistory(s)
	} else {
		s.cancelFeature("history")
	}
	return review, files, management, history
}

// syncTerminalAppearance tells the window's terminals which scheme is showing.
// fx asks with CSI ?997 and answers fx's OSC 11 probe with its own colors; the
// send is deferred to the end of the frame so the terminal sees the colors the
// frame just applied.
func (s *ProjectWindow) syncTerminalAppearance(dark, emerald bool) {
	changed, generation := s.appearance.observe(dark, emerald)
	if !changed || s.project == "" {
		return
	}
	report := appearanceReport(dark)
	mygo.App.WhenReady(func() {
		if s.appearance.generation != generation {
			return
		}
		if s.term != nil {
			s.term.Send(report)
		}
		for _, run := range s.console.runs {
			if run.term != nil {
				run.term.Send(report)
			}
		}
	})
}

// statusLeft is the left group of the ink strip: the fx version, then the
// working-tree state. The branch and the permission mode are deliberately
// left out — they already appear, closer to the work, in the session bar
// and the agent strip.
func (s *ProjectWindow) statusLeft(version string) []string {
	running := ""
	if s.chat != nil {
		running = s.chat.boundVersionLabel()
	}
	switch {
	case running != "" && version != "" && running != version:
		return []string{running + " · running", version + " · ready"}
	case running != "":
		return []string{running}
	case version != "":
		return []string{version}
	default:
		return nil
	}
}

// statusHi highlights the working-tree state, or nothing when clean.
func (s *ProjectWindow) statusHi() string {
	n := s.workspace.changeCount()
	if n == 0 {
		return ""
	}
	return "● " + itoa3(n) + " modified"
}

// statusRight is the right group: where the session is rooted. Terminal
// font and encoding used to sit here too; they are IDE habits that no one
// reads in an agent client, so they were dropped rather than repeated.
func (s *ProjectWindow) statusRight() []string {
	if s.project == "" {
		return nil
	}
	return []string{chrome.ProjectSubtitle(s.project)}
}

// setWin publishes the window; winSnapshot is how every other goroutine
// reads it, including the terminal's own title and exit callbacks.
func (s *ProjectWindow) setWin(w *mygo.Window) {
	s.winMu.Lock()
	s.win = w
	s.winMu.Unlock()
}

func (s *ProjectWindow) winSnapshot() *mygo.Window {
	s.winMu.Lock()
	defer s.winMu.Unlock()
	return s.win
}

func (s *ProjectWindow) invalidate() {
	s.viewRefresh.publish()
}

func (s *ProjectWindow) invalidateChat() {
	s.viewRefresh.publishChat()
}

// agentState reports what fx itself reports: model and permission mode from
// `fx status --json`, tokens and spend from `fx usage --json`, plus the
// process state, git branch and session uptime.
// authNotice is fx's sign-in state for this session, read the same way
// agentState reads its fx info.
func (s *ProjectWindow) authNotice() chrome.AuthNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fx == nil {
		return chrome.AuthNotice{}
	}
	return chrome.AuthNotice{Auth: s.fx.Auth, Help: s.fx.AuthHelp, Providers: s.fx.ConnectedProviders}
}

func (s *ProjectWindow) agentState() chrome.Agent {
	a := chrome.Agent{
		Model:   s.model,
		Elapsed: formatElapsed(time.Since(s.started)),
		Status:  "Running",
	}
	s.mu.Lock()
	if s.fx != nil {
		// FX_DESKTOP_MODEL is what this session was launched with, so it
		// wins over the configured model `fx status` reports.
		if s.model == "" && s.fx.Model != "" {
			a.Model = s.fx.Model
		}
		a.Permission = s.fx.PermissionMode
	}
	if s.perms != nil && s.perms.Mode != "" {
		a.Permission = s.perms.Mode
	}
	if s.usage != nil && (s.usage.Totals.TotalTokens > 0 || s.usage.Totals.Spend > 0) {
		// `fx usage` is an AI Gateway account total, not this conversation's
		// work. It is still the only source for Spend, but a chat window
		// replaces the token count below with the session's own usage, so
		// the strip never mixes a monthly number with per-run context.
		a.Tokens = compactCount(s.usage.Totals.TotalTokens)
		a.Spend = fmt.Sprintf("$%.2f", s.usage.Totals.Spend)
	}
	if s.exited {
		// A failed run and a clean one are different facts: keep the code.
		a.Status = "Exited"
		if s.exitCode != 0 {
			a.Status = "Exited " + strconv.Itoa(s.exitCode)
		}
	}
	if s.attention {
		a.Status = "Attention"
	}
	s.mu.Unlock()
	// Read outside the window lock: the workspace has its own, and the two
	// are never nested (§4.4).
	if branch := s.workspace.branch(); branch != "" {
		a.Branch = branch
	}
	if s.chat != nil {
		st := s.chat.status()
		if st.Model != "" {
			a.Model = st.Model
		}
		if st.Mode != "" {
			a.Permission = st.Mode
		}
		a.Status = "Connecting"
		if st.Ready {
			a.Status = "Ready"
		}
		if st.Busy {
			a.Status = "Working"
		}
		if st.Permission {
			a.Status = "Attention"
		}
		if st.Problem != "" {
			a.Status = "Attention"
		}
		// Provider-confirmed context usage, sent as usage_update once the
		// window is known. Until then the strip stays quiet rather than
		// showing a guess.
		a.ContextUsed = st.ContextUsed
		a.ContextTotal = st.ContextTotal
		// Tokens is what this conversation has processed: the input and
		// output counts fx reports with each prompt result. It is empty
		// before the first completed turn, when there is genuinely nothing
		// to report, rather than showing the account's monthly total in its
		// place.
		a.Tokens = ""
		if total := st.InputTokens + st.OutputTokens; total > 0 {
			a.Tokens = compactCount(int64(total))
		}
	}
	return a
}

// startGitRefresh starts a working-tree read off the UI thread. The
// generation is allocated here — where the refresh is asked for — rather than
// inside the goroutine, so a read that starts late cannot claim to be newer
// than one requested after it (N4).
func (s *ProjectWindow) startGitRefresh(forceDiff bool) {
	ctx, stop := s.scope("git")
	gen := s.workspace.beginGitRead()
	go func() {
		defer stop()
		s.readGit(ctx, gen, forceDiff)
	}()
}

// refreshGit is the synchronous form: the caller already runs it on a worker.
func (s *ProjectWindow) refreshGit() {
	ctx, stop := s.scope("git")
	defer stop()
	s.readGit(ctx, s.workspace.beginGitRead(), false)
}

// readGit performs one read and publishes it only while it is still the
// newest. A result that lost the race is dropped instead of repainting a
// snapshot that a newer read already replaced.
func (s *ProjectWindow) readGit(ctx context.Context, gen uint64, forceDiff bool) {
	info, err := gitInfo(ctx, s.project)
	if ctx.Err() != nil {
		return
	}
	if s.workspace.publishGit(gen, info, err) {
		s.invalidate()
		// The drawer's file follows the tree it was read from.
		s.dispatch(func() { s.reconcileReview(forceDiff) })
	}
}

// workspaceState maps a git read into the vocabulary the rail and the drawer
// share: a finished read is a repository, errNoRepo is the workspace's own
// fact that it has none, anything else is a failure, and neither is reading.
func workspaceState(git *GitInfo, err error) chrome.WorkspaceState {
	switch {
	case git != nil:
		return chrome.WorkspaceRepo
	case errors.Is(err, errNoRepo):
		return chrome.WorkspaceNotRepo
	case err != nil:
		return chrome.WorkspaceFailed
	default:
		return chrome.WorkspaceReading
	}
}

// startFxRefresh starts fx's own state read off the UI thread. Command
// sessions have no workspace, so they are skipped. The generations are
// allocated at the request, before the goroutine runs (N4).
func (s *ProjectWindow) startFxRefresh() {
	if s.project == "" {
		return
	}
	ctx, stop := s.scope("fx")
	fxGen, savedGen := s.beginFxRead()
	go func() {
		defer stop()
		s.readFxInfo(ctx, fxGen, savedGen)
	}()
}

// refreshFxInfo is the synchronous form. It publishes nothing that is no
// longer the newest read.
func (s *ProjectWindow) refreshFxInfo() {
	if s.project == "" {
		return
	}
	ctx, stop := s.scope("fx")
	defer stop()
	fxGen, savedGen := s.beginFxRead()
	s.readFxInfo(ctx, fxGen, savedGen)
}

// beginFxRead tickets one fx read. It shares savedGen with beginSavedRead
// because both features write the same `saved` field: whichever was asked for
// last is the one whose answer stands (N4).
func (s *ProjectWindow) beginFxRead() (fxGen, savedGen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fxGen++
	s.savedGen++
	return s.fxGen, s.savedGen
}

func (s *ProjectWindow) readFxInfo(ctx context.Context, fxGen, savedGen uint64) {
	fxPath := s.coord.fxPathSnapshot()
	var (
		st    *FxStatus
		us    *FxUsage
		pm    *FxPermissions
		sv    []FxSession
		svErr error
		wg    sync.WaitGroup
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		st, _ = fxStatus(ctx, fxPath, s.project)
	}()
	go func() {
		defer wg.Done()
		us, _ = fxUsage(ctx, fxPath, s.project)
	}()
	go func() {
		defer wg.Done()
		pm, _ = fxPermissions(ctx, fxPath, s.project)
	}()
	go func() {
		defer wg.Done()
		sv, svErr = fxSessions(ctx, fxPath, s.project)
	}()
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	if s.publishFx(fxGen, savedGen, st, us, pm, sv, svErr) {
		s.invalidate()
	}
}

// publishFx replaces as much of fx's state as this read may still own. The
// generation check and the writes are one critical section.
func (s *ProjectWindow) publishFx(fxGen, savedGen uint64, st *FxStatus, us *FxUsage, pm *FxPermissions, sv []FxSession, svErr error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fxGen != s.fxGen {
		return false
	}
	if st != nil {
		s.fx = st
	}
	if us != nil {
		s.usage = us
	}
	if pm != nil {
		s.perms = pm
	}
	// A failed query is not an empty result: keep what we already have
	// rather than blanking the panel.
	if svErr == nil && savedGen == s.savedGen {
		s.saved = sv
	}
	return true
}

// startSavedRefresh rereads the five most recent saved conversations without
// the status, usage and permission queries refreshFxInfo also makes. Deleting
// history changes only this list, and every open window may show the removed
// row in its sidebar.
func (s *ProjectWindow) startSavedRefresh() {
	if s.project == "" {
		return
	}
	ctx, stop := s.scope("fx-saved")
	gen := s.beginSavedRead()
	go func() {
		defer stop()
		s.readSavedList(ctx, gen)
	}()
}

func (s *ProjectWindow) beginSavedRead() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.savedGen++
	return s.savedGen
}

func (s *ProjectWindow) readSavedList(ctx context.Context, gen uint64) {
	saved, err := fxSessions(ctx, s.coord.fxPathSnapshot(), s.project)
	if err != nil || ctx.Err() != nil {
		return
	}
	if s.publishSaved(gen, saved) {
		s.invalidate()
	}
}

func (s *ProjectWindow) publishSaved(gen uint64, saved []FxSession) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.savedGen {
		return false
	}
	s.saved = saved
	return true
}

// refreshSavedLists updates the sidebar history of every open window after a
// deletion. The windows are independent; one slow fx query must not delay the
// others.
func (c *Coordinator) refreshSavedLists() {
	for _, s := range c.sessionsSnapshot() {
		if s.project != "" {
			s.startSavedRefresh()
		}
	}
}

func (s *ProjectWindow) setAttention() {
	s.mu.Lock()
	s.attention = true
	s.mu.Unlock()
	s.invalidate()
}

// setExited records the process end and, with it, the exit status. The
// agent strip shows "Exited 1" rather than a bare "Exited": a failed run
// and a clean one are different facts.
func (s *ProjectWindow) setExited(code int) {
	s.mu.Lock()
	s.exited = true
	s.exitCode = code
	s.mu.Unlock()
	s.invalidate()
}

// openSessionWithFlags opens a session, passing extra launch flags such as
// --model <id>, -c or --resume <id> straight through to fx.
func (c *Coordinator) openSessionWithFlags(project string, args ...string) *ProjectWindow {
	if c.quitting() {
		return nil
	}
	project = filepath.Clean(project)
	modelFlag := os.Getenv("FX_DESKTOP_MODEL")
	args = resolveConversationArgs(args, "", modelFlag)
	effectiveModel := explicitModelFlag(args)
	ctx, cancel := context.WithCancel(context.Background())
	s := &ProjectWindow{coord: c, project: project, ctx: ctx, cancel: cancel, shell: chrome.DefaultShell(), started: time.Now(), model: effectiveModel, stop: make(chan struct{})}
	// The caller has just checked that the folder exists, so this reads a
	// path that is known to answer.
	if info, err := os.Stat(project); err == nil {
		s.projectInfo = info
	}
	s.console.window = s
	s.windowID = c.nextWindowID()
	p := c.prefs
	// The connection owns its own lifetime: the window's ctx cancels the
	// window's tasks, while fx is stopped through Close's bounded shutdown
	// (stdin EOF, then a grace period) rather than by cancellation (§2.1).
	target := c.fxTargetSnapshot()
	s.chat = newChatSession(target.path, project, args, s.invalidate)
	s.chat.bindIdentity(target.identity)
	s.chat.chatChanged = s.invalidateChat
	s.chat.stats = c.stats
	s.swap.window = s

	s.setWin(mygo.NewWindow(mygo.WindowOptions{
		Title:                sessionTitle(project),
		Width:                1280,
		Height:               800,
		MinWidth:             720,
		MinHeight:            480,
		StateKey:             "fx-session",
		TitleBarStyle:        mygo.TitleBarHidden,
		TitleBarHeight:       chrome.TitleBarHeight,
		TrafficLightPosition: windowTrafficLights(),
		Content:              ui.View(s.mountView),
	}))
	if w := s.winSnapshot(); w != nil {
		w.SetRepresentedFile(project)
		w.OnClosed(func() {
			// Closing the window ends every task it owns: the submit
			// preparation, the history queries, the periodic refresh.
			s.cancel()
			s.workspace.cancelFileReads()
			s.finishDraft()
			s.abandonSubmit()
			s.retireImageBatches()
			close(s.stop)
			s.chat.Close()
			s.console.closeAll()
			c.removeSession(s)
		})
		if p.CloseToTray {
			w.OnClose(func(e *mygo.CloseEvent) {
				if !c.closeHidesWindow() {
					return
				}
				e.PreventDefault()
				w.Hide()
			})
		}
	}
	c.addSession(s)
	s.openDraft(true, nil)
	s.startConversation(s.chat)

	s.startGitRefresh(false)
	s.startFxRefresh()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				// Re-read, not merely repaint: a ticker that only
				// invalidates leaves the panel showing its startup
				// snapshot forever.
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					s.refreshGit()
				}()
				go func() {
					defer wg.Done()
					s.refreshFxInfo()
				}()
				wg.Wait()
			}
		}
	}()
	return s
}

func (c *Coordinator) openCommandSession(title, dir string, args ...string) {
	cmd := append([]string{c.fxPathSnapshot()}, args...)
	ctx, cancel := context.WithCancel(context.Background())
	s := &ProjectWindow{
		coord:   c,
		title:   title,
		ctx:     ctx,
		cancel:  cancel,
		shell:   chrome.DefaultShell(),
		started: time.Now(),
		stop:    make(chan struct{}),
	}
	s.windowID = c.nextWindowID()
	s.console.window = s
	// A command session has no workspace, so it opens without the rail; the
	// user can still bring it up from the title bar if they want context.
	s.shell.SidebarOpen = false
	lightTheme, darkTheme := terminalThemes(c.prefs.Appearance)
	term, err := terminal.New(terminal.Options{
		Command:   cmd,
		Font:      terminal.Font{Family: c.prefs.FontFamily, Size: float32(c.prefs.FontSize)},
		Theme:     lightTheme,
		DarkTheme: darkTheme,
		// `fx pr`, `fx issue` and friends act on a repository: without a
		// working directory they run against whatever the app was launched
		// from, which is never the project the user is looking at.
		Dir: dir,
		// Both callbacks run on the terminal's own goroutine. Touching a
		// window from anywhere but the app loop is unsafe, so both go
		// through the window controller, which checks the window is alive
		// and does the work on the app loop (§2).
		OnTitle: func(t string) {
			s.dispatch(func() {
				if w := s.winSnapshot(); w != nil {
					w.SetTitle(t)
				}
			})
		},
		OnExit: func(code int) {
			s.setExited(code)
			s.dispatch(func() {
				if w := s.winSnapshot(); w != nil {
					w.Close()
				}
			})
		},
	})
	if err != nil {
		mygo.Dialog.Error("Terminal", err.Error())
		return
	}
	s.term = term
	s.setWin(mygo.NewWindow(mygo.WindowOptions{
		Title:                title,
		Width:                960,
		Height:               560,
		TitleBarStyle:        mygo.TitleBarHidden,
		TitleBarHeight:       chrome.TitleBarHeight,
		TrafficLightPosition: windowTrafficLights(),
		Content:              ui.View(s.mountView),
	}))
	if w := s.winSnapshot(); w != nil {
		w.OnClosed(func() {
			s.cancel()
			close(s.stop)
			term.Close()
			c.removeSession(s)
		})
	}
	c.addSession(s)
}

func (c *Coordinator) removeSession(s *ProjectWindow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, x := range c.sessions {
		if x == s {
			c.sessions = append(c.sessions[:i], c.sessions[i+1:]...)
			break
		}
	}
}

// formatElapsed renders an uptime for the agent strip.
func formatElapsed(d time.Duration) string { return presenter.Elapsed(d) }

func itoa3(n int) string {
	if n > 999 {
		n = 999
	}
	var b [3]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	return string(b[i:])
}

// continueInterrupted reopens the current session after its process ended
// and asks fx to continue the interrupted turn. History replay does not use
// this path. An unsent draft and a paused queue stay unsent until the user
// agrees, and they are not delivered again by the reconnect.
func (s *ProjectWindow) continueInterrupted() {
	if s.coord != nil && s.coord.quitting() || s.chat == nil {
		return
	}
	st := s.chat.status()
	sessionID := st.SessionID
	if sessionID == "" {
		sessionID = s.chat.resumableSessionID()
	}
	if st.Ready || st.Busy || sessionID == "" {
		return
	}
	draft := s.chatUI.Draft
	attachments := append([]chrome.Attachment(nil), s.chatUI.Attachments...)
	paused := s.chat.exportPaused()
	if strings.TrimSpace(draft) != "" || len(attachments) > 0 || len(paused) > 0 {
		message := "Continue the interrupted turn? Unsent text and paused messages stay in the composer and are not sent again."
		if !s.askContinue(message) {
			return
		}
	}
	s.replaceConversationKept([]string{"--resume", sessionID}, "", keptComposer{
		keep:             true,
		draft:            draft,
		attachments:      attachments,
		continueRecovery: true,
		paused:           paused,
	})
}

func (s *ProjectWindow) askContinue(message string) bool {
	if s.confirmContinue != nil {
		return s.confirmContinue(message)
	}
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:        s.winSnapshot(),
		Type:          mygo.MessageQuestion,
		Title:         "Continue interrupted turn",
		Message:       message,
		Buttons:       []string{"Cancel", "Continue"},
		DefaultButton: 0,
		CancelButton:  0,
	})
	return err == nil && result.Button == 1
}

// replaceConversation keeps one project window while fx owns each saved thread.
// The prior process finishes shutdown before its replacement is started.
func (s *ProjectWindow) replaceConversation(args []string) {
	s.replaceConversationWithInstructions(args, "")
}

func (s *ProjectWindow) replaceConversationWithInstructions(args []string, instructions string) {
	s.replaceConversationKept(args, instructions, keptComposer{})
}

// keptComposer is what a continue-interrupted reconnect puts back. The draft
// and the paused queue are not sent again; the user confirms before they move.
type keptComposer struct {
	keep             bool
	draft            string
	attachments      []chrome.Attachment
	continueRecovery bool
	paused           []queuedPrompt
	// loadCwd overrides the cwd sent in session/load when resuming a session
	// whose original workspace directory no longer exists while fx itself runs
	// in the user's current project directory.
	loadCwd string
}

// resolveConversationArgs computes the final launch flags for a new or resumed
// conversation:
//   - Resume flags (--resume, -c, --continue) preserve the saved session's
//     model unless --model was explicitly passed; neither FX_DESKTOP_MODEL nor
//     the previous conversation's model is injected.
//   - Explicit --model always wins over FX_DESKTOP_MODEL and any previous model;
//     duplicate --model flags are collapsed to the last value.
//   - Explicit --provider forbids implicitly inheriting the previous session's
//     model or FX_DESKTOP_MODEL so fx resolves the new provider's own
//     configured, env, or default model.
//   - Otherwise (e.g. a fresh conversation or a speed-only switch such as
//     --ultrafast), FX_DESKTOP_MODEL takes precedence over inheriting the
//     previous conversation's active model.
func resolveConversationArgs(args []string, previousModel, desktopModel string) []string {
	cleaned := make([]string, 0, len(args))
	var explicitModel string
	hasExplicitModel := false
	hasExplicitProvider := false
	hasResume := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--model":
			if i+1 < len(args) {
				i++
				explicitModel = strings.TrimSpace(args[i])
				hasExplicitModel = explicitModel != ""
			}
			continue
		case strings.HasPrefix(arg, "--model="):
			explicitModel = strings.TrimSpace(strings.TrimPrefix(arg, "--model="))
			hasExplicitModel = explicitModel != ""
			continue
		case arg == "--provider":
			if i+1 < len(args) {
				if strings.TrimSpace(args[i+1]) != "" {
					hasExplicitProvider = true
				}
				cleaned = append(cleaned, arg, args[i+1])
				i++
				continue
			}
		case strings.HasPrefix(arg, "--provider="):
			provider := strings.TrimSpace(strings.TrimPrefix(arg, "--provider="))
			if provider != "" {
				hasExplicitProvider = true
				cleaned = append(cleaned, "--provider", provider)
			}
			continue
		case arg == "--resume":
			hasResume = true
			if i+1 < len(args) {
				cleaned = append(cleaned, arg, args[i+1])
				i++
				continue
			}
		case strings.HasPrefix(arg, "--resume="), arg == "-c", arg == "--continue":
			hasResume = true
		}
		cleaned = append(cleaned, arg)
	}
	if hasExplicitModel {
		return append(cleaned, "--model", explicitModel)
	}
	if hasResume || hasExplicitProvider {
		return cleaned
	}
	model := strings.TrimSpace(desktopModel)
	if model == "" {
		model = strings.TrimSpace(previousModel)
	}
	if model != "" {
		return append([]string{"--model", model}, cleaned...)
	}
	return cleaned
}

func explicitModelFlag(args []string) string {
	var model string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--model" && i+1 < len(args):
			i++
			model = strings.TrimSpace(args[i])
		case strings.HasPrefix(args[i], "--model="):
			model = strings.TrimSpace(strings.TrimPrefix(args[i], "--model="))
		}
	}
	return model
}

func (s *ProjectWindow) replaceConversationKept(args []string, instructions string, kept keptComposer) {
	if s.coord != nil && s.coord.quitting() {
		return
	}
	previous := s.chat
	previousModel := ""
	if previous != nil {
		previousModel = previous.status().Model
	}
	args = resolveConversationArgs(args, previousModel, os.Getenv("FX_DESKTOP_MODEL"))
	target := s.coord.fxTargetSnapshot()
	next := newChatSession(target.path, s.project, args, s.invalidate)
	next.bindIdentity(target.identity)
	next.chatChanged = s.invalidateChat
	next.stats = s.coord.stats
	next.systemInstructions = instructions
	next.loadCwd = kept.loadCwd
	next.continueRecovery = kept.continueRecovery
	if kept.continueRecovery {
		next.adoptPaused(kept.paused)
	}
	previousDraft := s.swapDraft()
	s.chat = next
	s.conversationKey++
	// A submission prepared against the old conversation must not land in
	// the new one, and neither may an image still being read: both belong to
	// a draft that is no longer on screen (N1).
	s.abandonSubmit()
	s.retireImageBatches()
	s.chatUI = chrome.ConversationState{}
	s.draftEditGen++
	s.draftSeen = ""
	if kept.keep {
		s.chatUI.Draft = kept.draft
		s.chatUI.Attachments = kept.attachments
		s.draftSeen = kept.draft
	}
	if previousDraft != nil {
		s.openDraft(!kept.keep && next.resume != "", previousDraft)
	}
	if previous != nil {
		previous.Close()
	}
	s.invalidate()
	// The swap owns admission and the process barrier: a request waits for the
	// last conversation that actually started, not merely the one it replaced
	// (§B4). The registry claims the saved ID on the same path, so the window
	// is protected before the handshake (T9).
	s.startConversation(next)
	s.startFxRefresh()
}

// startConversation admits a conversation into this window. The saved
// conversation it names is claimed first — before any process exists, because
// fx starts writing the directory as soon as it accepts the open — and a
// deletion that owns that ID refuses the conversation here rather than after it
// has begun writing (T9, R3).
func (s *ProjectWindow) startConversation(next *chatSession) {
	if next == nil {
		return
	}
	if s.coord != nil && s.coord.quitting() {
		next.Close()
		return
	}
	if s.coord != nil {
		if err := next.attachRegistry(&s.coord.sessionUse); err != nil {
			// The window still shows why; no process is started.
			next.abandon(err)
			return
		}
	}
	s.swap.request(next)
}

// lifetime is the window's context. A window built by a test may not have one;
// it gets a background context rather than a panic, and loses nothing because
// such a window is closed explicitly.
func (s *ProjectWindow) lifetime() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

// dispatch runs fn on the app loop, but only while the window is alive. It is
// the one place a background task hands its result back: the closure re-checks
// the window and, where it matters, its own generation, because a cancel
// cannot retract a callback that has already been queued (§4.4).
func (s *ProjectWindow) dispatch(fn func()) {
	if s.loop != nil {
		s.loop(fn)
		return
	}
	if s.winSnapshot() == nil {
		// A window that was never created (unit tests) has no app loop to
		// hand the work to; the closure runs where the work finished.
		fn()
		return
	}
	mygo.App.WhenReady(func() {
		if s.lifetime().Err() != nil {
			return
		}
		if w := s.winSnapshot(); w != nil && w.IsDestroyed() {
			return
		}
		fn()
	})
}
