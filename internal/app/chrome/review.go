package chrome

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/workspace"
)

// ReviewData is the working tree as the review drawer shows it: the one
// surface where "what did the agent change" becomes a decision (§4.3).
type ReviewData struct {
	Open    bool
	Branch  string
	Changes []Change
	Totals  *workspace.ChangeTotals
	// ListTruncated means the status or line counts hit a read budget.
	// CountsUnknown means a zero tally is not a real measurement.
	ListTruncated bool
	CountsUnknown bool
	// Workspace is the tree read as the drawer reads it: reading, a
	// repository, not a git repository at all, or unreadable. An empty list
	// means four different things depending on which one it is.
	Workspace WorkspaceState
	// Selected is the path whose diff is open, Diff is that file's change as
	// classified lines, and Omitted counts what the read cap left behind.
	Selected string
	Diff     []DiffLine
	Omitted  int
	// SelectedUnconfirmed means the selected file is missing from a change
	// list that was cut at the read budget: it may still be a change, so the
	// selection is kept and labelled instead of cleared.
	SelectedUnconfirmed bool
	// Busy says a diff read is in flight, and Note explains an empty diff
	// that is not busy: a binary file, or a path git did not answer for.
	Busy bool
	Note string
	// GitGen and DiffGen name the published working-tree and selection
	// snapshots. Chat transcript publishes leave them unchanged.
	GitGen  uint64
	DiffGen uint64
}

// reviewWide is the drawer's width. It is wide enough for a monospace diff
// without stealing the conversation, and the caller clamps it on small
// windows.
const reviewWide = 420

// reviewListHeight caps the file list so the diff keeps the rest of the
// panel: the list is an index, the diff is the content.
const reviewListHeight = 168

// reviewDrawer is the review surface. It replaced a section of the rail and a
// pair of buttons in its footer: a list of file names you cannot read the
// change in is not a review (§4.3, step 5).
func reviewDrawer(host func() Host, sh *ShellState, p Palette) {
	size := ui.Current().Size()
	// FillHeight, not Fill: Fill sets the width to 100% and would swallow
	// the conversation beside the drawer.

	ui.Column().Style(s.NoShrink(true), s.Width(func() float32 {
		_, review := paneWidths(size.Get().Width, host(), sh)
		return review
	}), s.Height(s.Fill), s.Background(p.Surface), s.BorderColor(p.Hairline), s.BorderWidth(0, 1, 0, 0)).
		Children(func() {
			ui.DynamicOn(func() reviewIndexKeyState { return reviewIndexState(host()) }, func(reviewIndexKeyState) {
				reviewHeader(host(), p)
			})
			hairlineH(p)
			reviewFiles(host, p)
			hairlineH(p)
			ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
				ui.DynamicOn(func() reviewDiffKeyState { return reviewDiffState(host()) }, func(reviewDiffKeyState) {
					reviewDiff(host(), p)
				})
			})
			hairlineH(p)
			ui.DynamicOn(func() reviewWriteKeyState { return reviewWriteState(host(), sh) }, func(reviewWriteKeyState) {
				reviewActions(host, sh, p)
			})
		})
}

type reviewIndexKeyState struct {
	gitGen        uint64
	changes       int
	adds, dels    int
	branch        string
	workspace     WorkspaceState
	listTruncated bool
	countsUnknown bool
}

func reviewIndexState(h Host) reviewIndexKeyState {
	d := h.Review
	adds, dels := 0, 0
	if d.Totals != nil {
		adds, dels = d.Totals.Adds, d.Totals.Dels
	}
	return reviewIndexKeyState{
		gitGen:        d.GitGen,
		changes:       len(d.Changes),
		adds:          adds,
		dels:          dels,
		branch:        d.Branch,
		workspace:     d.Workspace,
		listTruncated: d.ListTruncated,
		countsUnknown: d.CountsUnknown,
	}
}

type reviewDiffKeyState struct {
	diffGen             uint64
	busy                bool
	selected            string
	note                string
	omitted             int
	diffLen             int
	hasChanges          bool
	selectedUnconfirmed bool
}

func reviewDiffState(h Host) reviewDiffKeyState {
	d := h.Review
	return reviewDiffKeyState{
		diffGen:             d.DiffGen,
		busy:                d.Busy,
		selected:            d.Selected,
		note:                d.Note,
		omitted:             d.Omitted,
		diffLen:             len(d.Diff),
		hasChanges:          len(d.Changes) > 0,
		selectedUnconfirmed: d.SelectedUnconfirmed,
	}
}

