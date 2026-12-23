package chrome

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// sidebarPanel is the session rail: every session the app has open, sorted by
// attention, with the workspace's changes beneath them. It replaces the old
// five-panel navigation — for an agent client the sessions *are* the spine.
func sidebarPanel(h Host, p Palette) {

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Window)).Children(func() {
		iconRail(h, p)

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Surface)).Children(func() {
			railHeader(h, p)
			ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Padding(Space0, Space4)).Children(func() {
				railList(h, p)
				if h.Data.ProjectPath != "" {
					changesEntry(h, p)
				}
				savedSection(h, p)
			})
		})
	})
}

// iconRail is the narrow navigation spine at the window's left edge. Every
// button maps to an action the window already has; a button whose action is
// nil is not drawn. The active destination is marked with the signal tone, a
// 2px edge and a lifted surface — the one chromatic mark in the rail.
func iconRail(h Host, p Palette) {
	// Fill the row under the title bar rather than asking for the whole
	// window height: the latter overflows by the title and status bars,
	// and flex shrink then collapses the first and last buttons.

	ui.Column().Style(s.Width(iconRailWide), s.Height(s.Fill), s.NoShrink(true), s.Background(p.Window), s.BorderColor(p.Hairline), s.Padding(Space4, Space0), s.Gap(Space2), s.BorderWidth(0, 1, 0, 0)).Children(func() {
		if h.Actions.NewSession != nil {
			railButton(p, IconPlus, "New Session", "New Session (⌘T)", false, h.Actions.NewSession)
		}
		if h.Actions.ToggleReview != nil {
			active := h.Shell != nil && h.Shell.ReviewOpen
			railButton(p, IconChanges, "Changes", "Changes (⌘R)", active, h.Actions.ToggleReview)
		}
		if h.Actions.OpenHistory != nil {
			active := h.Shell != nil && h.Shell.History.Open
			railButton(p, IconClock, "History", "History", active, h.Actions.OpenHistory)
		}
		if h.Actions.ManageWorkspace != nil {
			active := h.Shell != nil && h.Shell.Tools.Open
			railButton(p, IconTools, "Workspace tools", "Workspace tools", active, h.Actions.ManageWorkspace)
		}
		if h.Actions.ToggleConsole != nil && len(h.Console.Runs) > 0 {
			active := h.Shell != nil && h.Shell.ConsoleOpen
			railButton(p, IconChevron, "Console", "Console", active, h.Actions.ToggleConsole)
		}
		ui.Box().Style(s.Grow(1))
		if h.Actions.OpenPreferences != nil {
			railButton(p, IconSettings, "Settings", "Settings (⌘,)", false, h.Actions.OpenPreferences)
		}
	})
}

// railButton is one destination in the rail. The tip carries the shortcut the
// destination has, so the rail keeps that affordance now that the sidebar's
// own Settings row is gone.
func railButton(p Palette, icon *ui.SVG, label, tip string, active bool, action func()) {
	// The button is four DIPs narrower than the rail. A full-width surface
	// painted over the rail's own separator reads as a block that has spilled
	// into the sidebar beside it — the selected item has to stay inside the
	// rail, with the hairline still visible next to it.

	btn := ui.Button("").Label(label).Tooltip(tip).Style(s.Width(iconRailWide-4), s.Height(34), s.Padding(Space0, Space0, Space0, Space1), s.Radius(RadiusNone), s.BorderWidth(0), s.Background(p.Window)).OnClick(action)
	col := p.InkMuted
	if active {
		// The mock marks the active destination with a left edge; the top
		// edge read as a stray rule between rail buttons. The edge sits on
		// the window's own border, so the signal stays flush with the rail.

		btn.Style(s.Background(p.SurfaceHi)).Style(s.BorderWidth(0, 0, 0, 2)).Style(s.BorderColor(p.Accent), s.Padding(Space0))
		col = p.Accent
	}
	btn.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(32), s.Align(s.Center), s.Justify(s.Center)).Children(func() {

			ui.Icon(icon).Style(s.FontSize(IconXL), s.TextColor(col))
		})
	})
}

