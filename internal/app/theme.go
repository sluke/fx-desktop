package app

import (
	"context"
	"fmt"
	"strings"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxcli"
)

type themeSnapshot struct {
	list *fxcli.ThemeList
	show *fxcli.ThemeShow
	err  error
}

func readThemeSnapshot(ctx context.Context, fxPath, dir string) themeSnapshot {
	list, listErr := fxcli.ReadThemeList(ctx, fxPath, dir)
	show, showErr := fxcli.ReadThemeShow(ctx, fxPath, dir)
	err := showErr
	if err == nil {
		err = listErr
	}
	return themeSnapshot{list: list, show: show, err: err}
}

func applyThemeSnapshot(state *chrome.ManagementState, snap themeSnapshot) {
	state.ThemeRevision++
	if snap.list != nil {
		rows := make([]chrome.ThemeInfo, 0, len(snap.list.Themes))
		for _, entry := range snap.list.Themes {
			rows = append(rows, chrome.ThemeInfo{
				Name:    entry.Name,
				Source:  entry.Source,
				Mode:    entry.Mode,
				About:   entry.About,
				File:    entry.File,
				Mod:     entry.Mod,
				Problem: entry.Problem,
				Current: entry.Current,
			})
		}
		state.ThemeList = rows
	}
	if snap.show != nil {
		state.ThemeLoaded = true
		state.ThemeValue = snap.show.Value
		state.ThemeShown = snap.show.Shown
		if state.ThemeShown == "" {
			state.ThemeShown = snap.show.Value
		}
		state.ThemeOrigin = snap.show.Origin
		state.ThemeVariable = snap.show.Variable
		state.ThemeSource = snap.show.Source
		state.ThemeMode = snap.show.Mode
		state.ThemeFile = snap.show.File
		state.ThemeProblems = formatThemeProblems(snap.show.Problems)
		if strings.TrimSpace(state.ThemeInput) == "" && snap.show.Value != "" {
			state.ThemeInput = snap.show.Value
		}
	}
	if snap.err != nil {
		state.ThemeProblem = snap.err.Error()
	} else {
		state.ThemeProblem = ""
	}
}

func formatThemeProblems(problems []fxcli.ThemeProblem) []string {
	if len(problems) == 0 {
		return nil
	}
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		if formatted := strings.TrimSpace(p.Format()); formatted != "" {
			out = append(out, formatted)
		}
	}
	return out
}

// loadThemeStateBackground populates the Rules page's fx theme section when the
// page opens without contending with allowlist-load's Busy flag.
func (c *Coordinator) loadThemeStateBackground(s *ProjectWindow) {
	if c == nil || s == nil || c.quitting() {
		return
	}
	fxPath, dir := c.fxPathSnapshot(), s.project
	if fxPath == "" {
		return
	}
	s.shell.Tools.ThemeRevision++
	revision := s.shell.Tools.ThemeRevision
	scope, stop := s.scope("theme-read")
	go func() {
		defer stop()
		snap := readThemeSnapshot(scope, fxPath, dir)
		if scope.Err() != nil {
			return
		}
		s.dispatch(func() {
			if c.quitting() || s.shell.Tools.ThemeRevision != revision || !s.shell.Tools.Open || c.fxPathSnapshot() != fxPath {
				return
			}
			applyThemeSnapshot(&s.shell.Tools, snap)
			s.invalidate()
		})
	}()
}