type reviewWriteKeyState struct {
	workspace     WorkspaceState
	hasChanges    bool
	listTruncated bool
	hasCommit     bool
	hasStageAll   bool
	hasShell      bool
}

func reviewWriteState(h Host, sh *ShellState) reviewWriteKeyState {
	d := h.Review
	return reviewWriteKeyState{
		workspace:     d.Workspace,
		hasChanges:    len(d.Changes) > 0,
		listTruncated: d.ListTruncated,
		hasCommit:     h.Actions.Commit != nil,
		hasStageAll:   h.Actions.StageAll != nil,
		hasShell:      sh != nil,
	}
}

func reviewIndexKey(h Host) string {
	d := h.Review
	adds, dels := 0, 0
	if d.Totals != nil {
		adds, dels = d.Totals.Adds, d.Totals.Dels
	}
	return fmt.Sprintf("git=%d\x1en=%d\x1e+%d-%d\x1e%s\x1e%d\x1e%t\x1e%t",
		d.GitGen, len(d.Changes), adds, dels, d.Branch, d.Workspace, d.ListTruncated, d.CountsUnknown)
}

func reviewDiffKey(h Host) string {
	d := h.Review
	return fmt.Sprintf("diff=%d\x1ebusy=%t\x1esel=%s\x1enote=%s\x1eomit=%d\x1en=%d\x1ehas=%t\x1eunconf=%t",
		d.DiffGen, d.Busy, d.Selected, d.Note, d.Omitted, len(d.Diff), len(d.Changes) > 0, d.SelectedUnconfirmed)
}

// reviewHeader is what the drawer is about: how much changed, in which
// branch, and the two ways out (a fresh read, or closing the panel).
func reviewHeader(h Host, p Palette) {
	d := h.Review
	ui.Column().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(Space5, panelPad, Space4, panelPad), s.Gap(Space1)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(Space4)).Children(func() {

			ui.Icon(IconChanges).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted))
			labelText("Review", p.InkStrong).Style(s.FontWeight(600))
			ui.Box().Style(s.Grow(1))
			if h.Actions.RefreshChanges != nil {

				ui.Button("Refresh").Style(s.FontSize(TypeLabel), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space1, Space3)).OnClick(h.Actions.RefreshChanges)
			}
			if h.Actions.CloseReview != nil {

				ui.Button("✕").Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space1, Space3)).OnClick(h.Actions.CloseReview)
			}
		})

		mono(ui.Text(reviewSummary(d))).Style(s.FontSize(TypeBadge), s.TextColor(p.InkMuted), s.SingleLine(true))
	})
}

// reviewSummary is the header line: what changed, how much, and where. A
// clean tree says so rather than showing an empty tally.
func reviewSummary(d ReviewData) string {
	if len(d.Changes) == 0 {
		if d.ListTruncated {
			return "Change list incomplete"
		}
		switch d.Workspace {
		case WorkspaceFailed:
			return "Workspace unavailable"
		case WorkspaceNotRepo:
			return "Not a git repository"
		case WorkspaceRepo:
			if d.Branch != "" {
				return "Clean · " + d.Branch
			}
			return "Working tree clean"
		default:
			return "Reading workspace…"
		}
	}
	out := itoa(len(d.Changes)) + " changed"
	if d.CountsUnknown {
		out += " · counts unavailable"
	} else {
		var totals workspace.ChangeTotals
		if d.Totals != nil {
			totals = *d.Totals
		} else {
			for _, ch := range d.Changes {
				totals.Adds += ch.Adds
				totals.Dels += ch.Dels
			}
		}
		if totals.Adds > 0 || totals.Dels > 0 {
			out += " · +" + itoa(totals.Adds) + " −" + itoa(totals.Dels)
		}
	}
	if d.Branch != "" {
		out += " · " + d.Branch
	}
	if d.ListTruncated {
		out += " · list incomplete"
	}
	return out
}