// railHeader is the New Session action, or the install block on a machine
// that has no fx yet (the welcome window makes the same offer).
func railHeader(h Host, p Palette) {
	d := h.Data
	ui.Column().Style(s.Width(s.Fill), s.Padding(Space5, Space5, Space4, Space5), s.Gap(Space4)).Children(func() {
		switch {
		case d.Welcome:

			ui.Text("Install fx").Style(s.FontSize(TypeTitle), s.FontWeight(600), s.TextColor(p.InkStrong))
			// "Download fx" is the one thing to do here; the button's
			// label carries it, so no second line is needed.
			if d.WelcomeBusy {

				ui.Text(d.WelcomeText).Style(s.FontSize(TypeControl), s.TextColor(p.InkMuted))
			} else if d.OnInstall != nil {

				ui.PrimaryButton("Download fx").Style(s.Background(p.Ink), s.TextColor(p.OnInk), s.Width(s.Fill)).OnClick(d.OnInstall)
			}
		case h.Actions.NewSession != nil:
			navigationButton(p, IconPlus, "New Session", "⌘T", false, h.Actions.NewSession)
		}
	})
}

// railList draws one row per session. SortSessionSummaries already ordered
// them, so the top row is always the one that most wants the user.
func railList(h Host, p Palette) {
	if len(h.Sessions) == 0 {
		sidebarEmptyState(p, IconClock, "No sessions yet")
		return
	}
	sectionLabel(p, "Sessions", itoa(len(h.Sessions)))
	for _, sum := range h.Sessions {
		sum := sum
		railRow(p, sum, sum.ID == h.Active, func() {
			if sum.ID != h.Active && h.Actions.FocusSession != nil {
				h.Actions.FocusSession(sum.ID)
			}
		})
	}
}

// railRow is one session: attention dot, title, context, right-hand meta.
func railRow(p Palette, sum SessionSummary, active bool, onClick func()) {
	row := ui.Row().Style(s.Width(s.Fill), s.Padding(Space3, panelPad), s.Radius(controlRadius), s.Align(s.Center), s.Gap(Space4))
	if onClick != nil {
		row.OnClick(onClick)
	}

	stateSurface(row, p, active)
	row.Children(func() {

		ui.Box().Style(s.Width(7), s.Height(7), s.Radius(RadiusChip), s.Background(attentionColor(p, sum.Status)), s.NoShrink(true))
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(Space1)).Children(func() {

			ui.Text(sum.Title).Style(s.FontSize(TypeInput), s.TextColor(p.Ink), s.SingleLine(true))

			if sub := railSubtitle(sum); sub != "" {

				ui.Text(sub).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true))
			}
		})

		if meta := railMeta(sum); meta != "" {

			ui.Text(meta).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
		}
		if sum.Unread {

			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(RadiusChip), s.Background(p.Accent), s.NoShrink(true))
		}
	})
}

// attentionColor maps a rail state to the palette. Each state has a tone of
// its own: an approval is not a failure and not ordinary emphasis, so it
// cannot borrow Danger or Accent without saying the wrong thing (§4.8).
func attentionColor(p Palette, a Attention) s.Color {
	switch a {
	case AttentionNeedsApproval:
		return p.Warn
	case AttentionErrored:
		return p.Danger
	case AttentionDoneUnreviewed:
		return p.OK
	case AttentionWorking:
		return p.InkMuted
	default:
		return p.InkFaint
	}
}

// attentionLabel is the short word a row shows when it wants the user.
func attentionLabel(a Attention) string {
	switch a {
	case AttentionNeedsApproval:
		return "approval"
	case AttentionErrored:
		return "error"
	case AttentionWorking:
		return "working"
	case AttentionDoneUnreviewed:
		return "review"
	case AttentionExited:
		return "exited"
	}
	return ""
}

