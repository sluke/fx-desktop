package chrome

import (
	"fmt"
	"path/filepath"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FileRow is one visible row of the file browser: a folder or file at its
// depth below the workspace root. Path is workspace-relative and is the handle
// its actions take; Abs is what the default application is given.
type FileRow struct {
	Name     string
	Path     string
	Abs      string
	Dir      bool
	Depth    int
	Expanded bool
	// Note is the quiet line under an expanded folder: "Reading…" while its
	// contents are on the way, or why the folder could not be read.
	Note string
	// More marks the synthetic row that counts what a listing cap left out.
	// It is not a file, so it is not clickable.
	More bool
}

// FileBrowserData is the Files tab: the root the rows belong to and the
// flattened, ordered rows the user has expanded.
type FileBrowserData struct {
	ByModified bool
	Root       string
	Rows       []FileRow
	Loading    bool
	Problem    string
	// Revision bumps when listings or expansion change; unrelated chat
	// publishes leave it unchanged.
	Revision uint64
}

// filesPanelDynamicKey fingerprints the Files inspector. Chat transcript
// publishes leave it unchanged so the virtual list keeps its scroll position.
func filesPanelDynamicKey(h Host) string {
	d := h.Files
	return fmt.Sprintf("rev=%d\x1esort=%t\x1eroot=%s\x1eload=%t\x1eprob=%s",
		d.Revision, d.ByModified, d.Root, d.Loading, d.Problem)
}

func agentContextDynamicKey(a Agent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ctx=%d\x1e%d\x1e%s", a.ContextUsed, a.ContextTotal, a.Tokens)
	return b.String()
}

// fileBrowserPanel is the workspace tree. Rows come already flattened and
// ordered by the app, which is the only side that reads the disk; this panel
// only decides how they look and what a click means.
func fileBrowserPanel(h Host, p Palette) {
	d := h.Files
	fileBrowserHead(h, p)
	switch {
	case d.Problem != "":
		fileBrowserMessage(p, d.Problem)
	case len(d.Rows) == 0 && d.Loading:
		fileBrowserMessage(p, "Reading workspace…")
	case len(d.Rows) == 0:
		fileBrowserMessage(p, "This folder is empty")
	default:
		// The tree is a virtual list: a folder can hold hundreds of entries
		// and a deep tree thousands, so only the rows on screen are built.
		ui.List(d.Rows, func(row FileRow) struct {
			path string
			more bool
		} {
			return struct {
				path string
				more bool
			}{row.Abs, row.More}
		}, func(row FileRow, _ ui.ListRow) {
			fileBrowserRow(h, p, row)
		}).Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Padding(Space1, Space2, Space5, Space2)).Label("Workspace files")
	}
}

// fileBrowserHead names the root and offers a fresh read. The footer already
// shows the absolute path and the way to Finder, so the head stays short.
func fileBrowserHead(h Host, p Palette) {
	ui.Row().Style(s.NoShrink(true), s.Width(s.Fill), s.Padding(Space5, panelPad, Space2, panelPad), s.Align(s.Center), s.Gap(Space4)).Children(func() {
		name := filepath.Base(h.Files.Root)
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = "Workspace"
		}

		mono(ui.Text(name)).Style(s.FontSize(TypeLabel), s.FontWeight(600), s.TextColor(p.InkStrong), s.SingleLine(true), s.MinWidth(0))
		ui.Box().Style(s.Grow(1))
		if h.Actions.ToggleFileSort != nil {
			caption, next := "Name", "Sort by modification time, newest first"
			if h.Files.ByModified {
				caption, next = "Modified ↓", "Sort by name"
			}

			ui.Button(caption).Label(next).Tooltip(next).
				Style(s.FontSize(TypeBadge), s.BorderWidth(1), s.BorderColor(p.Hairline), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space1, Space3), s.Radius(RadiusChip)).
				OnClick(h.Actions.ToggleFileSort)
		}
		if h.Actions.RefreshFiles != nil {

			ui.Button("Refresh").Label("Refresh files").Tooltip("Re-read the workspace").
				Style(s.FontSize(TypeBadge), s.BorderWidth(1), s.BorderColor(p.Hairline), s.Background(p.Surface), s.TextColor(p.InkMuted), s.Padding(Space1, Space3), s.Radius(RadiusChip)).
				OnClick(h.Actions.RefreshFiles)
		}
	})
}