// reviewFiles is the index: every changed path, its kind, and its line
// counts. Clicking one opens its diff.
//
// The index is a virtual list: a working tree can hold thousands of paths
// (git status lists every untracked file), and building them all each frame
// cost 120ms at 5000 changes. Only the rows on screen are built now; the
// list still shrinks to its content when there are fewer.
func reviewFiles(host func() Host, p Palette) {
	type emptyKey struct {
		hasChanges bool
		truncated  bool
		workspace  WorkspaceState
	}
	ui.DynamicOn(func() emptyKey {
		d := host().Review
		return emptyKey{hasChanges: len(d.Changes) > 0, truncated: d.ListTruncated, workspace: d.Workspace}
	}, func(k emptyKey) {
		if !k.hasChanges {
			if k.truncated {
				emptyState(p, IconFile, "Change list incomplete")
				return
			}
			switch k.workspace {
			case WorkspaceFailed:
				emptyState(p, IconAlert, "Could not read the workspace")
			case WorkspaceNotRepo:
				emptyState(p, IconFile, "Not a git repository — nothing to review here")
			case WorkspaceRepo:
				emptyState(p, IconCheck, "Working tree clean")
			default:
				emptyState(p, IconFile, "Reading workspace…")
			}
			return
		}
		type reviewChangesSnap struct {
			gen     uint64
			changes []Change
		}
		changesSnap := ui.NewMemoFunc(func() reviewChangesSnap {
			d := host().Review
			return reviewChangesSnap{gen: d.GitGen, changes: d.Changes}
		}, func(a, b reviewChangesSnap) bool {
			if a.gen != 0 || b.gen != 0 {
				return a.gen == b.gen && len(a.changes) == len(b.changes)
			}
			if len(a.changes) != len(b.changes) {
				return false
			}
			for i := range a.changes {
				if a.changes[i] != b.changes[i] {
					return false
				}
			}
			return true
		})
		ui.List(func() []Change { return changesSnap.Get().changes }, func(change Change) string { return change.Path }, func(change Change, _ ui.ListRow) {
			reviewFileRow(host, p, change)
		}).Style(s.MaxHeight(reviewListHeight), s.Width(s.Fill)).Label("Changed files")
	})
}

// reviewFileRow is one path in the index.
func reviewFileRow(host func() Host, p Palette, ch Change) {
	selected := func() bool { return host().Review.Selected == ch.Path }
	row := ui.ButtonBase().Label("Review "+ch.Path).Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Padding(Space2, panelPad), s.Radius(controlRadius), s.Align(s.Center), s.Gap(Space4))
	row.OnClick(func() {
		if fn := host().Actions.SelectChange; fn != nil {
			fn(ch.Path)
		}
	})
	// Selected and hovered rows share the sidebar's lifted surface (T50),
	// not a sunken well.

	stateSurfaceWhen(row, p, selected)
	meta := ch.Kind
	if ch.Adds > 0 || ch.Dels > 0 {
		meta = "+" + itoa(ch.Adds) + " −" + itoa(ch.Dels)
	}
	row.Children(func() {
		markText(p, ch.Kind)

		ui.Text(ch.Path).Style(s.Font(MonoFont), s.FontSize(TypeControl), s.TextColor(func() s.Color { return inkFor(p, selected()) }), s.SingleLine(true), s.MinWidth(0))
		ui.Box().Style(s.Grow(1))

		ui.Text(meta).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.NoShrink(true))
	})
}

func inkFor(p Palette, strong bool) s.Color {
	if strong {
		return p.InkStrong
	}
	return p.Ink
}

// reviewUnconfirmedNote labels a selected file the cut-short change list did
// not reach.
const reviewUnconfirmedNote = "Not in the incomplete list · status unconfirmed"