func railSubtitle(sum SessionSummary) string {
	if sum.Branch != "" {
		return sum.Branch
	}
	base := filepath.Base(sum.Workspace)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func railMeta(sum SessionSummary) string {
	label := attentionLabel(sum.Status)
	if sum.Changes > 0 {
		if label != "" {
			return label + " · " + itoa(sum.Changes)
		}
		return itoa(sum.Changes) + " changed"
	}
	return label
}

// changesEntry is the rail's pointer to the review drawer: the count of what
// changed, and a way in. The file list and the working-tree actions moved to
// the drawer (§4.3) — a change is something you read, not something you
// scroll past in a sidebar.
func changesEntry(h Host, p Palette) {
	if len(h.Data.Changes) == 0 {
		hairlineH(p)
		sectionLabel(p, "Changes", "")
		if h.Data.ChangesIncomplete {
			sidebarEmptyState(p, IconFile, "Change list incomplete")
			return
		}
		switch h.Data.Workspace {
		case WorkspaceFailed:
			sidebarEmptyState(p, IconAlert, "Could not read the workspace")
		case WorkspaceNotRepo:
			// A fact about the workspace, said plainly: there is no git
			// here, so there is no change list to read and the review
			// drawer is not offered.
			sidebarEmptyState(p, IconFile, "Not a git repository")
		case WorkspaceRepo:
			sidebarEmptyState(p, IconCheck, "Working tree clean")
		default:
			sidebarEmptyState(p, IconFile, "Reading workspace…")
		}
		return
	}
	hairlineH(p)
	sectionLabel(p, "Changes", "")
	detail := changesDetail(h)
	row := ui.ButtonBase().Label("Review "+detail).Style(s.Width(s.Fill), s.Padding(Space3, panelPad), s.Radius(controlRadius), s.Align(s.Center), s.Gap(Space4))
	if h.Actions.ToggleReview != nil {
		row.OnClick(h.Actions.ToggleReview)
	}

	stateSurface(row, p, false)
	row.Children(func() {

		ui.Icon(IconChanges).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted))

		ui.Text(detail).Style(s.FontSize(TypeInput), s.TextColor(p.Ink), s.SingleLine(true), s.MinWidth(0))
		ui.Box().Style(s.Grow(1))

		ui.Text("⌘R").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.NoShrink(true))
	})
}

func changesDetail(h Host) string {
	n := len(h.Data.Changes)
	if n == 0 {
		return ""
	}
	a, d := 0, 0
	for _, ch := range h.Data.Changes {
		a += ch.Adds
		d += ch.Dels
	}
	out := itoa(n) + " changed"
	if a > 0 || d > 0 {
		out += " · +" + itoa(a) + " −" + itoa(d)
	}
	if h.Data.ChangesIncomplete {
		out += " · incomplete"
	}
	return out
}

// savedSection lists fx's saved conversations for the workspace; picking one
// resumes it (session/load), the contract the old Sessions panel had.
func savedSection(h Host, p Palette) {
	if len(h.Data.Saved) == 0 && h.Actions.OpenHistory == nil {
		return
	}
	hairlineH(p)
	collapsed := h.Shell != nil && h.Shell.HistoryCollapsed
	ui.ButtonBase().Label("Toggle history").Style(s.Width(s.Fill), s.Padding(Space6, panelPad, Space3, panelPad), s.Gap(Space3), s.Align(s.Center)).OnClick(func() {
		if h.Shell != nil {
			h.Shell.HistoryCollapsed = !h.Shell.HistoryCollapsed
			h.Shell.requestRefresh()
		}
	}).Children(func() {
		mark := "▾"
		if collapsed {
			mark = "▸"
		}

		ui.Text(mark).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))

		ui.Text("History").Style(s.FontSize(TypeControl), s.FontWeight(500), s.TextColor(p.InkMuted))

		ui.Text(itoa(min(5, len(h.Data.Saved)))+" recent").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))
	})
	if !collapsed {
		for _, sv := range h.Data.Saved[:min(5, len(h.Data.Saved))] {
			sv := sv
			title := sv.Title
			if title == "" {
				title = sv.ID
			}
			meta := ""
			if sv.Turns > 0 {
				meta = itoa(sv.Turns) + " turns"
			}
			sidebarRow(p, IconClock, title, meta, sv.Active, func() {
				if h.Actions.ResumeSession != nil {
					h.Actions.ResumeSession(sv.ID, sv.Workspace)
				}
			})
			if sv.When != "" {

				ui.Text(sv.When).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.Padding(Space0, Space0, Space2, panelPad+21))
			}
		}
	}
	if h.Actions.OpenHistory != nil {

		ui.Button("View all…").Label("View all session history").Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space3, panelPad)).OnClick(h.Actions.OpenHistory)
	}
}

