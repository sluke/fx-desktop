package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/app/presenter"
	"fx-desktop/internal/cmdlimit"
	"fx-desktop/internal/fxbin"
	"fx-desktop/internal/fxcli"
	"fx-desktop/internal/fxconfig"
	"fx-desktop/internal/fxhome"
	"fx-desktop/internal/fxlive"
	"fx-desktop/internal/fxprofile"
	"fx-desktop/internal/fxsessions"
	"fx-desktop/internal/management"
)

// The management request rules live in the management package. These
// adapters keep the app's call sites and the panel's form type, and are the
// only place the two meet.
func managementCommand(action string, state chrome.ManagementState) ([]string, bool, error) {
	return management.Command(action, state.Form)
}

// githubCommand builds `fx pr` or `fx issue` from the panel's form.
func githubCommand(state chrome.GitHubState) ([]string, bool, error) {
	return management.GitHub(management.GitHubForm{Kind: state.Kind, Context: state.Context, Auto: state.Auto, Create: state.Create})
}

// globalArgsFromForm parses the flags fx accepts before its subcommand.
func globalArgsFromForm(contextLimits, addDirs, project string) ([]string, error) {
	return management.GlobalArgs(contextLimits, addDirs, project)
}

func (c *Coordinator) openManagement(s *ProjectWindow) {
	s.closeHistory()
	s.shell.Tools.Open = true
	s.shell.Tools.Project = s.project
	s.shell.Tools.GeminiAPIKeySet = geminiAPIKeyAvailable()
	target := c.fxTargetSnapshot()
	s.shell.Tools.ThemeSupported = target.supports020()
	s.shell.Tools.Supports021 = target.supports021()
	// A mutation that is still running keeps the sheet busy across a close
	// and reopen. Clearing Busy here let a second job start, and starting it
	// cancelled the first one's scope: a running `fx upgrade` was killed
	// part-way. A read is different: closing the sheet cancels it, so its
	// stale Busy and progress text are dropped.
	if !s.toolsJob {
		if s.shell.Tools.Busy {
			s.shell.Tools.Output = ""
		}
		s.shell.Tools.Busy = false
		s.shell.Tools.Generation++
	}
	if s.shell.Tools.Page == "" {
		s.shell.Tools.Page = "Account"
	}
	if s.shell.Tools.Transport == "" {
		s.shell.Tools.Transport = "stdio"
	}
	if s.shell.Tools.Period == "" {
		s.shell.Tools.Period = "month"
	}
	if s.shell.Tools.Ultra == "" {
		s.shell.Tools.Ultra = "default"
	}
	if s.shell.Tools.Fast == "" {
		s.shell.Tools.Fast = "default"
	}
	if s.shell.Tools.CompletionShell == "" {
		s.shell.Tools.CompletionShell = "zsh"
	}
	if s.shell.Tools.Channel == "" {
		s.shell.Tools.Channel = "stable"
	}
	if s.shell.Tools.GitHub.Kind == "" {
		s.shell.Tools.GitHub.Kind = "pr"
		s.shell.Tools.GitHub.Auto = true
	}
	if s.shell.Tools.AllowScope == "" {
		s.shell.Tools.AllowScope = "local"
	}
	if s.shell.Tools.AllowKind == "" {
		s.shell.Tools.AllowKind = "tool"
	}
	if s.shell.Tools.AllowTool == "" {
		s.shell.Tools.AllowTool = "read"
	}
	if s.shell.Tools.Page == "Rules" && s.shell.Tools.ThemeSupported && !s.shell.Tools.Busy {
		c.loadThemeStateBackground(s)
	}
	s.invalidate()
}

func (c *Coordinator) openManagementPage(s *ProjectWindow, page string) {
	c.openManagement(s)
	s.shell.Tools.Page = page
	s.invalidate()
}

func (c *Coordinator) sessionManagement(s *ProjectWindow) chrome.ManagementHost {
	return chrome.ManagementHost{
		Run: func(action string) { mygo.App.WhenReady(func() { c.runManagement(s, action) }) },
		Close: func() {
			s.cancelFeature("skills")
			s.cancelFeature("management-read")
			s.cancelFeature("theme-read")
		},
		PickDirectory: func() {
			c.pickDirectory(s.winSnapshot(), "Choose additional workspace directory", func(dir string) { s.shell.Tools.Directory = dir; s.invalidate() })
		},
		Allowlist: func(action, scope, kind, key, pattern string) {
			mygo.App.WhenReady(func() { c.runAllowlist(s, action, scope, kind, key, pattern) })
		},
		OpenPath: func(path string) {
			if path == "" {
				return
			}
			mygo.App.WhenReady(func() {
				if err := mygo.Shell.OpenPath(path); err != nil {
					mygo.Dialog.Error("Open path", err.Error())
				}
			})
		},
		Resume: func(id, workspace string) {
			c.resumeSavedSession(s, id, workspace)
		},
	}
}

func (c *Coordinator) resumeSavedSession(s *ProjectWindow, id, workspace string) {
	s.dispatch(func() {
		if c.quitting() {
			s.shell.Tools.Output = errQuitting.Error()
			s.invalidate()
			return
		}
		if workspace == "" {
			workspace = s.project
		}
		access, problem := classifyWorkspacePath(workspace)
		switch access {
		case workspaceAvailable:
			if target := c.sessionFor(workspace); target != nil && target.chat != nil && target.chat.status().SessionID == id {
				s.closeHistory()
				s.shell.Tools.Open = false
				if w := target.winSnapshot(); w != nil && !w.IsDestroyed() {
					w.Show()
					w.Focus()
				}
				s.invalidate()
				return
			}
			if target := c.sessionFor(workspace); target != nil && target.chat != nil && (target.chat.status().Busy || strings.TrimSpace(target.chatUI.Draft) != "" || len(target.chatUI.Attachments) > 0) {
				result, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: s.winSnapshot(), Type: mygo.MessageQuestion, Title: "Resume saved session", Message: "The target project has an active turn or an unsent draft. Close its current connection and resume this saved session?", Buttons: []string{"Cancel", "Resume"}, DefaultButton: 0, CancelButton: 0})
				if err != nil || result.Button != 1 {
					return
				}
			}
			if w := s.winSnapshot(); w == nil || w.IsDestroyed() {
				return
			}
			s.shell.Tools.Open = false
			s.closeHistory()
			c.openProjectWithFlags(workspace, "--resume", id)
		case workspaceConfirmedMissing:
			// Already open in some window (for example after an earlier move)?
			if target := c.sessionWithID(id); target != nil {
				s.closeHistory()
				s.shell.Tools.Open = false
				if w := target.winSnapshot(); w != nil && !w.IsDestroyed() {
					w.Show()
					w.Focus()
				}
				s.invalidate()
				return
			}
			canRecover := s.project != "" &&
				filepath.Clean(s.project) != filepath.Clean(workspace) &&
				c.fxTargetSnapshot().supports020()
			if canRecover {
				if curSt, curErr := os.Stat(s.project); curErr != nil || !curSt.IsDir() {
					canRecover = false
				}
			}
			if !canRecover {
				s.shell.Tools.Output = problem
				s.shell.History.ResumeProblem = problem
				s.invalidate()
				return
			}
			busyOrDraft := (s.chat != nil && s.chat.status().Busy) || strings.TrimSpace(s.chatUI.Draft) != "" || len(s.chatUI.Attachments) > 0
			if !s.askRecoverMissingWorkspace(workspace, s.project, busyOrDraft) {
				return
			}
			if c.quitting() {
				return
			}
			if w := s.winSnapshot(); w != nil && w.IsDestroyed() {
				return
			}
			// A native dialog can run a nested event loop. The original
			// folder or another writer may have appeared during confirmation.
			oldAccess, _ := classifyWorkspacePath(workspace)
			currentAccess, _ := classifyWorkspacePath(s.project)
			if oldAccess != workspaceConfirmedMissing || currentAccess != workspaceAvailable || c.sessionUse.inUse(id) || !c.fxTargetSnapshot().supports020() {
				s.shell.Tools.Output = "Workspace or session changed. Refresh history and try again."
				s.shell.History.ResumeProblem = s.shell.Tools.Output
				s.invalidate()
				return
			}
			s.shell.Tools.Open = false
			s.shell.History.ResumeProblem = ""
			s.closeHistory()
			s.replaceConversationKept([]string{"--resume", id}, "", keptComposer{loadCwd: workspace})
		default:
			// Permission denied, offline volume, non-directory, or I/O
			// failure: never silently rebind to the current project.
			s.shell.Tools.Output = problem
			s.shell.History.ResumeProblem = problem
			s.invalidate()
		}
	})
}

