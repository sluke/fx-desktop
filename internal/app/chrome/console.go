package chrome

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ConsoleRun is one fx command run (fx doctor, fx pr, fx login …) as the
// console drawer lists it (§4.7).
//
// A run outlives its process: the tab keeps the output and the exit code, so
// "what did doctor say" is still answerable an hour later. That is the whole
// difference between a console and a terminal window that closes on exit.
type ConsoleRun struct {
	// ID identifies the tab, so a click can select this run rather than
	// whichever one happens to be on screen.
	ID uint64
	// Title is what the tab is called: the command fx was asked to run.
	Title string
	// Command is the exact invocation, for the tab's tooltip.
	Command string
	// Exited is true once the process ended; Exit is its code then. A code
	// is not a guess: it is what the process reported.
	Exited bool
	Exit   int
}

// ConsoleData is the console drawer: the runs this window has started, and how
// to draw the one on screen.
type ConsoleData struct {
	// Runs are the runs in the order they started.
	Runs []ConsoleRun
	// Body draws the active run's terminal. The app owns the terminal and
	// chrome never reaches into it — and a test can hand in a stand-in.
	Body func()
}

const (
	// consoleHeight is the drawer's height. A terminal needs rows to be
	// worth showing; this is about a dozen at the app's font size, and ⌘J
	// gives the room back to the conversation. The shell's divider drags
	// columns, not rows, so this is fixed rather than a grip that would not
	// move.
	consoleHeight    = 268
	consoleTabHeight = 32
)

// consoleDrawer is the run log: one tab per run over one terminal. It sits at
// the bottom of the window, below the work it belongs to, and shows only where
// a window has runs to show.
func consoleDrawer(h Host, sh *ShellState, p Palette) {
	consoleDrawerFrom(func() Host { return h }, func() Palette { return p }, sh)
}

func consoleDrawerFrom(read func() Host, colors func() Palette, sh *ShellState) {
	expanded := func() bool {
		read()
		return sh.ConsoleExpanded
	}
	ui.Column().Style(
		s.Width(s.Fill), s.MinHeight(0),
		s.Background(func() s.Color { return colors().Surface }),
		s.BorderColor(func() s.Color { return colors().Hairline }),
		s.BorderWidth(1, 0, 0, 0),
		s.Grow(func() float32 {
			if expanded() {
				return 1
			}
			return 0
		}),
		s.Dynamic(func() s.Attr {
			if expanded() {
				return s.Height(s.Auto)
			}
			return s.Of(s.NoShrink(true), s.Height(consoleHeight))
		}),
	).Children(func() {
		ui.DynamicOn(func() consoleTabsKey {
			return consoleTabsDynamicKey(read(), sh, colors())
		}, func(consoleTabsKey) {
			consoleTabs(read(), sh, colors())
		})
		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Background(func() s.Color { return colors().TermBG })).Children(func() {
			type terminalKey struct {
				run            uint64
				mounted, empty bool
			}
			ui.DynamicOn(func() terminalKey {
				d := read().Console
				return terminalKey{run: sh.ConsoleRun, mounted: d.Body != nil, empty: len(d.Runs) == 0}
			}, func(key terminalKey) {
				switch {
				case key.empty:
					emptyState(colors(), IconTerminal, "No runs yet · fx doctor, fx pr and fx login land here")
				case key.mounted:
					read().Console.Body()
				default:
					emptyState(colors(), IconTerminal, "This run has no output to show")
				}
			})
		})
	})
}

type consoleTabsKey struct {
	run          uint64
	expanded     bool
	openShell    bool
	toggle       bool
	selectRun    bool
	closeRun     bool
	surfaceR     uint8
	surfaceG     uint8
	surfaceB     uint8
	runsHash     uint64
}

func consoleTabsDynamicKey(h Host, sh *ShellState, p Palette) consoleTabsKey {
	hash := fnvInit()
	for _, run := range h.Console.Runs {
		hash = fnvUint64(hash, run.ID)
		hash = fnvStr(hash, run.Title)
		hash = fnvStr(hash, run.Command)
		hash = fnvBool(hash, run.Exited)
		hash = fnvInt(hash, run.Exit)
	}
	return consoleTabsKey{
		run:       sh.ConsoleRun,
		expanded:  sh.ConsoleExpanded,
		openShell: h.Actions.OpenConsoleShell != nil,
		toggle:    h.Actions.ToggleConsole != nil,
		selectRun: h.Actions.SelectConsole != nil,
		closeRun:  h.Actions.CloseConsoleRun != nil,
		surfaceR:  p.Surface.R,
		surfaceG:  p.Surface.G,
		surfaceB:  p.Surface.B,
		runsHash:  hash,
	}
}