// sidebarDynamicKey fingerprints everything the session rail renders. Pure
// transcript publishes leave it unchanged so the rail is not rebuilt.
func sidebarDynamicKey(h Host) string {
	var b strings.Builder
	b.WriteString(h.Active)
	b.WriteByte('|')
	for _, sum := range h.Sessions {
		fmt.Fprintf(&b, "%s\x1e%s\x1e%s\x1e%s\x1e%s\x1e%d\x1e%t\x1f",
			sum.ID, sum.Workspace, sum.Status, sum.Title, sum.Branch, sum.Changes, sum.Unread)
	}
	d := h.Data
	fmt.Fprintf(&b, "|%s\x1e%s\x1e%d\x1e%t\x1e%t\x1e%t\x1e%s\x1egit=%d\x1en=%d\x1e",
		d.ProjectPath, d.FxVersion, d.Workspace, d.ChangesIncomplete, d.Welcome, d.WelcomeBusy, d.WelcomeText, d.GitSnap, len(d.Changes))
	b.WriteByte('|')
	for _, sv := range d.Saved[:min(5, len(d.Saved))] {
		fmt.Fprintf(&b, "%s\x1e%s\x1e%d\x1e%s\x1e%s\x1e%t\x1f", sv.ID, sv.Title, sv.Turns, sv.When, sv.Workspace, sv.Active)
	}
	if h.Shell != nil {
		fmt.Fprintf(&b, "|%t\x1e%t\x1e%t\x1e%t\x1e%t",
			h.Shell.ReviewOpen, h.Shell.History.Open, h.Shell.Tools.Open, h.Shell.ConsoleOpen, h.Shell.HistoryCollapsed)
	}
	fmt.Fprintf(&b, "|%d", len(h.Console.Runs))
	if d.Welcome {
		fmt.Fprintf(&b, "\x1e%t", d.OnInstall != nil)
	}
	return b.String()
}