// Unknown and dev builds are allowed to report their own capability errors.
// Block features known to be unavailable only on identified older releases.
func (c *Coordinator) fxSupports018() bool {
	return c.fxTargetSnapshot().supports018()
}

type workspaceAccessState int

const (
	workspaceAvailable workspaceAccessState = iota
	workspaceConfirmedMissing
	workspaceNotDirectory
	workspacePermissionDenied
	workspaceOfflineVolume
	workspaceUnavailable
)

func classifyWorkspacePath(workspace string) (workspaceAccessState, string) {
	return classifyWorkspacePathWithStat(workspace, os.Stat, runtime.GOOS)
}

func classifyWorkspacePathWithStat(workspace string, stat func(string) (os.FileInfo, error), goos string) (workspaceAccessState, string) {
	clean := filepath.Clean(workspace)
	st, err := stat(clean)
	if err == nil {
		if st.IsDir() {
			return workspaceAvailable, ""
		}
		return workspaceNotDirectory, "The saved workspace is not a directory: " + workspace
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		return workspacePermissionDenied, "Cannot access the saved workspace (permission denied): " + workspace
	}
	if errors.Is(err, os.ErrNotExist) {
		if mountRoot, ok := offlineVolumeRoot(clean, goos); ok {
			if mount, mountErr := stat(mountRoot); mountErr != nil || !mount.IsDir() {
				return workspaceOfflineVolume, "The saved workspace is on a volume that is currently unavailable: " + workspace
			}
		}
		return workspaceConfirmedMissing, "The saved workspace no longer exists: " + workspace
	}
	return workspaceUnavailable, "The saved workspace is currently unavailable: " + workspace
}

// offlineVolumeRoot returns the external volume mount root when path points
// beneath a removable/network mount namespace (/Volumes/<vol> on macOS,
// <drive>:\ on Windows, or /media/<vol> / /mnt/<vol> on Linux).
func offlineVolumeRoot(clean, goos string) (string, bool) {
	switch goos {
	case "darwin":
		if strings.HasPrefix(clean, "/Volumes/") {
			rest := strings.TrimPrefix(clean, "/Volumes/")
			if rest != "" {
				if idx := strings.IndexByte(rest, '/'); idx >= 0 {
					return "/Volumes/" + rest[:idx], true
				}
				return "/Volumes/" + rest, true
			}
		}
	case "windows":
		if vol := filepath.VolumeName(clean); vol != "" {
			return vol + string(os.PathSeparator), true
		}
	case "linux":
		for _, prefix := range []string{"/media/", "/mnt/"} {
			if strings.HasPrefix(clean, prefix) {
				rest := strings.TrimPrefix(clean, prefix)
				if idx := strings.IndexByte(rest, '/'); idx > 0 {
					return prefix + rest[:idx], true
				}
			}
		}
	}
	return "", false
}

func (c *Coordinator) sessionWithID(id string) *ProjectWindow {
	if c == nil || id == "" {
		return nil
	}
	c.mu.Lock()
	sessions := append([]*ProjectWindow(nil), c.sessions...)
	c.mu.Unlock()
	for _, s := range sessions {
		if s != nil && s.chat != nil && s.chat.status().SessionID == id {
			return s
		}
	}
	return nil
}

func (s *ProjectWindow) askRecoverMissingWorkspace(original, current string, busyOrDraft bool) bool {
	message := fmt.Sprintf(
		"The original workspace no longer exists:\n%s\n\nResume this saved session in the current project instead?\n%s",
		original, current,
	)
	detail := "The current connection will close, and fx will move this saved session to the current project."
	if busyOrDraft {
		detail = "This window has an active turn or an unsent draft. Continuing closes the current connection and moves the saved session to the current project."
	}
	if s.confirmRecoverMissingDir != nil {
		return s.confirmRecoverMissingDir(original, current, message+"\n\n"+detail)
	}
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:        s.winSnapshot(),
		Type:          mygo.MessageQuestion,
		Title:         "Resume in current project",
		Message:       message,
		Detail:        detail,
		Buttons:       []string{"Cancel", "Resume in current project"},
		DefaultButton: 0,
		CancelButton:  0,
	})
	return err == nil && result.Button == 1
}

// versionAllows018 parses a display label when no file identity has been
// published yet. An unparseable label is allowed through.
func versionAllows018(label string) bool {
	id := fxbin.ParseIdentity(label)
	if !id.Exact {
		return true
	}
	return id.AtLeast(0, 0, 18)
}

func versionAllows020(label string) bool {
	id := fxbin.ParseIdentity(label)
	if !id.Exact {
		return true
	}
	return id.AtLeast(0, 0, 20)
}

func (c *Coordinator) runManagement(s *ProjectWindow, action string) {
	if c.quitting() {
		s.shell.Tools.Output = errQuitting.Error()
		s.invalidate()
		return
	}
	if w := s.winSnapshot(); w == nil || w.IsDestroyed() {
		return
	}
	state := &s.shell.Tools
	if state.Busy {
		return
	}
	target := c.fxTargetSnapshot()
	if action == "theme-preview" || action == "gateway-endpoint" || action == "gateway-default" || action == "provider-key-file" || strings.HasPrefix(action, "placement-") {
		if !target.supports021() {
			state.Output = "This action requires fx 0.0.21 or later."
			s.invalidate()
			return
		}
		switch action {
		case "theme-preview":
			c.previewTheme(s)
		case "gateway-endpoint", "gateway-default", "provider-key-file":
			c.finishManagement(s, action, nil, true, "")
		default:
			key := "tool_placement." + strings.TrimSpace(state.PlacementTool)
			var args []string
			var err error
			if action == "placement-default" {
				args, err = fxconfig.UnsetArgs(key)
			} else {
				args, err = fxconfig.SetArgs(key, strings.TrimPrefix(action, "placement-"))
			}
			if err != nil {
				state.Output = err.Error()
				s.invalidate()
				return
			}
			c.runManagementJob(s, action, args)
		}
		return
	}
	state.ConfigRelease = target.configRelease()
	state.DeprecatedKeys = append([]string(nil), state.SchemaDeprecated...)
	switch action {
	case "session-fork", "doctor-deep", "settings-migrate", "capture-on", "capture-off", "mcp-share", "mcp-isolate":
		if !target.supports018() {
			state.Output = "This action requires fx 0.0.18 or later."
			s.invalidate()
			return
		}
	case "google-api-key", "google-disconnect":
		if !target.supports020() {
			state.Output = "Google account actions require fx 0.0.20 or later."
			s.invalidate()
			return
		}
	case "theme-refresh", "theme-check", "theme-set":
		if !target.supports020() {
			state.ThemeSupported = false
			state.ThemeProblem = "fx theme selection requires fx 0.0.20 or later."
			state.Output = state.ThemeProblem
			s.invalidate()
			return
		}
		state.ThemeSupported = true
		c.runThemeAction(s, action)
		return
	case "login", "logout":
		if strings.TrimSpace(state.Provider) == "google" && !target.supports020() {
			state.Output = "Google account actions require fx 0.0.20 or later."
			s.invalidate()
			return
		}
	}
	if action == "sessions" {
		c.openHistory(s)
		return
	}
	if action == "github-run" {
		c.runGitHubAction(s)
		return
	}
	if action == "models-clear" {
		state.ModelQuery = ""
		s.invalidate()
		return
	}
	if action == "allowlist-load" {
		c.runAllowlist(s, "load", "", "", "", "")
		if target.supports020() && !state.ThemeLoaded {
			c.loadThemeStateBackground(s)
		}
		return
	}
	if action == "skills-load" {
		c.runSkills(s)
		return
	}
	if action == "profiles" {
		c.readManagement(s, action, nil)
		return
	}
	if action == "details" || action == "credits" || action == "slack-status" || action == "models" {
		c.readManagement(s, action, nil)
		return
	}
	switch action {
	case "capture-on", "capture-off", "settings-migrate", "mcp-share", "mcp-isolate":
		c.runManagementJob(s, action, nil)
		return
	}
	args, confirm, err := management.CommandNoStat(action, state.Form)
	if err != nil {
		state.Output = err.Error()
		s.invalidate()
		return
	}
	switch action {
	case "mcp-list", "mcp-show", "workspace-list", "session-inspect", "sessions-live", "session-tail", "doctor", "doctor-deep", "config-list", "config-get", "config-schema", "config-schema-project":
		c.readManagement(s, action, args)
		return
	}
	if action == "workspace-add" && filepath.Clean(state.Directory) == filepath.Clean(s.project) {
		state.Output = "This is already the primary workspace."
		s.invalidate()
		return
	}
	instructions := strings.TrimSpace(state.SessionInstructions)
	if action == "launch" && (len(instructions) > 64<<10 || strings.ContainsRune(instructions, 0) || !utf8.ValidString(instructions)) {
		state.Output = "Session instructions must be UTF-8 text, without NUL, up to 64 KiB."
		s.invalidate()
		return
	}
	// Verify additional directories off the UI thread so a slow or hung mount
	// does not freeze the window before the confirmation prompt appears.
	if (action == "launch" || action == "launch-terminal") && strings.TrimSpace(state.AddDirs) != "" {
		form := state.Form
		if form.Project == "" {
			form.Project = s.project
		}
		state.Generation++
		generation := state.Generation
		state.Busy = true
		state.Output = "Checking additional directories…"
		s.invalidate()
		go func() {
			dirErr := management.ValidateDirectories(action, form)
			s.dispatch(func() {
				st := &s.shell.Tools
				if st.Generation != generation {
					return
				}
				st.Busy = false
				if dirErr != nil {
					st.Output = dirErr.Error()
					s.invalidate()
					return
				}
				if c.quitting() {
					return
				}
				c.finishManagement(s, action, args, confirm, instructions)
			})
		}()
		return
	}
	c.finishManagement(s, action, args, confirm, instructions)
}