// reviewDiff is the selected file's whole change. It is the reason the drawer
// exists, so it takes the space the file list does not.
func reviewDiff(h Host, p Palette) {
	d := h.Review
	if d.Selected == "" {
		// Asking for a file to select only makes sense where there is a
		// file to select: with an empty list the pane above already says
		// why there is nothing to read, and this would contradict it.
		if len(d.Changes) == 0 {
			return
		}
		ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
			// The file list on the left is the affordance. A quiet glyph
			// marks the empty pane without instructing the reader.

			ui.Icon(IconChanges).Label("No file selected").Style(s.FontSize(IconDisplay), s.TextColor(p.InkFaint))
		})
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(Space4, panelPad, Space2, panelPad)).Children(func() {

		ui.Text(d.Selected).Style(s.Font(MonoFont), s.FontSize(TypeLabel), s.TextColor(p.Accent), s.SingleLine(true))
		if d.SelectedUnconfirmed {

			ui.Text(reviewUnconfirmedNote).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true))
		}
	})
	if d.Busy {
		ui.Text("Reading diff…").Style(s.FontSize(TypeControl), s.TextColor(p.InkMuted), s.Padding(Space2, panelPad))
		return
	}
	if d.Note != "" {
		ui.Text(d.Note).Style(s.FontSize(TypeControl), s.TextColor(p.InkMuted), s.Padding(Space2, panelPad), s.NoShrink(true))
	}
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
		diffLinesList(d.Diff, p, maxDiffRenderLines, false, true, 0)
		if d.Omitted > 0 {
			ui.Text("… "+itoa(d.Omitted)+" more lines not read").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.Padding(Space2, panelPad), s.NoShrink(true))
		}
	})
}

// reviewActions are the working-tree writes. Both stage the whole tree, so
// both go through the confirmation the app asks for before touching git;
// the drawer only offers them where there is something to commit.
func reviewActions(host func() Host, sh *ShellState, p Palette) {
	h := host()
	d := h.Review
	// "Nothing to commit" is a statement about a tree git answered for.
	// Where there is no tree — still reading, no repository, or unreadable
	// — the bar stays silent: the drawer above already said which it is,
	// and a second, wrong sentence would only muddle it.
	if d.Workspace != WorkspaceRepo || (len(d.Changes) == 0 && d.ListTruncated) {
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(Space5, panelPad), s.Gap(Space4)).Children(func() {

		if len(d.Changes) == 0 || h.Actions.Commit == nil || sh == nil {

			ui.Text("Nothing to commit").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))
			return
		}
		// The app's form sizes: a 12px input and 11px buttons, as the
		// tools pages. At the widget defaults this row rendered several
		// pixels taller than everything around it and read as a louder,
		// separate panel.

		message := bindFormValue(&sh.CommitMsg)
		ui.Watch(func() string {
			host()
			return sh.CommitMsg
		}, func(model, _ string) {
			if message.Peek() != model {
				message.Set(model)
			}
		})
		ui.TextInput(message).Placeholder("Commit message…").Label("Commit message").Style(s.FontSize(TypeInput), s.Width(s.Fill))
		ui.Row().Style(s.Width(s.Fill), s.Gap(Space4)).Children(func() {
			// Grow, not FillWidth: FillWidth is width:100% — an absolute
			// claim on the row — so the button beside it was pushed out of
			// the window (rect W=0 at x=1286 in a 1280-wide window). Grow(1)
			// takes the room the sibling leaves. Both keep their text whole
			// (§4.8.4 W1): Shrink(0) is the same rule as the status word's.
			// A commit with no message cannot be submitted. Disable the write
			// at the source, and re-check inside OnClick so a disabled-looking
			// button can never dispatch on a stale frame (design system §5).
			// The app layer keeps its own confirmation/error guard as a
			// second line of defence.
			commitBlocked := func() bool {
				latest := host()
				return sh.GitWriteBusy || strings.TrimSpace(message.Get()) == "" || latest.Actions.Commit == nil
			}

			ui.Button("Commit").Style(s.Background(p.Accent), s.TextColor(p.OnInk), s.FontSize(TypeControl), s.Padding(ButtonPadY, ButtonPadX), s.Grow(1), s.MinWidth(0), s.NoShrink(true)).Disabled(commitBlocked).
				OnClick(func() {
					latest := host()
					if sh.GitWriteBusy || strings.TrimSpace(sh.CommitMsg) == "" || latest.Actions.Commit == nil {
						return
					}
					latest.Actions.Commit()
				})
			if h.Actions.StageAll != nil {

				ui.Button("Stage all").Style(s.FontSize(TypeControl), s.Padding(ButtonPadY, ButtonPadX), s.Radius(controlRadius), s.TextColor(p.Ink), s.NoShrink(true)).Disabled(func() bool {
					latest := host()
					return sh.GitWriteBusy || latest.Actions.StageAll == nil
				}).OnClick(func() {
					latest := host()
					if sh.GitWriteBusy || latest.Actions.StageAll == nil {
						return
					}
					latest.Actions.StageAll()
				})
			}
		})
	})
}