// fileBrowserMessage is the panel's one-line answer for empty, loading and
// failed folders. It sits where the first row would, in the same indent.
func fileBrowserMessage(p Palette, text string) {
	ui.Row().Style(s.Width(s.Fill), s.Padding(Space3, Space5)).Children(func() {

		mono(ui.Text(text)).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.MinWidth(0))
	})
}

// fileBrowserRow is one folder or file. Folders expand in place; files open
// with the platform's default application. Both carry the external-open
// affordance, so a folder can also be handed to Finder without being
// expanded first.
func fileBrowserRow(h Host, p Palette, row FileRow) {
	if row.More {

		ui.Row().Style(s.Width(s.Fill), s.Padding(Space1, 6+float32(row.Depth)*12, Space1, Space3)).Children(func() {

			mono(ui.Text(row.Name)).Style(s.FontSize(TypeBadge), s.TextColor(p.InkFaint), s.SingleLine(true))
		})
		return
	}
	indent := float32(row.Depth) * 12
	bg := p.Surface
	ui.Column().Style(s.Width(s.Fill)).Children(func() {

		btn := ui.ButtonBase().Label(row.Abs).Tooltip(row.Abs).
			Style(s.Width(s.Fill), s.Height(24), s.Padding(Space1, Space1), s.Radius(controlRadius), s.Background(bg), s.Align(s.Center))
		stateSurface(btn, p, false)
		switch {
		case row.Dir && h.Actions.ToggleFileDir != nil:
			btn.OnClick(func() { h.Actions.ToggleFileDir(row.Path) })
		case !row.Dir && h.Actions.OpenFile != nil:
			btn.OnClick(func() { h.Actions.OpenFile(row.Path) })
		}
		// The context menu is the way to choose the kind of app: a file can
		// go to the text editor or to whatever owns its type. A folder has
		// no text editor to open in — the default application is Finder.
		if h.Actions.OpenFile != nil || h.Actions.OpenFileInEditor != nil {
			btn.ContextMenu(func(m *ui.Menu) {
				if !row.Dir && h.Actions.OpenFileInEditor != nil {
					m.Item("Open with Text Editor").OnClick(func() { h.Actions.OpenFileInEditor(row.Path) })
				}
				if h.Actions.OpenFile != nil {
					m.Item("Open with Default Application").OnClick(func() { h.Actions.OpenFile(row.Path) })
				}
			})
		}
		btn.Children(func() {

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(Space2), s.Padding(Space0, Space0, Space0, indent)).Children(func() {
				// The chevron slot is always present, so files line up with
				// the folders they sit beside.
				if row.Dir {
					deg := float32(0)
					if row.Expanded {
						deg = 90
					}

					ui.Icon(IconChevron).Style(s.FontSize(IconCompact), s.TextColor(p.InkMuted), s.NoShrink(true)).Style(s.Rotate(deg))
				} else {
					ui.Box().Style(s.Width(11), s.NoShrink(true))
				}
				icon := IconFile
				if row.Dir {
					icon = IconExplorer
				}

				ui.Icon(icon).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted), s.NoShrink(true))

				mono(ui.Text(row.Name)).Style(s.FontSize(TypeControl), s.TextColor(p.Ink), s.SingleLine(true), s.MinWidth(0))
				ui.Box().Style(s.Grow(1))
				if h.Actions.OpenFile != nil {

					ui.Button("").Label("Open "+row.Name+" with the default application").
						Tooltip("Open with default application").
						Style(s.Width(18), s.Height(18), s.Padding(Space0), s.BorderWidth(0), s.Background(bg)).
						OnClick(func() { h.Actions.OpenFile(row.Path) }).Children(func() {

						ui.Icon(IconExternal).Style(s.FontSize(IconTiny), s.TextColor(p.InkFaint))
					})
				}
			})
		})
		if row.Note != "" {

			ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, 8+indent+16, Space1, Space3)).Children(func() {

				mono(ui.Text(row.Note)).Style(s.FontSize(TypeBadge), s.TextColor(p.InkMuted), s.SingleLine(true), s.MinWidth(0))
			})
		}
	})
}