func (c *Coordinator) finishManagement(s *ProjectWindow, action string, args []string, confirm bool, instructions string) {
	state := &s.shell.Tools
	if confirm {
		message := "Run fx " + strings.Join(args, " ") + "?"
		buttons := []string{"Cancel", "Continue"}
		switch action {
		case "gateway-default":
			message = "Restore the default AI Gateway endpoint for new fx processes?"
		case "gateway-endpoint":
			message = "Replace the profile gateway endpoint with " + state.GatewayURL + " using " + state.KeyFile + "?"
		case "provider-key-file":
			message = "Replace authentication for " + state.KeyProvider + " with the key file " + state.KeyFile + "?"
		}
		if action == "doctor-fix" {
			message = "Remove old terminal and side folders whose saved session is gone?"
		}
		if action == "logout" && strings.TrimSpace(state.Provider) == "google" {
			message = "Sign out of Google on this device only? Your Google Account stays connected to fx."
			buttons = []string{"Cancel", "Sign out"}
		}
		if action == "google-disconnect" {
			message = "Sign out of Google and disconnect your Google Account from fx? Local fx data on this device is kept."
			buttons = []string{"Cancel", "Disconnect"}
		}
		if action == "launch" {
			message = "Start a new conversation with these launch options? The current connection will close; fx keeps its saved history."
		}
		if action == "sessions-convert" {
			message = "Convert every session saved in the previous format to the v2 store? The conversion is additive and fx leaves sessions it cannot read in place."
		}
		if action == "upgrade-channel" {
			message = "Download and install the latest fx release from the " + state.Channel + " channel?"
		}
		if action == "mcp-add-slack" || action == "slack-install" {
			message = "Configure Slack through fx? fx opens the Slack authorization flow in your browser."
		}
		state.Busy = true
		result, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: s.winSnapshot(), Type: mygo.MessageQuestion, Title: "Confirm workspace action", Message: message, Buttons: buttons, DefaultButton: 0, CancelButton: 0})
		state.Busy = false
		if err != nil || result.Button != 1 || c.quitting() {
			return
		}
	}
	if c.quitting() {
		return
	}
	if w := s.winSnapshot(); w == nil || w.IsDestroyed() {
		return
	}
	if action == "launch" {
		c.startLaunch(s, args, instructions)
		return
	}
	// Interactive account setup still belongs to the in-window console, but
	// every noninteractive management operation reports through the native
	// page instead of leaving the sheet for a terminal.
	switch action {
	case "mcp-login":
		if !state.MCPNoBrowser {
			break
		}
		fallthrough
	case "login", "setup", "gateway-key", "google-api-key", "teams", "launch-terminal":
		title := "fx " + strings.Join(args, " ")
		if action == "launch-terminal" {
			title = "Interactive fx"
		}
		run, err := c.startConsoleRun(s, title, args...)
		if err != nil {
			state.Output = err.Error()
			s.invalidate()
			return
		}
		state.Open = false
		if action == "launch-terminal" {
			run.interactiveFx, run.focusPending = true, true
			s.shell.ConsoleExpanded = true
		}
		run.done = func(code int) {
			if code == 0 {
				if action == "launch-terminal" {
					go s.refreshFxInfo()
				} else {
					go c.refreshAccountState(s)
				}
			}
			if action == "launch-terminal" {
				c.refreshSavedLists()
			}
		}
		s.invalidate()
		return
	}
	c.runManagementJob(s, action, args)
}

func managementJobTimeout(action string) time.Duration { return management.JobTimeout(action) }

// managementJobSummary turns machine-readable mutation output into a native
// sentence where fx provides enough structure. Everything else stays as fx's
// own text, which is more honest than guessing at a schema.
func managementJobSummary(action, text string, runErr error) string {
	if runErr != nil {
		if strings.TrimSpace(text) == "" {
			return runErr.Error()
		}
		return text + "\n\n" + runErr.Error()
	}
	switch action {
	case "sessions-convert":
		var out FxSessionsConvert
		if json.Unmarshal([]byte(text), &out) == nil {
			summary := fmt.Sprintf("Converted %d session(s). Busy %d, unreadable %d.", out.Converted, out.Busy, out.Unreadable)
			if len(out.Skipped) > 0 {
				summary += fmt.Sprintf(" Skipped %d.", len(out.Skipped))
			}
			if len(out.LeftOut) > 0 {
				summary += fmt.Sprintf(" Left out %d.", len(out.LeftOut))
			}
			if len(out.Kept) > 0 {
				summary += fmt.Sprintf(" Kept %d.", len(out.Kept))
			}
			return summary
		}
	case "provider-set":
		return "Default provider saved by fx. New conversations use it."
	case "upgrade-channel":
		return "fx update finished.\n\n" + text
	case "mcp-show":
		return text
	case "mcp-add-slack":
		return "Slack MCP configuration finished.\n\n" + text
	case "slack-install":
		return "Slack installation finished.\n\n" + text
	case "slack-refresh":
		return "Slack tokens refreshed.\n\n" + text
	case "session-recover":
		return "Session recovery finished.\n\n" + text
	case "mcp-approve-all":
		return "Project server approvals updated by fx.\n\n" + text
	}
	if action != "mcp-share" && action != "mcp-isolate" && (strings.HasPrefix(action, "mcp-") || strings.HasPrefix(action, "workspace-")) {
		return "Saved by fx. Start a new conversation to load changed servers or additional directories.\n\n" + text
	}
	return text
}

