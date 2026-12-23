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
	List           *ui.ListElement[historyRow, historyListKey]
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
// otherwise the session identified by id at index in the published Entries.
type historyRow struct {
	group string
	id    string
	index int
}

// historyRowsSnapshot binds one laid-out row slice to its monotonic cache
// build version so memo equality is O(1) on unchanged frames while every
// new publication (including equal-shape replacements) notifies the list.
type historyRowsSnapshot struct {
	version uint64
	rows    []historyRow
}

// historyListKey is the list's stable item key. Group headings and session IDs
// are separated by the group flag so a session whose ID reads like a heading
// cannot collide with one, without boxing into an interface or allocating a
// combined string per row.
type historyListKey struct {
	group bool
	value string
}

func historyRowKey(entries []HistorySession, r historyRow) historyListKey {
	if r.group != "" {
		return historyListKey{group: true, value: r.group}
	}
	if r.id != "" {
		return historyListKey{value: r.id}
	}
	if r.index >= 0 && r.index < len(entries) {
		return historyListKey{value: entries[r.index].ID}
	}
	return historyListKey{}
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
		rows = append(rows, historyRow{id: entries[i].ID, index: i})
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

// rowsSnapshot returns the rows and publication version for the state's
// entries at now, building them only when something they depend on changed.
func (state *HistoryState) rowsSnapshot(now time.Time) historyRowsSnapshot {
	cache := &state.rowCache
	var first *HistorySession
	if len(state.Entries) > 0 {
		first = &state.Entries[0]
	}
	day := historyDayOf(now)
	if cache.valid && cache.revision == state.Revision && cache.first == first &&
		cache.count == len(state.Entries) && cache.day == day && cache.zone == now.Location() {
		return historyRowsSnapshot{version: uint64(cache.builds), rows: cache.rows}
	}
	cache.rows = historyRows(state.Entries, now)
	cache.valid, cache.revision, cache.first, cache.count = true, state.Revision, first, len(state.Entries)
	cache.day, cache.zone = day, now.Location()
	cache.builds++
	return historyRowsSnapshot{version: uint64(cache.builds), rows: cache.rows}
}

// rowsFor returns the rows for the state's entries at now, building them only
// when something they depend on changed.
func (state *HistoryState) rowsFor(now time.Time) []historyRow {
	return state.rowsSnapshot(now).rows
}

func findHistoryEntry(state *HistoryState, snap historyRowsSnapshot, sessionID string, rowIdx, entryHint int) (HistorySession, bool) {
	if rowIdx >= 0 && rowIdx < len(snap.rows) {
		row := snap.rows[rowIdx]
		if row.group == "" && row.id == sessionID && row.index >= 0 && row.index < len(state.Entries) && state.Entries[row.index].ID == sessionID {
			return state.Entries[row.index], true
		}
	}
	if entryHint >= 0 && entryHint < len(state.Entries) && state.Entries[entryHint].ID == sessionID {
		return state.Entries[entryHint], true
	}
	for i := range state.Entries {
		if state.Entries[i].ID == sessionID {
			return state.Entries[i], true
		}
	}
	return HistorySession{}, false
}

func historyEntryTitle(e HistorySession) string {
	if strings.TrimSpace(e.Title) != "" {
		return e.Title
	}
	return e.ID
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

func historyDialog(state *HistoryState, readHistory func() HistoryHost, p Palette, onClose func()) {
	size := ui.Current().Size()
	run := func(action string) {
		if fn := readHistory().Run; fn != nil {
			fn(action)
		}
	}
	open := ui.NewSignal(state.Open)
	ui.Watch(open.Get, func(value, previous bool) {
		state.Open = value
		if !value && previous {
			state.releaseRows()
			if fn := readHistory().Close; fn != nil {
				fn()
			}
			if onClose != nil {
				onClose()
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
				querySig := bindFormValue(&state.DraftQuery)
				ui.Watch(func() string {
					readHistory()
					return state.DraftQuery
				}, func(model, _ string) {
					if querySig.Peek() != model {
						querySig.Set(model)
					}
				})
				ui.Row().Style(s.Width(s.Fill), s.Gap(Space3)).Children(func() {

					ui.TextInput(querySig).Placeholder("Search titles…").OnSubmit(func() { run("search") }).Label("Search history titles").Style(s.FontSize(TypeInput), s.Grow(1), s.MinWidth(0))
					ui.Button("Search").Style(s.FontSize(TypeControl)).Disabled(func() bool { return readHistory().Run == nil }).OnClick(func() { run("search") })

					ui.Show(func() bool {
						readHistory()
						return strings.TrimSpace(querySig.Get()) != "" || state.Query != ""
					}, func() {
						ui.Button("Clear").Label("Clear history search").Style(s.FontSize(TypeControl)).OnClick(func() {
							state.DraftQuery = ""
							querySig.Set("")
							run("search")
						})
					})
				})
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
					choiceAll := bindFormValue(&state.All)
					ui.Watch(func() bool {
						readHistory()
						return state.All
					}, func(model, _ bool) {
						if choiceAll.Peek() != model {
							choiceAll.Set(model)
						}
					})
					ui.RadioGroup(func() {
						for _, opt := range []struct {
							label string
							all   bool
						}{
							{"This workspace", false},
							{"All workspaces", true},
						} {
							opt := opt
							seg := ui.RadioBase(choiceAll, opt.all).Label(opt.label).
								Style(s.Height(26), s.Padding(Space0, ButtonPadX), s.Radius(RadiusControl), s.Align(s.Center), s.Justify(s.Center)).
								OnChange(func() {
									state.All = choiceAll.Peek()
									run("search")
								})
							stateSurfaceWhen(seg, p, func() bool { return choiceAll.Get() == opt.all }).Children(func() {
								ui.Text(opt.label).Style(s.FontSize(TypeControl), s.TextColor(p.Ink), s.SingleLine(true))
							})
						}
					}).Style(s.Direction(s.Horizontal), s.Gap(Space1), s.Padding(Space1), s.Radius(RadiusBubble), s.Background(p.Sunken), s.NoShrink(true)).Label("History scope")
				})

				mono(ui.Text(func() string {
					readHistory()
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
					return text
				})).Style(s.FontSize(TypeBadge), s.TextColor(p.InkMuted))

				ui.Show(func() bool { readHistory(); return state.Problem != "" }, func() {
					ui.Text(func() string { readHistory(); return state.Problem }).Style(s.FontSize(TypeControl), s.TextColor(p.Danger))
				})

				ui.Show(func() bool { readHistory(); return state.ResumeProblem != "" }, func() {
					ui.Text(func() string { readHistory(); return state.ResumeProblem }).Style(s.FontSize(TypeControl), s.TextColor(p.Danger))
				})
			})

			ui.Box().Style(s.Height(1), s.Width(s.Fill), s.Background(p.Hairline))

			rowsMemo := ui.NewMemoFunc(func() historyRowsSnapshot {
				h := readHistory()
				now := h.Now
				if now.IsZero() {
					now = time.Now()
				}
				return state.rowsSnapshot(now)
			}, func(a, b historyRowsSnapshot) bool {
				return a.version == b.version
			})

			ui.Show(func() bool { return len(rowsMemo.Get().rows) > 0 }, func() {
				state.List = ui.List(func() []historyRow { return rowsMemo.Get().rows }, func(row historyRow) historyListKey { return historyRowKey(state.Entries, row) }, func(r historyRow, lr ui.ListRow) {
					if r.group != "" {

						ui.Text(r.group).Style(s.FontSize(TypeControl), s.FontWeight(500), s.TextColor(p.InkMuted), s.Padding(Space6, Space7, Space3, Space7))
						return
					}
					sessionID := r.id
					if sessionID == "" {
						if r.index < 0 || r.index >= len(state.Entries) {
							return
						}
						sessionID = state.Entries[r.index].ID
					}
					currentEntry := func() (HistorySession, bool) {
						return findHistoryEntry(state, rowsMemo.Get(), sessionID, lr.Index(), r.index)
					}
					isLive := func() bool { return readHistory().Live[sessionID] }
					isActive := func() bool { return readHistory().ActiveID == sessionID }
					// The sidebar marks its selected history row with a
					// rounded SurfaceHi chip inset 8px from both list edges.
					// The drawer once painted a flat, full-bleed Sunken band
					// instead, so the same list read as two different
					// controls. The outer row supplies the inset; the inner
					// one is the surface that lights up.
					ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, Space4)).Children(func() {
						line := ui.Row().Style(s.Width(s.Fill), s.Padding(Space0, Space3, Space0, Space3), s.Gap(Space1), s.Align(s.Center), s.Radius(controlRadius)).Label("History row " + sessionID)

						stateSurfaceWhen(line, p, isActive)
						line.Children(func() {
							button := ui.ButtonBase().Label("Resume history " + sessionID).Style(s.Grow(1), s.MinWidth(0), s.Padding(Space4, Space0), s.Gap(Space1), s.Direction(s.Vertical), s.Align(s.Stretch)).Disabled(func() bool {
								return readHistory().Resume == nil || state.Deleting
							}).OnClick(func() {
								h := readHistory()
								if h.Resume != nil && !state.Deleting {
									if e, ok := currentEntry(); ok {
										h.Resume(e.ID, e.Workspace)
									}
								}
							})
							button.Children(func() {
								type historyEntryKey struct {
									title     string
									workspace string
									turns     int
									when      string
									showAll   bool
								}
								ui.DynamicOn(func() historyEntryKey {
									h := readHistory()
									e, ok := currentEntry()
									if !ok {
										return historyEntryKey{}
									}
									when := ""
									if h.Rel != nil {
										when = h.Rel(e.UpdatedAtMS)
									}
									return historyEntryKey{
										title:     historyEntryTitle(e),
										workspace: e.Workspace,
										turns:     e.Turns,
										when:      when,
										showAll:   state.All,
									}
								}, func(k historyEntryKey) {
									if k.title == "" {
										return
									}
									// The row is the sidebar History section's row
									// at drawer width: clock icon, 12px title, the
									// 10px turn count at the right edge, and the
									// 10px relative time under the title.
									ui.Row().Style(s.Width(s.Fill), s.Gap(Space4), s.Align(s.Center)).Children(func() {

										ui.Icon(IconClock).Style(s.FontSize(IconMedium), s.TextColor(p.InkMuted), s.NoShrink(true))

										ui.Text(k.title).Style(s.FontSize(TypeInput), s.TextColor(p.Ink), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
										if k.turns > 0 {

											ui.Text(itoa(k.turns)+" turns").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
										}
										ui.DynamicOn(func() string {
											if isActive() {
												return "Current"
											}
											if isLive() {
												return "Open"
											}
											return ""
										}, func(badge string) {
											if badge != "" {
												ui.Text(badge).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.NoShrink(true))
											}
										})
									})
									if k.when != "" || k.showAll && k.workspace != "" {
										ui.Row().Style(s.Width(s.Fill), s.Gap(Space3), s.Padding(Space0, Space0, Space0, Space10)).Children(func() {
											if k.when != "" {

												ui.Text(k.when).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true), s.NoShrink(true))
											}
											if k.showAll && k.workspace != "" {

												ui.Text(k.workspace).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.MinWidth(0), s.SingleLine(true)).Tooltip(k.workspace)
											}
										})
									}
								})
							})
							ui.Show(func() bool { return readHistory().Fork != nil }, func() {
								ui.Button("Fork").Label("Fork saved session "+sessionID).
									Style(s.FontSize(TypeControl), s.Padding(InlinePadY, InlinePadX)).Disabled(func() bool {
									readHistory()
									return state.Deleting
								}).
									OnClick(func() {
										h := readHistory()
										if h.Fork != nil && !state.Deleting {
											if e, ok := currentEntry(); ok {
												h.Fork(e.ID)
											}
										}
									})
							})
							ui.Show(func() bool { return readHistory().Delete != nil }, func() {
								del := ui.Button("").Label("Delete saved session "+sessionID).
									Tooltip(historyDeleteTip(isLive())).Style(s.Width(28), s.Height(28), s.Padding(Space0), s.Radius(RadiusChip), s.BorderWidth(0), s.Background(s.Transparent)).Disabled(func() bool {
									return isLive() || state.Deleting
								}).
									OnClick(func() {
										h := readHistory()
										if h.Delete != nil && !h.Live[sessionID] && !state.Deleting {
											if e, ok := currentEntry(); ok {
												h.Delete(e.ID, historyEntryTitle(e))
											}
										}
									})
								hovered := ui.NewSignal(false)
								del.OnHover(hovered.Set)
								del.Style(s.Hover(s.Background(p.Danger.Alpha(0.10))))
								del.Children(func() {

									ui.Icon(IconTrash).Style(s.FontSize(IconLarge), s.TextColor(func() s.Color {
										if hovered.Get() && !isLive() && !state.Deleting {
											return p.Danger
										}
										return p.InkMuted
									}))
								})
							})
						})
					})
				})
				state.List.Style(s.Height(func() float32 { return min(float32(400), max(float32(100), size.Get().Height-260)) }), s.Width(s.Fill)).Label("History results")
			}, func() {
				ui.Text(func() string {
					readHistory()
					if state.Problem != "" {
						return "Could not load history."
					}
					if state.Busy {
						return "Loading history…"
					}
					if state.Query != "" {
						if state.HasMore() {
							return "No matches yet."
						}
						return "No matching titles."
					}
					return "No saved sessions."
				}).Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Padding(Space12, Space7))
			})

			ui.Row().Style(s.Width(s.Fill), s.Padding(Space5, Space7), s.Gap(Space4), s.Align(s.Center), s.BorderColor(p.Hairline), s.BorderWidth(1, 0, 0, 0)).Children(func() {
				ui.Button("Refresh").Style(s.FontSize(TypeControl)).OnClick(func() { run("search") }).Disabled(func() bool {
					return readHistory().Run == nil || state.Deleting
				})

				ui.Show(func() bool {
					return readHistory().Clear != nil && state.Query == "" && len(state.Entries) > 0
				}, func() {
					clear := ui.Button("Clear all").Label("Clear all session history").
						Tooltip("Delete saved sessions in this scope").Style(s.FontSize(TypeControl), s.BorderWidth(0), s.Background(p.Surface), s.TextColor(p.Danger)).
						Disabled(func() bool { readHistory(); return state.Deleting }).OnClick(func() {
						h := readHistory()
						if h.Clear != nil && !state.Deleting {
							h.Clear(state.All)
						}
					})

					clear.Style(s.Hover(s.Background(p.Danger.Alpha(0.10))))
				})
				ui.Box().Style(s.Grow(1))

				type footerKey struct {
					mode     string
					disabled bool
				}
				ui.DynamicOn(func() footerKey {
					h := readHistory()
					switch {
					case state.HasMore() || state.Problem != "":
						label := "Load more"
						if state.Problem != "" {
							label = "Retry"
						}
						return footerKey{mode: label, disabled: state.Busy || state.Deleting || h.Run == nil}
					case state.Loaded && !state.Busy && !state.Deleting:
						return footerKey{mode: "end"}
					default:
						return footerKey{}
					}
				}, func(k footerKey) {
					switch k.mode {
					case "Load more", "Retry":
						ui.Button(k.mode).Label("Load more history").Style(s.FontSize(TypeControl)).Disabled(k.disabled).OnClick(func() { run("more") })
					case "end":
						ui.Text("End of history").Style(s.FontSize(TypeControl), s.TextColor(p.InkMuted))
					}
				})
			})
		})
	})
}
