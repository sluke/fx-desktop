package chrome

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/history"
)

// HistorySession is one saved conversation.
type HistorySession = history.Session

// HistoryState is the panel's own state plus the query controller it renders.
// The split is deliberate: Open, the search field, the delete progress and the
// list's scroll position belong to the view; the cursor walk, the dedupe sets,
// the request generation and the matches belong to history.Paging and are
// snapshotted before every worker.
type HistoryState struct {
	Open, Deleting bool
	DraftQuery     string
	ResumeProblem  string
	List           *ui.ListElement[historyRow, any]
	history.Paging
	// rowCache is the list's rows as last laid out; see historyRowCache.
	rowCache historyRowCache
}

type HistoryHost struct {
	Close    func()
	Run      func(action string)
	Resume   func(id, workspace string)
	Fork     func(id string)
	Delete   func(id, title string)
	Clear    func(all bool)
	ActiveID string
	// Rel renders a row's UpdatedAtMS as the sidebar's relative time
	// ("just now", "5m ago"). The app injects presenter.RelTime; the
	// drawer only knows the contract. A nil Rel hides the line.
	Rel func(ms int64) string
	// Live names conversations open in any app window. Their rows still
	// resume, but cannot be deleted until the window closes.
	Live map[string]bool
	Now  time.Time
}

// historyDay is one local day's group boundaries, in Unix milliseconds. It is
// computed once per build of the rows rather than once per row: every row is
// compared against the same three instants.
type historyDay struct {
	today, yesterday, week int64
}

func historyDayOf(now time.Time) historyDay {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return historyDay{
		today:     start.UnixMilli(),
		yesterday: start.AddDate(0, 0, -1).UnixMilli(),
		week:      start.AddDate(0, 0, -7).UnixMilli(),
	}
}

func (d historyDay) group(ms int64) string {
	switch {
	case ms <= 0:
		return "Unknown date"
	case ms >= d.today:
		return "Today"
	case ms >= d.yesterday:
		return "Yesterday"
	case ms >= d.week:
		return "Previous 7 days"
	default:
		return "Older"
	}
}

func historyDate(ms int64, now time.Time) string {
	return historyDayOf(now).group(ms)
}

// historyRow is one line of the list: a date heading when group is set,
// otherwise the session at index.
type historyRow struct {
	group string
	index int
}

// historyGroupKey and historySessionKey are the list's stable item keys. They
// are distinct types so a session whose ID happens to read like a heading
// cannot collide with one, and so no key string is built per row.
type (
	historyGroupKey   string
	historySessionKey string
)

func historyRowKey(entries []HistorySession, r historyRow) any {
	if r.group != "" {
		return historyGroupKey(r.group)
	}
	return historySessionKey(entries[r.index].ID)
}

// historyRows lays entries out under their date headings. It is the cold
// build: one pass and one slice, whatever the number of entries.
func historyRows(entries []HistorySession, now time.Time) []historyRow {
	if len(entries) == 0 {
		return nil
	}
	day := historyDayOf(now)
	// Sorted entries cross each of the five headings at most once.
	rows := make([]historyRow, 0, len(entries)+5)
	last := ""
	for i := range entries {
		group := day.group(entries[i].UpdatedAtMS)
		if group != last {
			rows = append(rows, historyRow{group: group})
			last = group
		}
		rows = append(rows, historyRow{index: i})
	}
	return rows
}

// historyRowCache keeps the laid-out rows between frames. The panel is drawn
// every frame, but its rows change only when the published entries or the
// local day do; rebuilding them each time cost an allocation per loaded
// session per frame (r10 §4).
//
// The key is the paging revision — which moves on every Apply and Reset, so a
// same-length replacement is seen — plus the slice's own identity, which
// covers a caller that assigns Entries directly, plus the day's boundaries
// and location, which cover midnight and a time-zone change. Each row's
// relative time is not cached: it is rendered from the clock when drawn.
type historyRowCache struct {
	rows     []historyRow
	valid    bool
	revision uint64
	first    *HistorySession
	count    int
	day      historyDay
	zone     *time.Location
	// builds counts cold builds, so a test can prove a quiet panel does not
	// rebuild.
	builds int
}

// rowsFor returns the rows for the state's entries at now, building them only
// when something they depend on changed.
func (state *HistoryState) rowsFor(now time.Time) []historyRow {
	cache := &state.rowCache
	var first *HistorySession
	if len(state.Entries) > 0 {
		first = &state.Entries[0]
	}
	day := historyDayOf(now)
	if cache.valid && cache.revision == state.Revision && cache.first == first &&
		cache.count == len(state.Entries) && cache.day == day && cache.zone == now.Location() {
		return cache.rows
	}
	cache.rows = historyRows(state.Entries, now)
	cache.valid, cache.revision, cache.first, cache.count = true, state.Revision, first, len(state.Entries)
	cache.day, cache.zone = day, now.Location()
	cache.builds++
	return cache.rows
}