func (c *Coordinator) runGitHubAction(s *ProjectWindow) {
	state := &s.shell.Tools
	if state.Busy || state.GitHub.Busy {
		return
	}
	args, confirm, err := githubCommand(state.GitHub)
	if err != nil {
		state.GitHub.Problem = err.Error()
		s.invalidate()
		return
	}
	if confirm {
		kind := "pull request"
		if state.GitHub.Kind == "issue" {
			kind = "issue"
		}
		state.GitHub.Busy = true
		result, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:        s.winSnapshot(),
			Type:          mygo.MessageWarning,
			Title:         "Publish " + kind,
			Message:       "Publish this " + kind + " to GitHub? This creates a real GitHub item through fx and GitHub CLI.",
			Buttons:       []string{"Cancel", "Publish"},
			DefaultButton: 0,
			CancelButton:  0,
		})
		if err != nil || result.Button != 1 || c.quitting() {
			state.GitHub.Busy = false
			return
		}
		if w := s.winSnapshot(); w == nil || w.IsDestroyed() {
			state.GitHub.Busy = false
			return
		}
	}
	state.GitHub.Generation++
	generation := state.GitHub.Generation
	state.GitHub.Busy = true
	state.GitHub.Problem = ""
	state.GitHub.Output = "Running fx " + strings.Join(args, " ") + "…"
	s.invalidate()
	executable, dir := c.fxPathSnapshot(), s.project
	scope, stop := s.scope("github")
	go func() {
		defer stop()
		ctx, cancel := context.WithTimeout(scope, 10*time.Minute)
		defer cancel()
		text, runErr := managementRead(ctx, executable, dir, args...)
		s.dispatch(func() {
			if state.GitHub.Generation != generation {
				return
			}
			state.GitHub.Busy = false
			state.GitHub.Output = text
			if runErr != nil {
				if strings.TrimSpace(text) == "" {
					state.GitHub.Problem = runErr.Error()
				} else {
					state.GitHub.Problem = runErr.Error()
				}
			}
			s.invalidate()
			if runErr == nil {
				go s.refreshFxInfo()
			}
		})
	}()
}

type sessionForkResult struct {
	Kind          string `json:"kind"`
	SourceID      string `json:"source_id"`
	ID            string `json:"fork_id"`
	Workspace     string `json:"workspace_root"`
	FilesComplete *bool  `json:"files_complete"`
}

func parseSessionFork(text, source string) (sessionForkResult, error) {
	var fork sessionForkResult
	if err := json.Unmarshal([]byte(text), &fork); err != nil ||
		fork.Kind != "session_fork" || fork.SourceID != source ||
		!fxsessions.ValidID(fork.ID) || strings.HasPrefix(fork.ID, "-") ||
		fork.ID == source || !filepath.IsAbs(fork.Workspace) ||
		strings.ContainsRune(fork.Workspace, 0) {
		return sessionForkResult{}, fmt.Errorf("fx did not return a valid session fork result")
	}
	return fork, nil
}

func (c *Coordinator) runManagementJob(s *ProjectWindow, action string, args []string) {
	state := &s.shell.Tools
	if state.Busy {
		return
	}
	var claim *sessionClaim
	var forkSource string
	if action == "session-fork" {
		forkSource = strings.TrimSpace(state.SessionID)
		var err error
		claim, err = c.sessionUse.claim(forkSource)
		state.ForkID, state.ForkWorkspace = "", ""
		if err != nil {
			state.Output = err.Error()
			s.invalidate()
			return
		}
	}
	state.Generation++
	generation := state.Generation
	state.Busy = true
	s.toolsJob = true
	state.Output = "Running workspace action…"
	state.Completion = ""
	form := state.Form
	s.invalidate()
	executable, dir := c.fxPathSnapshot(), s.project
	timeout := managementJobTimeout(action)
	scope, stop := s.scope("management")
	go func() {
		defer stop()
		ctx, cancel := context.WithTimeout(scope, timeout)
		defer cancel()
		var text string
		var runErr error
		var fork sessionForkResult
		var doctor *managementReadResult
		switch action {
		case "gateway-default", "gateway-endpoint", "provider-key-file":
			path, err := fxSettingsPath()
			if err == nil {
				err = setProfileEndpoint(path, action, form.KeyProvider, form.GatewayURL, form.KeyFile)
			}
			runErr = err
			if err == nil {
				text = "Profile saved for new fx processes."
			}
		case "doctor-fix":
			report := readManagementDoctor(ctx, executable, dir, args)
			doctor = &report
			runErr = report.problem
		case "capture-on", "capture-off", "settings-migrate", "mcp-share", "mcp-isolate":
			text, runErr = applyFxSettingsAction(action, dir, form.MCPScope, form.Name)
		case "session-fork":
			text, runErr = managementReadJSON(ctx, executable, dir, args...)
			if runErr == nil {
				fork, runErr = parseSessionFork(text, forkSource)
			}
			claim.release()
		case "completion":
			text, runErr = managementReadLimit(ctx, executable, dir, 1024*1024, args...)
			if runErr != nil {
				text = ""
			}
		case "workspace-add":
			if form.Project == "" {
				form.Project = dir
			}
			if err := management.ValidateDirectories(action, form); err != nil {
				runErr = err
			} else {
				text, runErr = managementRead(ctx, executable, dir, args...)
			}
		default:
			text, runErr = managementRead(ctx, executable, dir, args...)
		}
		s.dispatch(func() {
			state := &s.shell.Tools
			s.toolsJob = false
			if state.Generation != generation {
				return
			}
			// The result is kept even when the sheet was closed meanwhile:
			// a mutation that failed out of sight must be there to read when
			// the user comes back, not dropped as if nothing had happened.
			state.Busy = false
			state.Output = truncateText(managementJobSummary(action, text, runErr), maxToolsTextBytes)
			if doctor != nil {
				state.Doctor = doctor.doctor
				state.Output = truncateText(doctor.output, maxToolsTextBytes)
			}
			if action == "completion" && runErr == nil {
				state.Completion = text
				state.Output = ""
			}
			if fork.ID != "" {
				state.ForkID, state.ForkWorkspace = fork.ID, fork.Workspace
				state.Output = "Created session " + fork.ID
				if fork.FilesComplete != nil && !*fork.FilesComplete {
					state.Output += " · some files could not be copied"
				}
				c.refreshSavedLists()
			}
			s.invalidate()
			if runErr == nil {
				switch action {
				case "logout", "google-disconnect", "provider-set":
					go c.refreshAccountState(s)
				default:
					go s.refreshFxInfo()
				}
			}
		})
	}()
}

// geminiAPIKeyAvailable checks only whether GEMINI_API_KEY is non-empty in the
// environment. Its value is never copied into arguments, forms, or logs.
func geminiAPIKeyAvailable() bool {
	return strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != ""
}

// refreshAccountState refreshes coordinator auth state, default provider,
// available models, and every open window's fx status after login, logout,
// Google disconnect, or default provider change — without closing or disrupting
// any active conversation.
func (c *Coordinator) refreshAccountState(s *ProjectWindow) {
	if c == nil || c.quitting() {
		return
	}
	fxPath := c.fxPathSnapshot()
	dir := ""
	if s != nil {
		dir = s.project
	}
	if fxPath != "" {
		auth := readFxAuth(fxPath, dir)
		c.mu.Lock()
		c.fxAuth = auth
		sessions := append([]*ProjectWindow(nil), c.sessions...)
		c.mu.Unlock()
		for _, win := range sessions {
			if win != nil && win != s {
				win.startFxRefresh()
			}
		}
	}
	if s != nil {
		s.refreshFxInfo()
	}
	if s != nil && fxPath != "" && dir != "" {
		ctx, cancel := context.WithTimeout(s.lifetime(), fxTimeout)
		var (
			providerText string
			provErr      error
			modelsText   string
			modelsErr    error
			wg           sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			providerText, provErr = managementRead(ctx, fxPath, dir, "config", "get", "provider")
		}()
		go func() {
			defer wg.Done()
			modelsText, modelsErr = managementReadJSON(ctx, fxPath, dir, "models", "--json")
		}()
		wg.Wait()
		cancel()
		var defaultProvider string
		if provErr == nil {
			defaultProvider = strings.TrimSpace(providerText)
		}
		var modelList []chrome.ModelInfo
		var modelsOK bool
		if modelsErr == nil {
			var parsed FxModels
			if json.Unmarshal([]byte(modelsText), &parsed) == nil {
				for _, m := range parsed.Models {
					modelList = append(modelList, chrome.ModelInfo{ID: m.ID, Source: m.Source})
				}
				if len(modelList) == 0 {
					for _, id := range parsed.IDs {
						modelList = append(modelList, chrome.ModelInfo{ID: id})
					}
				}
				modelsOK = true
			}
		}
		geminiSet := geminiAPIKeyAvailable()
		s.dispatch(func() {
			st := &s.shell.Tools
			st.GeminiAPIKeySet = geminiSet
			if defaultProvider != "" {
				st.ProviderDefault = defaultProvider
			}
			if modelsOK {
				st.Models = modelList
				st.ModelsProblem = ""
			}
			s.invalidate()
		})
	}
	mygo.App.WhenReady(c.invalidateFxWindows)
}

