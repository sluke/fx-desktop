package chrome

import (
	"fmt"
	"path/filepath"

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

type agentContextKey struct {
	used, total int
	tokens      string
}

func agentContextDynamicKey(a Agent) agentContextKey {
	return agentContextKey{used: a.ContextUsed, total: a.ContextTotal, tokens: a.Tokens}
}

// fileBrowserPanel is the workspace tree. Rows come already flattened and
// ordered by the app, which is the only side that reads the disk; this panel
// only decides how they look and what a click means.
func fileBrowserPanel(host func() Host, p Palette) {
	type headKey struct {
		root, byModified     string
		canSort, canRefresh  bool
	}
	ui.DynamicOn(func() headKey {
		h := host()
		sortKey := "name"
		if h.Files.ByModified {
			sortKey = "mod"
		}
		return headKey{
			root:       h.Files.Root,
			byModified: sortKey,
			canSort:    h.Actions.ToggleFileSort != nil,
			canRefresh: h.Actions.RefreshFiles != nil,
		}
	}, func(headKey) {
		fileBrowserHead(host(), p)
	})
	type bodyKey struct {
		mode    string
		problem string
	}
	ui.DynamicOn(func() bodyKey {
		d := host().Files
		switch {
		case d.Problem != "":
			return bodyKey{mode: "problem", problem: d.Problem}
		case len(d.Rows) == 0 && d.Loading:
			return bodyKey{mode: "loading"}
		case len(d.Rows) == 0:
			return bodyKey{mode: "empty"}
		default:
			return bodyKey{mode: "list"}
		}
	}, func(k bodyKey) {
		switch k.mode {
		case "problem":
			fileBrowserMessage(p, k.problem)
		case "loading":
			fileBrowserMessage(p, "Reading workspace…")
		case "empty":
			fileBrowserMessage(p, "This folder is empty")
		default:
			type fileRowsSnap struct {
				rev  uint64
				rows []FileRow
			}
			rowsSnap := ui.NewMemoFunc(func() fileRowsSnap {
				d := host().Files
				return fileRowsSnap{rev: d.Revision, rows: d.Rows}
			}, func(a, b fileRowsSnap) bool {
				if a.rev != 0 || b.rev != 0 {
					return a.rev == b.rev && len(a.rows) == len(b.rows)
				}
				if len(a.rows) != len(b.rows) {
					return false
				}
				for i := range a.rows {
					if a.rows[i] != b.rows[i] {
						return false
					}
				}
				return true
			})
			// The tree is a virtual list: a folder can hold hundreds of entries
			// and a deep tree thousands, so only the rows on screen are built.
			ui.List(func() []FileRow { return rowsSnap.Get().rows }, func(row FileRow) struct {
				path string
				more bool
			} {
				return struct {
					path string
					more bool
				}{row.Abs, row.More}
			}, func(row FileRow, lr ui.ListRow) {
				fileBrowserRow(host, p, row, lr)
			}).Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Padding(Space1, Space2, Space5, Space2)).Label("Workspace files")
		}
	})
}

func findFileRow(rows []FileRow, abs string, more bool, hint int) (FileRow, bool) {
	if hint >= 0 && hint < len(rows) && rows[hint].Abs == abs && rows[hint].More == more {
		return rows[hint], true
	}
	for i := range rows {
		if rows[i].Abs == abs && rows[i].More == more {
			return rows[i], true
		}
	}
	return FileRow{}, false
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
func fileBrowserRow(host func() Host, p Palette, row FileRow, lr ui.ListRow) {
	latest := func() FileRow {
		if cur, ok := findFileRow(host().Files.Rows, row.Abs, row.More, lr.Index()); ok {
			return cur
		}
		return row
	}
	if row.More {

		ui.Row().Style(s.Width(s.Fill), s.Padding(Space1, Space3, Space1, 6+float32(row.Depth)*12)).Children(func() {

			mono(ui.Text(func() string { return latest().Name })).Style(s.FontSize(TypeBadge), s.TextColor(p.InkFaint), s.SingleLine(true))
		})
		return
	}
	indent := float32(row.Depth) * 12
	bg := p.Surface
	h := host()
	ui.Column().Style(s.Width(s.Fill)).Children(func() {

		btn := ui.ButtonBase().Label(row.Abs).Tooltip(row.Abs).
			Style(s.Width(s.Fill), s.Height(24), s.Padding(Space1, Space1), s.Radius(controlRadius), s.Background(bg), s.Align(s.Center))
		stateSurface(btn, p, false)
		switch {
		case row.Dir && h.Actions.ToggleFileDir != nil:
			btn.OnClick(func() {
				if fn := host().Actions.ToggleFileDir; fn != nil {
					fn(row.Path)
				}
			})
		case !row.Dir && h.Actions.OpenFile != nil:
			btn.OnClick(func() {
				if fn := host().Actions.OpenFile; fn != nil {
					fn(row.Path)
				}
			})
		}
		// The context menu is the way to choose the kind of app: a file can
		// go to the text editor or to whatever owns its type. A folder has
		// no text editor to open in — the default application is Finder.
		if h.Actions.OpenFile != nil || h.Actions.OpenFileInEditor != nil {
			btn.ContextMenu(func(m *ui.Menu) {
				if !row.Dir && host().Actions.OpenFileInEditor != nil {
					m.Item("Open with Text Editor").OnClick(func() {
						if fn := host().Actions.OpenFileInEditor; fn != nil {
							fn(row.Path)
						}
					})
				}
				if host().Actions.OpenFile != nil {
					m.Item("Open with Default Application").OnClick(func() {
						if fn := host().Actions.OpenFile; fn != nil {
							fn(row.Path)
						}
					})
				}
			})
		}
		btn.Children(func() {

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(Space2), s.Padding(Space0, Space0, Space0, indent)).Children(func() {
				// The chevron slot is always present, so files line up with
				// the folders they sit beside.
				if row.Dir {
					ui.Icon(IconChevron).Style(s.FontSize(IconCompact), s.TextColor(p.InkMuted), s.NoShrink(true)).Style(s.Rotate(func() float32 {
						if latest().Expanded {
							return 90
						}
						return 0
					}))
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
						OnClick(func() {
							if fn := host().Actions.OpenFile; fn != nil {
								fn(row.Path)
							}
						}).Children(func() {

						ui.Icon(IconExternal).Style(s.FontSize(IconTiny), s.TextColor(p.InkFaint))
					})
				}
			})
		})
		ui.Show(func() bool { return latest().Note != "" }, func() {

			ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, Space3, Space1, 8+indent+16)).Children(func() {

				mono(ui.Text(func() string { return latest().Note })).Style(s.FontSize(TypeBadge), s.TextColor(p.InkMuted), s.SingleLine(true), s.MinWidth(0))
			})
		})
	})
}