// releaseRows drops the cached rows. A closed panel keeps nothing derived.
func (state *HistoryState) releaseRows() {
	state.rowCache = historyRowCache{builds: state.rowCache.builds}
}

func historyDeleteTip(live bool) string {
	if live {
		return "Close this conversation before deleting it"
	}
	return "Delete saved session"
}

func historyDialog(state *HistoryState, h HistoryHost, p Palette) {
	c := ui.Current()

	height := c.Size().Get().Height
	run := func(action string) {
		if h.Run != nil {
			h.Run(action)
		}
	}
	now := h.Now
	if now.IsZero() {
		now = time.Now()
	}
	rows := state.rowsFor(now)
	open := ui.NewSignal(state.Open)
	ui.Watch(open.Get, func(value, previous bool) {
		state.Open = value
		if !value && previous {
			state.releaseRows()
			if h.Close != nil {
				h.Close()
			}
		}
	})
	drawSheet(open, func() Palette { return p }, "Session history", 0, func(open *ui.Signal[bool]) {
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Padding(Space5, Space7), s.Align(s.Center)).Children(func() {
				sheetTitle("Session history", p.InkStrong)
				ui.Box().Style(s.Grow(1))

				ui.Button("Close").Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.InkMuted)).OnClick(func() { open.Set(false) })
			})
			ui.Column().Style(s.Width(s.Fill), s.Padding(Space0, Space7, Space5, Space7), s.Gap(Space4)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(Space3)).Children(func() {

					ui.TextInput(bindFormValue(&state.DraftQuery)).Placeholder("Search titles…").OnSubmit(func() { run("search") }).Label("Search history titles").Style(s.FontSize(TypeInput), s.Grow(1), s.MinWidth(0))
					ui.Button("Search").Style(s.FontSize(TypeControl)).Disabled(h.Run == nil).OnClick(func() { run("search") })

					if strings.TrimSpace(state.DraftQuery) != "" || state.Query != "" {
						ui.Button("Clear").Label("Clear history search").Style(s.FontSize(TypeControl)).OnClick(func() { state.DraftQuery = ""; run("search") })
					}
				})
				ui.RadioGroup(func() {
					choiceAll := bindFormValue(&state.All)

					ui.Radio(choiceAll, false, "This workspace").Style(s.FontSize(TypeControl)).OnChange(func() { run("search") })

					ui.Radio(choiceAll, true, "All workspaces").Style(s.FontSize(TypeControl)).OnChange(func() { run("search") })
				}).Style(s.Direction(s.Horizontal), s.Gap(Space9)).Label("History scope")
				text := fmt.Sprintf("%d sessions loaded", len(state.Entries))
				if len(state.Entries) == 1 {
					text = "1 session loaded"
				}
				if state.Query != "" {
					text = fmt.Sprintf("%d matches · %d sessions searched", len(state.Entries), state.Scanned)
					if len(state.Entries) == 1 {
						text = fmt.Sprintf("1 match · %d sessions searched", state.Scanned)
					}
				}
				if state.Busy {
					text += " · Loading…"
				}
				if state.Deleting {
					text += " · Deleting…"
				}

				mono(ui.Text(text)).Style(s.FontSize(TypeBadge), s.TextColor(p.InkMuted))

				if state.Problem != "" {

					ui.Text(state.Problem).Style(s.FontSize(TypeControl), s.TextColor(p.Danger))
				}

				if state.ResumeProblem != "" {

					ui.Text(state.ResumeProblem).Style(s.FontSize(TypeControl), s.TextColor(p.Danger))
				}
			})

			ui.Box().Style(s.Height(1), s.Width(s.Fill), s.Background(p.Hairline))

			if len(rows) > 0 {

				state.List = ui.List(rows, func(row historyRow) any { return historyRowKey(state.Entries, row) }, func(r historyRow, _ ui.ListRow) {
					if r.group != "" {

						ui.Text(r.group).Style(s.FontSize(TypeControl), s.FontWeight(500), s.TextColor(p.InkMuted), s.Padding(Space6, Space7, Space3, Space7))
						return
					}
					e := state.Entries[r.index]
					title := e.Title
					if strings.TrimSpace(title) == "" {
						title = e.ID
					}
					live := h.Live[e.ID]
					// The sidebar marks its selected history row with a
					// rounded SurfaceHi chip inset 8px from both list edges.
					// The drawer once painted a flat, full-bleed Sunken band
					// instead, so the same list read as two different
					// controls. The outer row supplies the inset; the inner
					// one is the surface that lights up.
					ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, Space4)).Children(func() {
						line := ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, Space3, Space0, Space3), s.Gap(Space1), s.Align(s.Center), s.Radius(controlRadius)).Label("History row " + e.ID)

						stateSurface(line, p, e.ID == h.ActiveID)
						line.Children(func() {
							button := ui.ButtonBase().Label("Resume history "+e.ID).Style(s.Grow(1), s.MinWidth(0), s.Padding(Space4, Space0), s.Gap(Space1), s.Direction(s.Vertical), s.Align(s.Stretch)).Disabled(h.Resume == nil || state.Deleting).OnClick(func() {
								if h.Resume != nil && !state.Deleting {
									h.Resume(e.ID, e.Workspace)
								}
							})
							button.Children(func() {
								// The row is the sidebar History section's row
								// at drawer width: clock icon, 12px title, the
								// 10px turn count at the right edge, and the
								// 10px relative time under the title.
								ui.Row().Style(s.Width(s.Fill), s.Gap(Space4), s.Align(s.Center)).Children(func() {

									ui.Icon(IconClock).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted), s.NoShrink(true))

									ui.Text(title).Style(s.FontSize(TypeInput), s.TextColor(p.Ink), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
									if e.Turns > 0 {

										ui.Text(itoa(e.Turns)+" turns").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
									}
									if e.ID == h.ActiveID {

										ui.Text("Current").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.NoShrink(true))
									} else if live {

										ui.Text("Open").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.NoShrink(true))
									}
								})
								when := ""
								if h.Rel != nil {
									when = h.Rel(e.UpdatedAtMS)
								}
								if when != "" || state.All {
									ui.Row().Style(s.Width(s.Fill), s.Gap(Space3), s.Padding(Space0, Space0, Space0, Space10)).Children(func() {
										if when != "" {

											ui.Text(when).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
										}
										if state.All && e.Workspace != "" {

											ui.Text(e.Workspace).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.MinWidth(0), s.SingleLine(true)).Tooltip(e.Workspace)
										}
									})
								}
							})
							if h.Fork != nil {
								ui.Button("Fork").Label("Fork saved session "+e.ID).
									Style(s.FontSize(TypeControl), s.Padding(InlinePadY, InlinePadX)).Disabled(state.Deleting).
									OnClick(func() {
										if !state.Deleting {
											h.Fork(e.ID)
										}
									})
							}
							if h.Delete != nil {
								del := ui.Button("").Label("Delete saved session "+e.ID).
									Tooltip(historyDeleteTip(live)).Style(s.Width(28), s.Height(28), s.Padding(Space0), s.Radius(RadiusChip), s.BorderWidth(0), s.Background(s.Transparent)).Disabled(live || state.Deleting).
									OnClick(func() {
										if h.Delete != nil && !live && !state.Deleting {
											h.Delete(e.ID, title)
										}
									})
								hovered := ui.NewSignal(false)
								del.OnHover(hovered.Set)
								del.Style(s.Hover(s.Background(p.Danger.Alpha(0.10))))
								del.Children(func() {

									ui.Icon(IconTrash).Style(s.FontSize(IconLarge), s.TextColor(func() s.Color {
										if hovered.Get() && !live && !state.Deleting {
											return p.Danger
										}
										return p.InkMuted
									}))
								})
							}
						})
					})
				})
				state.List.Style(s.Height(min(float32(400), max(float32(100), height-260))), s.Width(s.Fill)).Label("History results")
			} else {
				message := "No saved sessions."
				if state.Problem != "" {
					message = "Could not load history."
				} else if state.Busy {
					message = "Loading history…"
				} else if state.Query != "" {
					message = "No matching titles."
					if state.HasMore() {
						message = "No matches yet."
					}
				}

				ui.Text(message).Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Padding(Space12, Space7))
			}

			ui.Row().Style(s.Width(s.Fill), s.Padding(Space5, Space7), s.Gap(Space4), s.Align(s.Center), s.BorderColor(p.Hairline), s.BorderWidth(1, 0, 0, 0)).Children(func() {
				ui.Button("Refresh").Style(s.FontSize(TypeControl)).OnClick(func() { run("search") }).Disabled(h.Run == nil || state.Deleting)

				if h.Clear != nil && state.Query == "" && len(state.Entries) > 0 {

					clear := ui.Button("Clear all").Label("Clear all session history").
						Tooltip("Delete saved sessions in this scope").Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.Danger)).
						Disabled(state.Deleting).OnClick(func() {
						if h.Clear != nil && !state.Deleting {
							h.Clear(state.All)
						}
					})

					clear.Style(s.Hover(s.Background(p.Danger.Alpha(0.10))))
				}
				ui.Box().Style(s.Grow(1))

				if state.HasMore() || state.Problem != "" {
					label := "Load more"
					if state.Problem != "" {
						label = "Retry"
					}
					ui.Button(label).Label("Load more history").Style(s.FontSize(TypeControl)).Disabled(state.Busy || state.Deleting || h.Run == nil).OnClick(func() { run("more") })
				} else if state.Loaded && !state.Busy && !state.Deleting {

					ui.Text("End of history").Style(s.FontSize(TypeControl), s.TextColor(p.InkMuted))
				}
			})
		})
	})
}