// managementOutput bounds one captured stream. Each stream keeps its own
// budget and its own truncation flag: stdout is the payload, stderr is the
// diagnostic, and concatenating them would make a warning look like an
// answer (A4).
//
// Capture and progress are separate budgets (O5). The capture is a bounded
// byte buffer; progress is a bounded *line* buffer that only ever sees the
// bytes of the newest Write. Once the capture is full, the pipe is still
// drained and status lines keep arriving — a full capture must not freeze
// the UI at an old retry message.
type managementOutput struct {
	buffer    bytes.Buffer
	truncated bool
	limit     int

	mu sync.Mutex
	// emit, when set, receives the newest non-empty line at most once per
	// progressInterval. It lets a long command report progress without one
	// layout pass per write.
	emit func(string)
	// last is the last publish time; current is the bounded partial line
	// (complete runes only); incomplete holds at most one rune split across
	// two Writes. latest is the newest completed line; pending is the newest
	// line not yet published; published is the last line handed to emit.
	last          time.Time
	current       []byte
	incomplete    [utf8.UTFMax]byte
	incompleteLen int
	lastLine      []byte
	latest        string
	pending       string
	published     string
}

const (
	progressInterval = 250 * time.Millisecond
	// maxProgressLineBytes bounds both the partial-line buffer and every
	// string handed to emit. A 16 MiB line without a newline costs one
	// bounded tail, not one unbounded allocation.
	maxProgressLineBytes = 4 << 10
)

// Write returns the full length of p: the pipe is always drained, even when
// the capture budget is spent. Progress parsing sees the whole chunk before
// the capture is truncated, so the cap cannot hide newer status (O5).
func (b *managementOutput) Write(p []byte) (int, error) {
	n := len(p)
	limit := b.limit
	if limit <= 0 {
		limit = 64 * 1024
	}
	b.mu.Lock()
	room := limit - b.buffer.Len()
	captured := p
	if room < len(p) {
		b.truncated = true
		captured = p[:max(0, room)]
	}
	_, _ = b.buffer.Write(captured)

	emit := b.emit
	var fire string
	if emit != nil {
		b.feed(p)
		// pending must always describe the newest unpublished fact (P6a).
		// When the newest line returns to what was already published, an
		// older throttled line is stale and must be withdrawn.
		switch {
		case b.latest == b.published:
			b.pending = ""
		case b.latest == "":
			// No completed line yet; keep the existing state.
		case time.Since(b.last) >= progressInterval:
			fire = b.latest
			b.published = fire
			b.last = time.Now()
			b.pending = ""
		default:
			// Keep only the newest pending line: a throttled run must
			// never queue one callback per status line.
			b.pending = b.latest
		}
	}
	b.mu.Unlock()
	if fire != "" {
		emit(fire)
	}
	return n, nil
}

// feed consumes only the new bytes, keeping at most one bounded line in
// memory. It handles \n, \r\n and lone \r (progress bars), cross-chunk lines
// and UTF-8 runes split between Writes (P6b): current holds complete runes
// only, while a partially received rune lives in incomplete.
func (b *managementOutput) feed(data []byte) {
	// Only the newest line of a chunk can be published. Keep it as bytes and
	// allocate one string per Write, not one per status line (O5).
	have := false
	for len(data) > 0 {
		i := indexLineEnd(data)
		if i < 0 {
			b.appendSegment(data)
			break
		}
		delimiter := data[i]
		b.appendSegment(data[:i])
		// A rune left unfinished at a line boundary is invalid source data,
		// not a character to publish. current is already valid UTF-8.
		b.incompleteLen = 0
		if trimmed := bytes.TrimSpace(b.current); len(trimmed) > 0 {
			b.lastLine = append(b.lastLine[:0], trimmed...)
			have = true
		}
		b.current = b.current[:0]
		data = data[i+1:]
		if delimiter == '\r' && len(data) > 0 && data[0] == '\n' {
			data = data[1:]
		}
	}
	if have {
		b.latest = string(b.lastLine)
	}
}

// indexLineEnd finds \n or \r without allocating. IndexAny takes a string
// and its general path can allocate per call, which a 2048-line chunk would
// turn into one allocation per status line (O5).
func indexLineEnd(data []byte) int {
	for i, c := range data {
		if c == '\n' || c == '\r' {
			return i
		}
	}
	return -1
}

// appendSegment adds one line fragment. The common all-ASCII case is a single
// bounded append. Otherwise the longest prefix of complete runes is appended
// in bulk, and only the trailing unfinished rune is carried to the next
// Write. Invalid source bytes become U+FFFD rather than leaking into the UI.
func (b *managementOutput) appendSegment(data []byte) {
	if b.incompleteLen == 0 && allASCII(data) {
		b.current = append(b.current, data...)
		b.trimCurrent()
		return
	}
	for len(data) > 0 {
		if b.incompleteLen > 0 {
			total := runeLength(b.incomplete[0])
			if total <= b.incompleteLen {
				b.appendReplacement()
				b.incompleteLen = 0
				continue
			}
			need := total - b.incompleteLen
			if len(data) < need {
				copy(b.incomplete[b.incompleteLen:], data)
				b.incompleteLen += len(data)
				return
			}
			var buf [utf8.UTFMax]byte
			copy(buf[:], b.incomplete[:b.incompleteLen])
			copy(buf[b.incompleteLen:], data[:need])
			r, size := utf8.DecodeRune(buf[:total])
			b.incompleteLen = 0
			if r == utf8.RuneError && size == 1 {
				// The carried bytes never formed a rune; do not consume the
				// new bytes, they belong to the next character.
				b.appendReplacement()
				continue
			}
			b.current = append(b.current, buf[:total]...)
			b.trimCurrent()
			data = data[need:]
			continue
		}
		if i := validRunePrefix(data); i > 0 {
			b.current = append(b.current, data[:i]...)
			b.trimCurrent()
			data = data[i:]
			continue
		}
		if !utf8.FullRune(data) {
			b.incompleteLen = copy(b.incomplete[:], data)
			return
		}
		b.appendReplacement()
		data = data[1:]
	}
}