func consoleTabs(h Host, sh *ShellState, p Palette) {
	d := h.Console

	ui.Row().Style(s.NoShrink(true), s.Width(s.Fill), s.Height(consoleTabHeight), s.Align(s.Center), s.Gap(Space4), s.Padding(Space0, Space4), s.Background(p.Surface), s.BorderColor(p.Hairline), s.BorderWidth(0, 0, 1, 0)).
		Children(func() {
			// Runs scroll rather than shrink: a tab showing three letters of
			// a command name names nothing.
			ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Grow(1), s.MinWidth(0), s.Gap(Space2)).Children(func() {
				for _, run := range d.Runs {
					consoleTab(h, p, run, run.ID == sh.ConsoleRun)
				}
			})
			// A run's state is on its own tab (coloured, and named), so the
			// tab strip needs no sentence about what a click would do.
			if h.Actions.OpenConsoleShell != nil {

				ui.Button("Shell").Label("Open interactive shell").Tooltip("Open interactive shell").Style(s.FontSize(TypeControl), s.Padding(Space1, Space3), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted)).OnClick(h.Actions.OpenConsoleShell)
			}
			if h.Actions.ToggleConsole != nil {
				label := "Expand console"
				if sh.ConsoleExpanded {
					label = "Restore console"
				}

				ui.Button(label).Style(s.FontSize(TypeControl), s.Padding(Space1, Space3), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted)).OnClick(func() {
					sh.ConsoleExpanded = !sh.ConsoleExpanded
					sh.requestRefresh()
				})

				ui.Button("✕").Label("Hide console").Tooltip("Hide console (⌘J)").
					Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space1, Space3)).OnClick(h.Actions.ToggleConsole)
			}
		})
}

func consoleTab(h Host, p Palette, run ConsoleRun, active bool) {
	bg := p.Surface
	if active {
		bg = p.SurfaceHi
	}

	tab := ui.ButtonBase().Key(run.ID).Label(run.Title).Tooltip(consoleRunTooltip(run)).
		Style(s.Padding(Space2, Space4), s.Radius(controlRadius), s.Align(s.Center), s.Gap(Space3), s.NoShrink(true), s.Background(bg))
	if h.Actions.SelectConsole != nil {
		tab.OnClick(func() { h.Actions.SelectConsole(run.ID) })
	}
	tab.Children(func() {

		mono(ui.Text(run.Title)).Style(s.FontSize(TypeLabel), s.TextColor(p.InkStrong), s.SingleLine(true))

		mono(ui.Text(consoleRunState(run))).Style(s.FontSize(TypeBadge), s.TextColor(consoleRunColor(run, p)), s.NoShrink(true))
		if h.Actions.CloseConsoleRun != nil {

			ui.Button("✕").Label("Close "+run.Title).Tooltip("Close this run").
				Style(s.FontSize(TypeLabel), s.Padding(Space1, Space2), s.BorderWidth(0), s.Background(bg), s.TextColor(p.InkMuted)).
				OnClick(func() { h.Actions.CloseConsoleRun(run.ID) })
		}
	})
}

// consoleRunState is what the tab says about the run: what it is doing, or how
// it ended. The exit code is printed for a clean run too — "it worked" and "it
// worked, with code 0" are the same fact, and one of them is checkable.
func consoleRunState(run ConsoleRun) string {
	if !run.Exited {
		return "running"
	}
	return "exited " + itoa(run.Exit)
}

func consoleRunColor(run ConsoleRun, p Palette) s.Color {
	switch {
	case !run.Exited:
		return p.InkMuted
	case run.Exit != 0:
		return p.Danger
	default:
		return p.OK
	}
}

func consoleRunTooltip(run ConsoleRun) string {
	if run.Command == "" {
		return run.Title + " · " + consoleRunState(run)
	}
	return run.Command + " · " + consoleRunState(run)
}

// consoleRunning reports whether any run is still going, which is the one
// thing about a hidden console worth keeping in the status strip: a run the
// user cannot see is still a run.
func consoleRunning(d ConsoleData) bool {
	for _, run := range d.Runs {
		if !run.Exited {
			return true
		}
	}
	return false
}