// runThemeAction executes theme-refresh, theme-check, or theme-set off the UI
// thread. Writing a theme always reads back `fx theme list --json` and
// `fx theme show --json` so FX_THEME overrides, custom theme warnings, and
// persisted settings are shown truthfully.
func (c *Coordinator) runThemeAction(s *ProjectWindow, action string) {
	state := &s.shell.Tools
	if state.Busy {
		return
	}
	target := strings.TrimSpace(state.ThemeInput)
	if action == "theme-check" && target == "" {
		target = strings.TrimSpace(state.ThemeValue)
	}
	if (action == "theme-set" || action == "theme-check") && target == "" {
		state.ThemeProblem = "Enter or choose a theme name."
		state.Output = state.ThemeProblem
		s.invalidate()
		return
	}

	s.cancelFeature("theme-read")
	state.ThemeRevision++
	state.Generation++
	generation := state.Generation
	state.Busy = true
	state.ThemeProblem = ""
	isMutation := action == "theme-set"
	if isMutation {
		s.toolsJob = true
		state.Output = "Applying fx theme…"
	} else {
		state.Output = "Reading fx themes…"
	}
	s.invalidate()

	fxPath, dir := c.fxPathSnapshot(), s.project
	scopeName := "management-read"
	if isMutation {
		scopeName = "management"
	}
	scope, stop := s.scope(scopeName)
	go func() {
		defer stop()
		var snap themeSnapshot
		var check *fxcli.ThemeCheck
		var setRes *fxcli.ThemeSetResult
		var opErr error
		switch action {
		case "theme-refresh":
			snap = readThemeSnapshot(scope, fxPath, dir)
			opErr = snap.err
		case "theme-check":
			check, opErr = fxcli.ReadThemeCheck(scope, fxPath, dir, target)
		case "theme-set":
			setRes, opErr = fxcli.SetTheme(scope, fxPath, dir, target)
			// Always read back current state so settings vs FX_THEME override
			// and any custom theme problems reflect fx's real view.
			snap = readThemeSnapshot(scope, fxPath, dir)
		}
		s.dispatch(func() {
			st := &s.shell.Tools
			if isMutation {
				s.toolsJob = false
			}
			if st.Generation != generation {
				return
			}
			st.Busy = false
			if action == "theme-refresh" || action == "theme-set" {
				applyThemeSnapshot(st, snap)
			}
			switch action {
			case "theme-refresh":
				if opErr != nil {
					st.Output = opErr.Error()
				} else {
					st.Output = fmt.Sprintf("Loaded %d fx themes", len(st.ThemeList))
				}
			case "theme-check":
				if opErr != nil {
					st.ThemeProblem = opErr.Error()
					st.Output = opErr.Error()
					st.ThemeCheckSummary = ""
					st.ThemeCheckProblems = nil
				} else if check != nil {
					st.ThemeProblem = ""
					st.ThemeCheckProblems = formatThemeProblems(check.Problems)
					summary := strings.TrimSpace(check.Summary)
					if summary == "" {
						summary = fmt.Sprintf("%s · %s (%d errors, %d warnings)", check.Target, check.Outcome, check.Errors, check.Warnings)
					}
					st.ThemeCheckSummary = summary
					st.Output = summary
				}
			case "theme-set":
				if opErr != nil {
					st.ThemeProblem = opErr.Error()
					st.Output = opErr.Error()
				} else if setRes != nil {
					if snap.err != nil {
						st.Output = fmt.Sprintf("Saved fx theme %q. Refresh failed: %v", setRes.Value, snap.err)
						s.invalidate()
						return
					}
					st.ThemeProblem = ""
					st.ThemeInput = setRes.Value
					msg := fmt.Sprintf("Saved fx theme %q", setRes.Value)
					if st.ThemeVariable != "" {
						msg += fmt.Sprintf(" (overridden by %s=%s in this environment)", st.ThemeVariable, st.ThemeShown)
					}
					st.Output = msg
				}
			}
			s.invalidate()
		})
	}()
}

// The interactive picker previews the whole terminal, including custom
// themes. Only fx handles saving (Enter) or reverting (Escape).
func (c *Coordinator) previewTheme(s *ProjectWindow) bool {
	run, err := c.startConsoleRun(s, "fx /theme")
	if err != nil {
		s.shell.Tools.Output = err.Error()
		s.chatUI.AttachError = err.Error()
		s.invalidate()
		return false
	}
	s.shell.Tools.Open = false
	run.interactiveFx, run.focusPending = true, true
	s.shell.ConsoleExpanded = true
	run.done = func(int) { s.shell.Tools.ThemeLoaded = false; go s.refreshFxInfo() }
	// Prefill without submitting anything. Startup can also present an
	// approval or authentication prompt, which must never receive Enter.
	run.term.Send([]byte("/theme"))
	s.invalidate()
	return true
}