func allASCII(data []byte) bool {
	for _, c := range data {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// validRunePrefix returns the length of the leading sequence of complete,
// valid runes. It stops before an unfinished or invalid rune so the caller
// can deal with that one explicitly.
func validRunePrefix(data []byte) int {
	i := 0
	for i < len(data) {
		if !utf8.FullRune(data[i:]) {
			break
		}
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		i += size
	}
	return i
}

func runeLength(lead byte) int {
	switch {
	case lead < utf8.RuneSelf:
		return 1
	case lead&0xE0 == 0xC0:
		return 2
	case lead&0xF0 == 0xE0:
		return 3
	case lead&0xF8 == 0xF0:
		return 4
	default:
		return 1
	}
}

func (b *managementOutput) appendReplacement() {
	var buf [utf8.UTFMax]byte
	n := utf8.EncodeRune(buf[:], utf8.RuneError)
	b.current = append(b.current, buf[:n]...)
	b.trimCurrent()
}

// trimCurrent drops whole runes from the head until the tail fits the budget.
// It runs once per appended segment, not once per byte, so a 16 MiB line is
// still linear work with a bounded live buffer (O5/P6b).
func (b *managementOutput) trimCurrent() {
	if len(b.current) <= maxProgressLineBytes {
		return
	}
	cut := len(b.current) - maxProgressLineBytes
	for cut < len(b.current) && !utf8.RuneStart(b.current[cut]) {
		cut++
	}
	if cut >= len(b.current) {
		b.current = b.current[:0]
		return
	}
	b.current = append(b.current[:0], b.current[cut:]...)
}

// flushPending publishes the newest status at the end of a run, including a
// final line that never ended with a newline. It starts no timers or
// goroutines and is idempotent. A callback string is a bounded copy, never a
// window onto the capture's backing buffer.
func (b *managementOutput) flushPending() string {
	b.mu.Lock()
	emit := b.emit
	if emit != nil && len(b.current) > 0 {
		// current is valid UTF-8 and already bounded; a rune still split at
		// the end of the stream is not a fact we can publish.
		if text := strings.TrimSpace(string(b.current)); text != "" {
			b.latest = text
			b.pending = text
		}
		b.current = b.current[:0]
		b.incompleteLen = 0
	}
	// pending must describe the newest unpublished fact (P6a).
	if b.pending != "" && b.pending != b.latest {
		b.pending = b.latest
	}
	if b.pending == b.published {
		b.pending = ""
	}
	line := b.pending
	if emit == nil || line == "" {
		b.pending = ""
		b.mu.Unlock()
		return ""
	}
	b.published = line
	b.pending = ""
	b.last = time.Now()
	b.mu.Unlock()
	emit(line)
	return line
}

// liveSummary says what the read established: fx's own count when it sent
// one, otherwise that the rows are merely what was listed, plus any entries
// that could not be read. A missing count must not become zero.
func liveSummary(report fxlive.Report) string {
	var b strings.Builder
	if report.Count != nil {
		fmt.Fprintf(&b, "%d live session(s)", *report.Count)
	} else {
		fmt.Fprintf(&b, "%d live session(s) listed · count not reported", len(report.Agents))
	}
	if report.Skipped > 0 {
		fmt.Fprintf(&b, " · %d not shown", report.Skipped)
	}
	if report.Partial {
		fmt.Fprintf(&b, " · list is partial")
	}
	if report.Ambiguous > 0 {
		fmt.Fprintf(&b, " · %d ambiguous (cannot be queried)", report.Ambiguous)
	}
	return b.String()
}

func liveAgents(in []fxlive.Agent) []chrome.LiveAgent {
	var out []chrome.LiveAgent
	var walk func(fxlive.Agent, int)
	walk = func(agent fxlive.Agent, depth int) {
		out = append(out, chrome.LiveAgent{
			CLIRef: agent.CLIRef, UIKey: agent.UIKey, Name: agent.Name, Title: agent.Title, State: agent.State,
			Model: agent.Model, Profile: agent.Profile, Workspace: agent.Workspace, Depth: depth,
			Ambiguous: agent.Ambiguous, Note: agent.Note, PID: agent.PID,
		})
		for _, child := range agent.Agents {
			walk(child, depth+1)
		}
	}
	for _, agent := range in {
		walk(agent, 0)
	}
	return out
}

func decodeDoctor(text string, err error) (FxDoctor, bool) {
	return fxcli.ParseDoctor([]byte(text), err)
}

func managementRead(ctx context.Context, executable, dir string, args ...string) (string, error) {
	return managementReadLimit(ctx, executable, dir, 64*1024, args...)
}

// managementJSONBytes is the capture budget for a --json document a native
// page decodes. It matches fxcli's query budget. The 64 KiB text budget is
// sized for output shown as text; applied to documents it refused an
// ordinary `mcp show` of a server with many tools and a 100-session history
// page. The cap is not a promise about how large fx's documents may be.
const managementJSONBytes = 2 << 20

// errOutputTooLarge marks a capture that hit its budget.
var errOutputTooLarge = errors.New("output exceeded")

// managementReadJSON reads one --json document. A document that did not fit
// is not returned at all: its prefix is neither an answer nor a message, and
// the pages used to print that raw prefix as the problem.
func managementReadJSON(ctx context.Context, executable, dir string, args ...string) (string, error) {
	text, err := managementReadLimit(ctx, executable, dir, managementJSONBytes, args...)
	if errors.Is(err, errOutputTooLarge) || errors.Is(err, exec.ErrWaitDelay) {
		return "", err
	}
	return text, err
}

// maxProblemTextBytes bounds fx's own text when a page shows it as the
// reason a read failed.
const maxProblemTextBytes = 2 << 10

// readProblem picks the sentence a page shows for a failed read: fx's own
// short text when it sent one, otherwise the error, otherwise fallback. A
// long stdout is a document that did not decode, not a message.
func readProblem(text string, err error, fallback string) string {
	if text = strings.TrimSpace(text); text != "" && len(text) <= maxProblemTextBytes {
		return text
	}
	if err != nil {
		return err.Error()
	}
	return fallback
}

// incompleteOutput is the error for a stream that never reached EOF. It
// answers errors.Is(err, exec.ErrWaitDelay), which is how the rest of the
// code asks, and reads as a sentence where a page shows it.
type incompleteOutput struct{}

func (incompleteOutput) Error() string {
	return "fx exited while another process still held its output open, so the result is incomplete"
}

func (incompleteOutput) Is(target error) bool { return target == exec.ErrWaitDelay }

// maxToolsTextBytes bounds raw fx text a page shows. The document budget is
// for decoding; a document that could not be used must not reach the sheet
// at that size.
const maxToolsTextBytes = 64 << 10

// fxStreams is one finished fx invocation. The two streams stay separate,
// each with its own truncation flag, and the exit/cancel/timeout outcome is
// explicit rather than inferred from an empty string (A4).
type fxStreams struct {
	op              string
	stdout, stderr  string
	stdoutTruncated bool
	stderrTruncated bool
	// incomplete means a stream never reached EOF: the process exited while
	// something else still held the pipe. The captured bytes are a prefix.
	incomplete bool
	exitCode   int
	exited     bool
	exitStatus string
	startErr   error
	canceled   bool
	timedOut   bool
	err        error
	// askStream holds the single-pass decoded state for `fx ask --stream-events`
	// when stdout was consumed by askStreamSink. Nil for generic commands.
	askStream *askStreamSnapshot
}

// fxCommandOp extracts a safe operation label ("fx <subcommand>") from argv
// without echoing user prompts, system prompts, config values, or file paths.
// Global options that fx accepts before its subcommand are skipped.
func fxCommandOp(args []string) string {
	sub := ""
	subIdx := -1
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch arg {
		case "--context-limit", "--add-dir", "--profile", "--project", "--cwd", "--config", "-C":
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		sub = arg
		subIdx = i
		break
	}
	if sub == "" {
		return "fx"
	}
	if subIdx+1 < len(args) && isKnownFxSubAction(sub, args[subIdx+1]) {
		return "fx " + sub + " " + args[subIdx+1]
	}
	return "fx " + sub
}

func isKnownFxSubAction(sub, next string) bool {
	switch sub {
	case "mcp":
		switch next {
		case "list", "show", "add", "remove", "approve", "reject", "login", "logout":
			return true
		}
	case "config":
		switch next {
		case "list", "get", "set", "unset", "schema":
			return true
		}
	case "slack":
		switch next {
		case "status", "install", "refresh":
			return true
		}
	case "workspace":
		switch next {
		case "add", "remove", "list":
			return true
		}
	case "sessions":
		return next == "convert"
	case "session":
		return next == "recover" || next == "delete"
	case "profile":
		switch next {
		case "list", "show", "use", "create", "delete":
			return true
		}
	case "skills":
		switch next {
		case "list", "show", "install", "remove":
			return true
		}
	}
	return false
}

func boundedProblemText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	text = strings.ToValidUTF8(text, "")
	if len(text) <= maxProblemTextBytes {
		return text
	}
	return strings.TrimSpace(boundUTF8(text, maxProblemTextBytes)) + "…"
}

func managementStreams(ctx context.Context, executable, dir string, limit int, args ...string) fxStreams {
	return runManagementStreams(ctx, executable, dir, limit, false, nil, nil, args...)
}

// managementStreamsProgress is managementStreams with a throttled stderr
// sink. Quick Ask uses it so a long turn shows fx's latest line instead of
// nothing until the process exits.
func managementStreamsProgress(ctx context.Context, executable, dir string, limit int, progress func(string), args ...string) fxStreams {
	return runManagementStreams(ctx, executable, dir, limit, false, progress, nil, args...)
}

// runAskStream executes `fx ask --stream-events`, decoding JSONL frames in a
// single pass with separate budgets for stdout bytes, protocol frame size,
// bounded tool progress, and stderr diagnostics.
func runAskStream(ctx context.Context, executable, dir string, limit int, stderrProgress, toolProgress func(string), args ...string) fxStreams {
	return runManagementStreams(ctx, executable, dir, limit, true, stderrProgress, toolProgress, args...)
}

func runManagementStreams(ctx context.Context, executable, dir string, limit int, streamEvents bool, stderrProgress, toolProgress func(string), args ...string) fxStreams {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 100 * time.Millisecond
	if streamEvents && runtime.GOOS != "windows" {
		// Give fx a bounded opportunity to save an interrupted Ask turn.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = time.Second
	}
	if limit <= 0 {
		limit = 64 * 1024
	}
	var stderr managementOutput
	stderr.limit = 32 * 1024
	stderr.emit = stderrProgress

	var stdoutWriter io.Writer
	var rawStdout managementOutput
	var askSink *askStreamSink
	if streamEvents {
		askSink = newAskStreamSink(limit, maxAskResultFrame, toolProgress)
		stdoutWriter = askSink
	} else {
		rawStdout.limit = limit
		stdoutWriter = &rawStdout
	}

	// Completeness is observed directly. cmd.Run reports an unfinished
	// stream only when the process had no other error, so a non-zero exit
	// hid it: an exit-1 doctor whose stdout was still held open was decoded
	// as a whole report.
	complete, err := cmdlimit.Run(cmd, stdoutWriter, &stderr)
	if !complete {
		err = errors.Join(err, incompleteOutput{})
	}
	// The process is done, so a status line that was held back by the
	// throttle is now final. Publish it once, then never again (O5).
	stderr.flushPending()

	var stdoutText string
	var stdoutTruncated bool
	var askSnap *askStreamSnapshot
	if askSink != nil {
		askSnap = askSink.finish()
		stdoutTruncated = askSnap.stdoutTruncated
	} else {
		stdoutText = strings.TrimSpace(rawStdout.buffer.String())
		stdoutTruncated = rawStdout.truncated
	}
	op := fxCommandOp(args)
	streams := fxStreams{
		op:              op,
		stdout:          stdoutText,
		stderr:          strings.TrimSpace(stderr.buffer.String()),
		stdoutTruncated: stdoutTruncated,
		stderrTruncated: stderr.truncated,
		incomplete:      !complete,
		askStream:       askSnap,
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			streams.exitCode = exitErr.ExitCode()
			streams.exited = true
			streams.exitStatus = exitErr.Error()
		}
		streams.canceled = errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled
		streams.timedOut = errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
			err = errors.Join(err, ctxErr)
		}
		if cmd.Process == nil && !streams.exited && !streams.canceled && !streams.timedOut {
			streams.startErr = err
		}
		streams.err = fmt.Errorf("%s: %w", op, err)
		if diag := boundedProblemText(streams.stderr); diag != "" {
			streams.err = fmt.Errorf("%w: %s", streams.err, diag)
		}
		if streams.stderrTruncated {
			streams.err = fmt.Errorf("%w [stderr truncated]", streams.err)
		}
	}
	return streams
}