// sidebarFingerprint is the zero-allocation fingerprint used by DynamicOn in
// the live layout, covering the exact same fields as sidebarDynamicKey.
func sidebarFingerprint(h Host) uint64 {
	hash := fnvInit()
	hash = fnvStr(hash, h.Active)
	hash = fnvInt(hash, len(h.Sessions))
	for _, sum := range h.Sessions {
		hash = fnvStr(hash, sum.ID)
		hash = fnvStr(hash, sum.Workspace)
		hash = fnvByte(hash, byte(sum.Status))
		hash = fnvStr(hash, sum.Title)
		hash = fnvStr(hash, sum.Branch)
		hash = fnvInt(hash, sum.Changes)
		hash = fnvBool(hash, sum.Unread)
	}
	d := h.Data
	hash = fnvStr(hash, d.ProjectPath)
	hash = fnvStr(hash, d.FxVersion)
	hash = fnvInt(hash, int(d.Workspace))
	hash = fnvBool(hash, d.ChangesIncomplete)
	hash = fnvBool(hash, d.Welcome)
	hash = fnvBool(hash, d.WelcomeBusy)
	hash = fnvStr(hash, d.WelcomeText)
	hash = fnvUint64(hash, d.GitSnap)
	hash = fnvInt(hash, len(d.Changes))
	nSaved := min(5, len(d.Saved))
	hash = fnvInt(hash, nSaved)
	for _, sv := range d.Saved[:nSaved] {
		hash = fnvStr(hash, sv.ID)
		hash = fnvStr(hash, sv.Title)
		hash = fnvInt(hash, sv.Turns)
		hash = fnvStr(hash, sv.When)
		hash = fnvStr(hash, sv.Workspace)
		hash = fnvBool(hash, sv.Active)
	}
	if h.Shell != nil {
		hash = fnvByte(hash, 1)
		hash = fnvBool(hash, h.Shell.ReviewOpen)
		hash = fnvBool(hash, h.Shell.History.Open)
		hash = fnvBool(hash, h.Shell.Tools.Open)
		hash = fnvBool(hash, h.Shell.ConsoleOpen)
		hash = fnvBool(hash, h.Shell.HistoryCollapsed)
	} else {
		hash = fnvByte(hash, 0)
	}
	hash = fnvInt(hash, len(h.Console.Runs))
	if d.Welcome {
		hash = fnvBool(hash, d.OnInstall != nil)
	}
	return hash
}

// railFoot is gone: the rail's own Settings button is the one entry for
// preferences, and a second copy at the foot of the sidebar sent the user
// to the same window twice.

func itoa(n int) string {
	return strconv.Itoa(n)
}

// sidebarRow is one clickable line of a secondary list: icon, label, meta.
func sidebarRow(p Palette, icon *ui.SVG, label, meta string, active bool, onClick func()) {
	fg := p.Ink
	row := ui.Row().Style(s.Width(s.Fill), s.Padding(Space4, panelPad), s.Radius(controlRadius), s.Align(s.Center), s.Gap(Space4))
	if onClick != nil {
		row.OnClick(onClick)
	}

	stateSurface(row, p, active)

	row.Children(func() {

		if icon != nil {

			ui.Icon(icon).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted))
		}

		ui.Text(label).Style(s.FontSize(TypeInput), s.TextColor(fg), s.SingleLine(true), s.MinWidth(0))
		ui.Box().Style(s.Grow(1))
		if meta != "" {
			// Keep the right-hand value on one line: when a long title
			// squeezed it, "12 turns" wrapped into two rows and made the
			// list rhythm uneven.

			ui.Text(meta).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
		}
	})
}

// markText colours a git status mark: modified in accent, added in the ok
// tone, deleted in danger.
func markText(p Palette, mark string) {
	if mark == "" {
		return
	}
	col := p.Accent
	switch mark {
	case "A", "R":
		col = p.OK
	case "D":
		col = p.Danger
	}

	ui.Text(mark).Style(s.FontSize(TypeLabel), s.FontWeight(600), s.TextColor(col))
}

// sidebarEmptyState is the rail's compact version: the icon and the note
// have to share a narrow column, so the gutter is tighter and the icon can
// never push a short phrase such as "Not a git repository" onto two lines.
func sidebarEmptyState(p Palette, icon *ui.SVG, text string) {
	ui.Row().Style(s.Width(s.Fill), s.Padding(Space6, Space6), s.Align(s.Center), s.Gap(Space3)).Children(func() {

		ui.Icon(icon).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted), s.NoShrink(true))

		ui.Text(text).Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Grow(1), s.MinWidth(0))
	})
}

// emptyState answers every wide list that has nothing to show.
func emptyState(p Palette, icon *ui.SVG, text string) {
	ui.Row().Style(s.Width(s.Fill), s.Padding(Space8, panelPad), s.Align(s.Center), s.Gap(Space4)).Children(func() {

		ui.Icon(icon).Style(s.FontSize(IconLarge), s.TextColor(p.InkMuted))

		ui.Text(text).Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted))
	})
}