func managementReadLimit(ctx context.Context, executable, dir string, limit int, args ...string) (string, error) {
	streams := managementStreams(ctx, executable, dir, limit, args...)
	if streams.err != nil {
		// stdout stays the command's stdout; stderr is already part of the
		// error, never a replacement answer.
		return streams.stdout, streams.err
	}
	if streams.stdoutTruncated {
		// A cut-off JSON document is not a smaller result. Report the cap
		// here, where the caller cannot mistake the prefix for the whole
		// answer (A4).
		op := streams.op
		if op == "" {
			op = fxCommandOp(args)
		}
		return streams.stdout, fmt.Errorf("%s: %w %d KiB", op, errOutputTooLarge, limit/1024)
	}
	var formatted bytes.Buffer
	if json.Indent(&formatted, []byte(streams.stdout), "", "  ") == nil {
		return formatted.String(), nil
	}
	return streams.stdout, nil
}

type managementReadResult struct {
	output         string
	problem        error
	details        []chrome.DetailSection
	doctor         []chrome.DoctorCheck
	credits        string
	slack          chrome.SlackStatus
	models         []chrome.ModelInfo
	modelsProblem  string
	mcps           []chrome.MCPServerInfo
	mcpDetail      *chrome.MCPServerDetail
	mcpProblem     string
	session        *chrome.SessionDetail
	sessionProblem string
	live           []chrome.LiveAgent
	liveProblem    string
	profiles       []chrome.ProfileInfo
}

// The management pages' models are the presenter's: it maps fx's JSON into
// rows, sections and labels. These adapters keep the app's names for them.
func detailsSections(status *FxStatus, permissions *FxPermissions, usage *FxUsage, failures []string) []chrome.DetailSection {
	return presenter.Details(status, permissions, usage, failures)
}

func sessionDetailView(d *FxSessionDetail) *chrome.SessionDetail { return presenter.SessionDetail(d) }

// valueOr keeps a blank form value from rendering as an empty cell.
func valueOr(value, fallback string) string { return presenter.ValueOr(value, fallback) }

// apiText renders a JSON value as compact text.
func apiText(raw json.RawMessage) string { return presenter.APIText(raw) }

// rawPresent reports whether fx sent a field rather than null.
func rawPresent(raw json.RawMessage) bool { return presenter.RawPresent(raw) }

func slackStatusView(s *FxSlackStatus) chrome.SlackStatus { return presenter.SlackStatus(s) }

func readManagementDoctor(ctx context.Context, executable, dir string, args []string) managementReadResult {
	var result managementReadResult
	text, err := managementReadJSON(ctx, executable, dir, args...)
	doctor, ok := decodeDoctor(text, err)
	if ok {
		for _, check := range doctor.Checks {
			result.doctor = append(result.doctor, chrome.DoctorCheck{Name: check.Name, Status: check.Status, Detail: check.Detail})
		}
		for _, issue := range doctor.MCP.ConfigurationIssues {
			result.doctor = append(result.doctor, chrome.DoctorCheck{Name: "mcp", Status: "warn", Detail: issue})
		}
		if rawPresent(doctor.MCP.InspectionError) {
			result.doctor = append(result.doctor, chrome.DoctorCheck{Name: "mcp", Status: "warn", Detail: apiText(doctor.MCP.InspectionError)})
		}
		result.output = fmt.Sprintf("%d ok · %d warning · %d failed", doctor.OKCount, doctor.WarnCount, doctor.FailCount)
	} else {
		// The doctor page has no separate problem line, so the reason
		// has to be the output: without it the page kept "Reading fx…".
		result.output, result.problem = readProblem(text, err, "fx doctor did not return a report"), err
	}
	return result
}

func (c *Coordinator) readManagement(s *ProjectWindow, action string, args []string) {
	state := &s.shell.Tools
	period := state.Period
	chat := s.chat
	if period == "" {
		period = "month"
	}
	if action == "details" && period != "today" && period != "7d" && period != "month" {
		state.Output = "Choose today, 7d or month"
		s.invalidate()
		return
	}
	state.Generation++
	generation := state.Generation
	state.Busy = true
	state.Output = "Reading fx…"
	s.invalidate()
	executable, dir := c.fxPathSnapshot(), s.project
	doctorAction := action == "doctor" || action == "doctor-deep"
	timeout := fxTimeout
	switch action {
	case "doctor-deep":
		timeout = 10 * time.Minute
	case "mcp-show":
		// `mcp show` connects to the server to report status and tools.
		timeout = 60 * time.Second
	}
	scope, stop := s.scope("management-read")
	go func() {
		defer stop()
		ctx, cancel := context.WithTimeout(scope, timeout)
		defer cancel()
		result := managementReadResult{}
		switch action {
		case "models":
			text, err := managementReadJSON(ctx, executable, dir, "models", "--json")
			var models FxModels
			if err == nil && json.Unmarshal([]byte(text), &models) == nil {
				for _, model := range models.Models {
					result.models = append(result.models, chrome.ModelInfo{ID: model.ID, Source: model.Source})
				}
				if len(result.models) == 0 {
					for _, id := range models.IDs {
						result.models = append(result.models, chrome.ModelInfo{ID: id})
					}
				}
				result.output = fmt.Sprintf("%d model(s) available", len(result.models))
				if models.MoreCount > 0 {
					result.output += fmt.Sprintf(" · %d more hidden", models.MoreCount)
				}
				if models.PrivateModelsHidden {
					result.output += " · private models hidden"
				}
			} else {
				result.output, result.problem = text, err
				if err != nil {
					result.modelsProblem = readProblem(text, err, "fx returned unreadable model JSON")
				} else {
					result.modelsProblem = readProblem("", nil, "fx returned unreadable model JSON")
				}
			}
		case "mcp-list":
			text, err := managementReadJSON(ctx, executable, dir, args...)
			var list FxMCPList
			if err == nil && json.Unmarshal([]byte(text), &list) == nil {
				for _, server := range list.Servers {
					result.mcps = append(result.mcps, chrome.MCPServerInfo{
						Name: server.Name, Source: server.Source, File: server.File,
						Transport: server.Transport, Status: server.Status, Error: server.Error,
					})
				}
				result.output = fmt.Sprintf("%d MCP server(s)", len(result.mcps))
			} else {
				result.output, result.problem = text, err
				result.mcpProblem = readProblem(text, err, "fx returned unreadable MCP JSON")
			}
		case "mcp-show":
			text, err := managementReadJSON(ctx, executable, dir, args...)
			var show FxMCPShow
			if err == nil && json.Unmarshal([]byte(text), &show) == nil {
				detail := &chrome.MCPServerDetail{
					MCPServerInfo: chrome.MCPServerInfo{
						Name: show.Name, Source: show.Source, File: show.File,
						Transport: show.Transport, Status: show.Status, Error: show.Error,
					},
					Version: show.Version, URL: show.URL, Command: show.Command,
				}
				for _, tool := range show.Tools {
					detail.Tools = append(detail.Tools, chrome.MCPToolInfo{Name: tool.Name, Description: tool.Description})
				}
				result.mcpDetail = detail
				result.output = fmt.Sprintf("%s · %s", valueOr(show.Name, "MCP server"), valueOr(show.Status, "unknown status"))
			} else {
				result.output, result.problem = text, err
				result.mcpProblem = readProblem(text, err, "fx returned unreadable MCP JSON")
			}
		case "session-inspect":
			// A saved conversation can be large; the native view only keeps
			// excerpts, but the JSON must parse before those can be built.
			text, err := managementReadLimit(ctx, executable, dir, 512*1024, args...)
			var detail FxSessionDetail
			if err == nil && json.Unmarshal([]byte(text), &detail) == nil {
				result.session = sessionDetailView(&detail)
				result.output = fmt.Sprintf("Session %s · %d turn(s)", detail.ID, len(detail.History))
			} else {
				result.output, result.problem = text, err
				result.sessionProblem = readProblem(text, err, "fx returned unreadable session JSON")
			}
		case "details":
			var status FxStatus
			var permissions FxPermissions
			var usage FxUsage
			var statusFail, permFail, usageFail string
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				if text, err := managementReadJSON(ctx, executable, dir, "status", "--json"); err != nil {
					statusFail = "Status: " + readProblem(text, err, "fx status failed")
				} else if json.Unmarshal([]byte(text), &status) != nil {
					statusFail = "Status: fx returned unreadable JSON"
				}
			}()
			go func() {
				defer wg.Done()
				if text, err := managementReadJSON(ctx, executable, dir, "permissions", "--json"); err != nil {
					permFail = "Permissions: " + readProblem(text, err, "fx permissions failed")
				} else if json.Unmarshal([]byte(text), &permissions) != nil {
					permFail = "Permissions: fx returned unreadable JSON"
				}
			}()
			go func() {
				defer wg.Done()
				if used, err := chat.googleUsage(ctx, &usage); used {
					if err != nil {
						usageFail = "Google usage: " + err.Error()
					}
					return
				}
				if text, err := managementReadJSON(ctx, executable, dir, "usage", "--period", period, "--json"); err != nil {
					usageFail = "Usage: " + readProblem(text, err, "fx usage failed")
				} else if json.Unmarshal([]byte(text), &usage) != nil {
					usageFail = "Usage: fx returned unreadable JSON"
				}
			}()
			wg.Wait()
			var failures []string
			for _, f := range []string{statusFail, permFail, usageFail} {
				if f != "" {
					failures = append(failures, f)
				}
			}
			var statusPtr *FxStatus
			var permissionsPtr *FxPermissions
			var usagePtr *FxUsage
			if status.Model != "" || status.Workspace != "" {
				statusPtr = &status
			}
			if permissions.Mode != "" || permissions.Rules != nil {
				permissionsPtr = &permissions
			}
			if usage.Period != "" || usage.Source != "" {
				usagePtr = &usage
			}
			result.details = detailsSections(statusPtr, permissionsPtr, usagePtr, failures)
		case "config-list", "config-get", "config-schema", "config-schema-project":
			result.output, result.problem = managementReadJSON(ctx, executable, dir, args...)
		case "doctor", "doctor-deep":
			result = readManagementDoctor(ctx, executable, dir, args)
		case "sessions-live":
			text, err := managementReadJSON(ctx, executable, dir, args...)
			if err != nil {
				result.output, result.problem = text, err
				result.liveProblem = readProblem(text, err, "fx failed to list live sessions")
				break
			}
			report, parseErr := fxlive.Parse([]byte(text))
			if parseErr == nil {
				result.live = liveAgents(report.Agents)
				result.output = liveSummary(report)
			} else {
				result.output = text
				result.liveProblem = parseErr.Error()
			}
		case "profiles":
			root, rootErr := fxhome.Root()
			if rootErr != nil {
				root = ""
			}
			scan := fxprofile.ScanContext(ctx, root, dir)
			for _, profile := range scan.Profiles {
				result.profiles = append(result.profiles, chrome.ProfileInfo{
					Name: profile.Name, Source: profile.Source, Path: profile.Path,
					Description: profile.Description, Permission: profile.Permission,
					Model: profile.Model, Effort: profile.Effort, PromptMode: profile.PromptMode,
					Tools: profile.Tools, Ignored: profile.Ignored,
					RepoPermissionIgnored: profile.RepoPermissionIgnored,
					Problem:               profile.Problem, PromptPreview: profile.PromptPreview,
				})
			}
			notes := append([]string(nil), scan.Problems...)
			if rootErr != nil {
				notes = append([]string{rootErr.Error()}, notes...)
			}
			if scan.Partial {
				notes = append(notes, "Profile scan stopped early.")
			}
			if len(notes) > 0 {
				// An incomplete scan is not "no profiles": say what was
				// skipped and why (P4).
				result.problem = errors.New(strings.Join(notes, "; "))
			}
			result.output = fmt.Sprintf("%d profile(s)", len(result.profiles))
		case "credits":
			text, err := managementReadJSON(ctx, executable, dir, "credits", "--json")
			result.credits, result.problem = presentCredits(text, err)
		case "slack-status":
			text, err := managementReadJSON(ctx, executable, dir, "slack", "status", "--json")
			var slack FxSlackStatus
			if err == nil {
				err = json.Unmarshal([]byte(text), &slack)
			}
			if err == nil {
				result.slack = slackStatusView(&slack)
				result.output = "Slack status read from fx."
			} else {
				result.problem = err
				result.output = text
			}
		default:
			result.output, result.problem = managementRead(ctx, executable, dir, args...)
		}
		if result.problem != nil && action != "details" && !doctorAction && action != "slack-status" {
			if result.output != "" {
				result.output += "\n"
			}
			result.output += result.problem.Error()
		}
		s.dispatch(func() {
			state := &s.shell.Tools
			if state.Generation != generation || !state.Open {
				return
			}
			state.Busy = false
			state.Output = truncateText(result.output, maxToolsTextBytes)
			if action == "config-schema" || action == "config-schema-project" {
				keys, err := fxconfig.DeprecatedKeys([]byte(result.output))
				if err != nil {
					state.SchemaDeprecated = nil
				} else {
					state.SchemaDeprecated = keys
				}
			}
			if action == "details" {
				state.Details = result.details
			}
			if doctorAction {
				state.Doctor = result.doctor
			}
			if action == "credits" {
				state.Credits = truncateText(result.credits, maxToolsTextBytes)
			}
			if action == "slack-status" {
				state.SlackLoaded = result.problem == nil
				state.Slack = result.slack
				state.SlackProblem = ""
				if result.problem != nil {
					state.SlackProblem = result.problem.Error()
				}
			}
			if action == "models" {
				state.Models = result.models
				state.ModelsProblem = result.modelsProblem
			}
			if action == "mcp-list" {
				state.MCPServers = result.mcps
				state.MCPProblem = result.mcpProblem
			}
			if action == "mcp-show" {
				state.MCPDetail = result.mcpDetail
				state.MCPProblem = result.mcpProblem
			}
			if action == "session-inspect" {
				state.SessionView = result.session
				state.SessionProblem = result.sessionProblem
			}
			if action == "sessions-live" {
				state.Live = result.live
				state.LiveProblem = result.liveProblem
			}
			if action == "profiles" {
				state.Profiles = result.profiles
			}
			s.invalidate()
		})
	}()
}
