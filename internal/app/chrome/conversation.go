package chrome

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"fx-desktop/internal/conversation"
	"fx-desktop/internal/workspace"
)

// copyFeedbackDuration is how long the Copy button reads "Copied" before it
// reverts, mirroring the design mock. A var so tests can shorten it.
var copyFeedbackDuration = 1600 * time.Millisecond

// DiffLine kinds are the workspace's semantic classification; chrome only
// maps them to colors. They are re-exported so the rendering code keeps its
// vocabulary without owning the data model.
const (
	DiffContext = workspace.DiffContext
	DiffAdd     = workspace.DiffAdd
	DiffDel     = workspace.DiffDel
)

// The transcript, approval and configuration models are the conversation
// package's. chrome renders them and maps their semantic fields to colors; it
// does not own them, so the app never has to depend on this package to name a
// message.
type ChatMessage = conversation.Message
type ShellResult = conversation.ShellResult
type DiffInfo = conversation.DiffInfo
type PermissionOption = conversation.PermissionOption
type ChatPermission = conversation.Permission

// DiffLine is one classified diff line: Kind is "context", "add" or "del".
type DiffLine = workspace.DiffLine

const historySentinelRowID = ^uint64(0)

type transcriptRow struct {
	start, count int
	id           uint64
	role         string
}

type ConversationState struct {
	NoticesOpen bool
	Draft       string
	List        *ui.ListElement[transcriptRow, uint64]
	Markdown    markdown.Options
	Expanded    map[uint64]bool
	// DiffFolded records diffs the user collapsed. A diff shows by default,
	// so absence means "open".
	DiffFolded map[uint64]bool
	// Payloads holds each expanded tool call's laid-out payload, keyed by
	// message. A frame must not re-parse a session-sized JSON: the format
	// and the alignment are the same until the text changes.
	Payloads map[uint64]payloadCache
	// ConfigOpen is the fx config id whose picker is open ("" = none) and
	// ConfigQuery filters its choices.
	ConfigOpen     string
	ConfigQuery    string
	ConfigListOpen bool
	configRevision *ui.Signal[uint64]
	// AdvancedOpen edits the model-dependent effort, fast and Ultra settings
	// that fx accepts through session/set_config_option but does not list in
	// session/new. The drafts are copied from the host when the panel opens.
	AdvancedOpen   bool
	AdvancedEffort string
	AdvancedFast   bool
	AdvancedUltra  bool
	Input          ui.Element
	// Attachments are the images waiting to ride the next prompt, and
	// AttachError explains why the last one was refused ("" = no refusal).
	Attachments []Attachment
	AttachError string
	// Mention is the @ picker over the composer: the mention the caret is in
	// (MentionStart–MentionEnd, so taking one replaces exactly it), what has
	// been typed of it, and which row is highlighted.
	MentionOpen              bool
	MentionQuery             string
	MentionStart, MentionEnd int
	MentionActive            int
	// MentionClosed is the mention Escape turned down, as it read then: the
	// picker is recomputed from the field every pass, so a dismissal has to
	// outlive the pass that made it. Leaving the mention forgets it.
	MentionClosed string
	// mentionRank caches the last picker ranking. The picker and the keyboard
	// path share it, so a frame does not walk the project twice. A new query,
	// snapshot, project or limit misses. Closing the picker drops it.
	mentionRankOK   bool
	mentionRankKey  mentionRankKey
	mentionRankRows []MentionFile
	// mentionSeen is the last answer to "which mention is the caret in". The
	// composer asks on every frame, and the answer only depends on the draft
	// and the caret: reading it again decoded the whole draft into runes each
	// frame, which for a pasted log is megabytes of allocation per frame.
	mentionSeen mentionLookup
	// MentionCaretAt is where taking a mention leaves the caret, which the
	// next pass to build the field puts there: a caret can only be moved
	// while that pass runs, and the accept happens outside it.
	MentionCaretAt      int
	MentionCaretPending bool
	// historyAutoLoadedCursor prevents auto-triggering the same older-history
	// cursor more than once while the top sentinel remains visible.
	historyAutoLoadedCursor string
	// copied tracks which replies show their transient "Copied" feedback.
	// The click runs on the UI thread; the revert runs on a timer
	// goroutine, so access is guarded.

}
type ConversationHost struct {
	LoginNames                                         []string
	LoginRunning                                       bool
	Login                                              func(int)
	RetryFailed, RetryText, EditFailed, SwitchProvider func()
	LastUsage                                          string
	ForkPending                                        bool
	OpenFork                                           func()
	Notices                                            []string
	// Auth is fx's sign-in state. A signed-out session says so in place,
	// with the one way out, rather than only failing when a prompt runs.
	Auth                                  AuthNotice
	SignIn                                func()
	SwitchWorkspace                       func()
	Project, Model, Problem               string
	Messages                              []ChatMessage
	Ready, Busy, Stopping, ConfigChanging bool
	// CanSteer says fx can take a message into the running turn. While
	// Busy, the composer stays open either way: with CanSteer the message
	// steers, without it the app queues it for the turn's end.
	CanSteer bool
	// Queued is how many messages are already waiting for the turn to end.
	// PausedQueued is how many queued messages were paused after a stop or
	// turn error and require an explicit resume or discard.
	Queued        int
	PausedQueued  int
	ResumeQueued  func()
	DiscardQueued func()
	// Preparing says the app is reading the files this message names; the
	// draft stays in the composer until that finishes.
	Preparing bool
	// Configs and Modes are the session's live configuration, straight from
	// fx. Modes is the richer view of the permission mode; Configs is
	// rendered verbatim, so "model" is not a special case (§4.4.1).
	Configs []ConfigOption
	Modes   []ModeOption
	Mode    string
	// CanAttach says fx's promptCapabilities allow images. When it is false
	// the composer offers no way to attach one: advertising an affordance
	// fx would reject is worse than not having it.
	CanAttach bool
	// AttachFiles takes image paths dropped on the composer. AttachClipboard
	// reads an image off the clipboard; both report failure through
	// state.AttachError. PickImage opens the platform's image chooser, so
	// the composer has a visible button for what a dropped file would do.
	AttachFiles      func(paths []string)
	AttachClipboard  func()
	PickImage        func()
	RemoveAttachment func(id uint64)
	// MentionFiles are the project's files the @ picker offers, as the app
	// read them; MentionLoading and MentionProblem say whether they are on
	// their way or why they are not. OpenMentions asks the app for them when
	// the picker opens, so a mention is only ever offered from files that are
	// really in the project.
	//
	// CanMention is fx's promptCapabilities.embeddedContext. Without it a
	// message that names a file stays the words it is: offering a picker for
	// content fx would not take is the one thing the composer must not do.
	MentionFiles   []MentionFile
	MentionLoading bool
	MentionProblem string
	// MentionEpoch changes whenever the file snapshot is replaced, including
	// a replacement of the same length. MentionRoot is the project the list
	// belongs to. Together they are the picker's cache key.
	MentionEpoch uint64
	MentionRoot  string
	// MentionRecent holds bounded project-relative paths recently chosen or
	// referenced in this project, most recent first. Bare @ prioritizes these
	// (when present in MentionFiles) before instruction files and normal files.
	MentionRecent      []string
	MentionRecentEpoch uint64
	MentionAccepted    func(path string)
	CanMention         bool
	OpenMentions       func()
	// SetConfig changes one option by its fx config id. Everything routes
	// through here, mode included. CancelConfig cancels an in-flight
	// session/set_config_option via ACP $/cancel_request.
	SetConfig    func(configID, value string)
	CancelConfig func() bool
	// Paged history state (fx 0.0.20+). When HasOlderHistory is true, scrolling
	// to the top or clicking the header loads the next older page via
	// _fx/session/history without replacing the session.
	HasOlderHistory  bool
	HistoryLoading   bool
	HistoryDamaged   bool
	HistoryProblem   string
	HistoryCursorKey string
	LoadOlderHistory func() bool
	// Recovery and Thought are status. They are never written into the
	// transcript: a retry stays visible while the turn is still running,
	// and a thought chunk stays out of the assistant text.
	Recovery, Thought string
	// Effort/Fast/Ultra are model-dependent settings accepted by fx through
	// set_config_option without appearing in session/new. AdvancedProblem is
	// the last rejection (for example, a model without reasoning effort).
	Effort, AdvancedProblem string
	Fast, Ultra             bool
	SetAdvanced             func(effort string, fast, ultra bool)
	Permission              *ChatPermission
	Send                    func(text string, attachments []Attachment) bool
	// DraftEdited counts one edit of the composer's draft — typing, paste,
	// undo/redo, a mention insertion — so the app can tell the draft a
	// submission was taken from from one the user has changed since (§B5).
	DraftEdited      func()
	Stop             func()
	ChoosePermission func(id, option string)
	AnswerForm       func(string, map[string]string)
	// Changed repaints the window; the copy revert fires from a timer
	// goroutine, which may call it because Invalidate is goroutine-safe.
	Changed       func()
	TranscriptSeq uint64
}

// ConversationFrom mounts one composer and transcript per session key.
// Volatile host fields publish through revision without rebuilding inputs.
func ConversationFrom(state *ConversationState, key func() uint64, revision func() uint64, host func() ConversationHost) {
	ui.DynamicOn(key, func(uint64) {
		conversationBody(state, revision, host)
	})
}

// Conversation uses a centered reading column, restrained user bubbles and an
// anchored composer. Native lists keep long conversations and user scrolling stable.
func Conversation(state *ConversationState, h ConversationHost) {
	ConversationFrom(state, func() uint64 { return 0 }, func() uint64 { return 0 }, func() ConversationHost { return h })
}

func conversationBody(state *ConversationState, revision func() uint64, host func() ConversationHost) {
	current := ui.NewMemoFunc(func() ConversationHost {
		revision()
		return host()
	}, nil).Get
	c := ui.Current()
	p := palette(c.Theme())

	width := c.Size().Get().Width
	contentWidth := float32(740)
	if state.Expanded == nil {
		state.Expanded = make(map[uint64]bool)
	}
	state.Markdown.Theme = &markdown.Theme{Font: MonoFont, CodeFont: MonoFont, FontSize: 14, LineHeight: 1.6, CodeBlockRadius: 6, CodeBlockBorder: p.Hairline, CodeBlockBackground: p.Surface, CodeBackground: p.SurfaceHi, Rule: p.Hairline}
	state.Markdown.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -time.Millisecond}
	if state.ConfigOpen != "" {
		if _, ok := findConfig(current().Configs, state.ConfigOpen); !ok {
			closeConfig(state)
		}
	}
	if len(current().Configs) == 0 {
		state.ConfigListOpen = false
	}
	configRevision := ui.NewSignal(uint64(0))
	state.configRevision = configRevision
	ui.OnCleanup(func() {
		if state.configRevision == configRevision {
			state.configRevision = nil
		}
	})

	draft := ui.NewSignal(state.Draft)
	attachRev := ui.NewSignal(uint64(0))
	ui.Watch(func() string {
		revision()
		return state.Draft
	}, func(model, _ string) {
		if draft.Peek() != model {
			draft.Set(model)
		}
	})
	ui.Watch(func() uint64 {
		revision()
		return attachmentFingerprint(state.Attachments)
	}, func(_, _ uint64) {
		attachRev.Update(func(v uint64) uint64 { return v + 1 })
	})
	send := func(text string) bool {
		text = strings.TrimSpace(text)
		h := current()
		if (text == "" && len(state.Attachments) == 0) || !h.Ready || h.ConfigChanging || h.Send == nil {
			return false
		}
		// A running turn takes text alone: steering is text-only by contract,
		// and a queued message carries only what was written with it. Rather
		// than send the words and quietly drop the pictures, the composer
		// holds both (the button says so; Tooltip on the arrow).
		if h.Busy && len(state.Attachments) > 0 {
			return false
		}
		if h.Send(text, state.Attachments) {
			state.Draft = ""
			draft.Set("")
			state.Attachments = nil
			if h.DraftEdited != nil {
				h.DraftEdited()
			}
			state.AttachError = ""
			attachRev.Update(func(v uint64) uint64 { return v + 1 })
			if state.List != nil {
				state.List.ScrollToEnd()
			}
			state.Input.Focus()
			return true
		}
		return false
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0)).Children(func() {
		// The approval card is pinned above the transcript rather than
		// floated over the composer: a permission request is the one thing
		// that must never scroll out of view, and the transcript below it
		// keeps its own scroll position while the user decides (§4.2).
		ui.Show(func() bool {
			revision()
			return current().Permission != nil
		}, func() {
			ui.DynamicOn(func() string {
				revision()
				if perm := current().Permission; perm != nil {
					return perm.ID
				}
				return ""
			}, func(id string) {
				if id == "" {
					return
				}
				h := current()
				if h.Permission == nil {
					return
				}
				ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(Space8, Space12, Space0, Space12), style.NoShrink(true)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentWidth)).Children(func() {
						if len(h.Permission.Questions) > 0 {
							questionCard(current, p, h.Permission)
							return
						}
						permissionCard(current, p, h.Permission)
					})
				})
			})
		})
		ui.DynamicOn(func() bool {
			h := current()
			return len(h.Messages) > 0 || showHistoryHeader(h)
		}, func(hasTranscript bool) {
			if !hasTranscript {
				h := current()
				ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Align(style.Center), style.Justify(style.Center), style.Padding(Space12)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentWidth), style.Align(style.Center), style.Gap(Space5)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(Space4)).Children(func() {
							signalDot(p.Accent, 6)

							mono(ui.Text("AGENT WORKSPACE")).Style(style.FontSize(TypeBadge), style.FontWeight(600), style.LetterSpacing(1.2), style.TextColor(p.InkMuted))
						})

						ui.Text("What are we working on?").Style(style.Font(MonoFont), style.FontSize(DisplayLead), style.FontWeight(500), style.LetterSpacing(-.6), style.TextColor(p.InkStrong), style.TextAlign(style.Center))
						if h.Project != "" {

							ui.Row().Style(style.Align(style.Center), style.Gap(Space3), style.Padding(Space1, Space4), style.Radius(RadiusChip), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline)).Children(func() {

								mono(ui.Text(h.Project)).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
							})
						}
					})
				})
				return
			}
			var cachedRows, display []transcriptRow
			var lastSeq uint64
			var lastHeader bool
			rowsSig := ui.NewSignalFunc([]transcriptRow(nil), nil)
			syncRows := func(h ConversationHost) {
				msgs := h.Messages
				wantHeader := showHistoryHeader(h)
				wantLen := len(msgs)
				if wantHeader {
					wantLen++
				}
				if h.TranscriptSeq != 0 && h.TranscriptSeq == lastSeq && wantHeader == lastHeader && wantLen == len(cachedRows) {
					return
				}
				if h.TranscriptSeq == 0 && wantHeader == lastHeader && wantLen == len(cachedRows) {
					offset := 0
					if wantHeader {
						offset = 1
					}
					same := true
					for i, m := range msgs {
						if cachedRows[i+offset].id != m.ID || cachedRows[i+offset].role != m.Role {
							same = false
							break
						}
					}
					if same {
						return
					}
				}
				prevFirstMsgID := uint64(0)
				prevOffset := 0
				if lastHeader && len(cachedRows) > 0 && cachedRows[0].id == historySentinelRowID {
					prevOffset = 1
				}
				if len(cachedRows) > prevOffset {
					prevFirstMsgID = cachedRows[prevOffset].id
				}
				prependedAnchorRow := -1
				if prevFirstMsgID != 0 && len(msgs) > len(cachedRows)-prevOffset && msgs[0].ID != prevFirstMsgID {
					for i, m := range msgs {
						if m.ID == prevFirstMsgID && i > 0 {
							prependedAnchorRow = i
							if wantHeader {
								prependedAnchorRow++
							}
							break
						}
					}
				}
				wasAtSentinel := false
				if state.List != nil && state.List.Valid() {
					if prependedAnchorRow >= 0 {
						first, _ := state.List.Visible()
						wasAtSentinel = lastHeader && first == 0
						state.List.HoldPlace()
					} else if !state.List.AtEnd() {
						state.List.HoldPlace()
					}
				}
				from := 0
				if wantHeader == lastHeader && len(msgs) > len(cachedRows)-prevOffset && (len(cachedRows) == prevOffset ||
					(cachedRows[prevOffset].id == msgs[0].ID && cachedRows[len(cachedRows)-1].id == msgs[len(cachedRows)-prevOffset-1].ID)) {
					from = len(cachedRows) - prevOffset
					for i := from; i < len(msgs); i++ {
						cachedRows = append(cachedRows, transcriptRow{id: msgs[i].ID, role: msgs[i].Role})
					}
				} else {
					cachedRows = make([]transcriptRow, 0, wantLen)
					if wantHeader {
						cachedRows = append(cachedRows, transcriptRow{id: historySentinelRowID, role: "history"})
					}
					for _, m := range msgs {
						cachedRows = append(cachedRows, transcriptRow{id: m.ID, role: m.Role})
					}
				}
				lastSeq = h.TranscriptSeq
				lastHeader = wantHeader
				if from == 0 {
					display = make([]transcriptRow, 0, wantLen)
					if wantHeader {
						display = append(display, cachedRows[0])
					}
				}
				display = appendToolGroups(display, msgs, from, prevFirstMsgID)
				rowsSig.Set(display)
				if wasAtSentinel && prependedAnchorRow >= 0 && state.List != nil && state.List.Valid() {
					for i, row := range display {
						if row.id == prevFirstMsgID {
							state.List.ScrollTo(i, style.Start)
							break
						}
					}
				}
			}
			ui.Watch(revision, func(_, _ uint64) {
				syncRows(current())
			})
			state.List = ui.List(rowsSig.Get, func(row transcriptRow) uint64 { return row.id }, func(row transcriptRow, r ui.ListRow) {
				ui.Column().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentWidth), style.Gap(Space5)).Children(func() {
						if row.id == historySentinelRowID {
							conversationHistoryHeaderRow(state, current, p)
							return
						}
						index := func() transcriptRow {
							rows := rowsSig.Get()
							i := r.Index()
							if i >= 0 && i < len(rows) && rows[i].id == row.id {
								return rows[i]
							}
							return row
						}
						if row.role == "tool" {
							ui.DynamicOn(index, func(group transcriptRow) {
								if group.count > 1 {
									toolGroup(state, current, group, p)
									return
								}
								conversationMessageRow(state, current, row, func() int { return group.start }, p)
							})
							return
						}
						conversationMessageRow(state, current, row, func() int { return index().start }, p)
					})
				})
			}).FollowEnd()
			state.List.Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Padding(Space16, Space12, Space10, Space12), style.Gap(Space12))
		})
		// Between submit and the first streamed token there is nothing in
		// the transcript to show for the turn. Say so where the reply will
		// land instead of leaving silence; it disappears once a message or
		// tool call starts moving.

		ui.Show(func() bool { return thinkingPending(current()) }, func() {
			// The thinking row stands in for the reply that is coming: it
			// sits in the reading column, on the same left edge as every
			// other line of the transcript, and carries the same author
			// mark the message it precedes will carry.
			ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(Space3, Space12, Space3, Space12), style.NoShrink(true)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentWidth)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(Space3)).Children(func() {
						signalDot(p.Accent, 6)
						strongText("fx", p.InkStrong)
						ui.Box().Style(style.Width(3), style.NoShrink(true))

						ui.Text("Thinking…").Style(style.FontSize(TypeInput), style.TextColor(p.InkMuted))
					})
				})
			})
		})
		ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(Space4, Space12, Space4, Space12), style.Gap(Space4), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MaxWidth(contentWidth), style.Gap(Space4)).Children(func() {
				ui.Show(func() bool { h := current(); return h.ForkPending || h.OpenFork != nil || h.LastUsage != "" }, func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(Space3), style.Align(style.Center)).Children(func() {
						ui.Text(func() string { return current().LastUsage }).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
						ui.Show(func() bool { return current().ForkPending }, func() { ui.Text("Fork pending").Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted)) })
						ui.Show(func() bool { return current().OpenFork != nil }, func() {
							ui.Button("Open fork").Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).OnClick(func() {
								if fn := current().OpenFork; fn != nil {
									fn()
								}
							})
						})
					})
				})
				ui.Show(func() bool {
					revision()
					return len(current().Notices) > 0
				}, func() {
					ui.DynamicOn(func() string {
						revision()
						return strings.Join(current().Notices, "\x1e")
					}, func(string) {
						h := current()
						noticesOpen := bindFormValue(&state.NoticesOpen)

						ui.Button(fmt.Sprintf("Session notices (%d)", len(h.Notices))).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted), style.BorderWidth(0), style.Background(p.Window), style.Padding(Space2, Space0)).OnClick(func() { noticesOpen.Set(!noticesOpen.Peek()) })

						ui.Show(noticesOpen.Get, func() {
							ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(100)).Children(func() {

								ui.Column().Style(style.Width(style.Fill), style.Gap(Space4), style.Padding(Space5, Space6), style.Background(p.Surface)).Children(func() {
									for _, notice := range h.Notices {

										ui.Text(notice).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted)).Selectable()
									}
								})
							})
						})
					})
				})
				ui.Show(func() bool {
					revision()
					return current().Auth.NeedsSignIn()
				}, func() {
					ui.DynamicOn(func() string {
						revision()
						a := current().Auth
						return a.Help + "\x1e" + a.Auth + "\x1e" + strings.Join(a.Providers, "\x1e")
					}, func(string) {
						h := current()
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center)).Children(func() {
							AuthNoticeCard(h.Auth, h.SignIn)
						})
					})
				})
				ui.Show(func() bool {
					revision()
					return current().Problem != ""
				}, func() {
					ui.DynamicOn(func() string {
						revision()
						h := current()
						return fmt.Sprintf("%s:%v:%t:%t:%t", h.Problem, h.LoginNames, h.LoginRunning, h.RetryFailed != nil, h.RetryText != nil)
					}, func(string) {
						h := current()
						ui.Column().Style(style.Width(style.Fill), style.Padding(Space5, Space7), style.Gap(Space2), style.Radius(RadiusSheet), style.Background(p.Surface)).Children(func() {

							ui.Text("fx needs attention").Style(style.FontSize(TypeInput), style.FontWeight(500), style.TextColor(p.Danger))

							ui.Text(h.Problem).Style(style.FontSize(TypeInput), style.TextColor(p.InkMuted)).Selectable()
							for i, name := range h.LoginNames {
								ui.Button(name).Style(style.FontSize(TypeControl)).Disabled(h.LoginRunning).OnClick(func() {
									if fn := current().Login; fn != nil {
										fn(i)
									}
								})
							}
							if h.RetryFailed != nil {
								disabled := func() bool { v := current(); return v.Busy || v.ConfigChanging || !v.Ready || v.Preparing }
								ui.Row().Style(style.Width(style.Fill), style.Gap(Space3)).Children(func() {
									for _, action := range []struct {
										label string
										fn    func()
									}{{"Edit", h.EditFailed}, {"Retry", h.RetryFailed}, {"Text only", h.RetryText}, {"Provider", h.SwitchProvider}} {
										if action.fn != nil {
											ui.Button(action.label).Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(disabled).OnClick(func() {
												if !disabled() {
													action.fn()
												}
											})
										}
									}
								})
							}
						})
					})
				})
				ui.Show(func() bool {
					revision()
					return current().PausedQueued > 0
				}, func() {
					ui.DynamicOn(func() string {
						revision()
						h := current()
						return fmt.Sprintf("%d\x1e%t\x1e%t\x1e%t\x1e%t\x1e%t\x1e%t\x1e%t",
							h.PausedQueued, h.Ready, h.Busy, h.Stopping, h.ConfigChanging, h.Preparing, h.ResumeQueued != nil, h.DiscardQueued != nil)
					}, func(string) {
						h := current()
						if h.PausedQueued <= 0 {
							return
						}
						pausedQueueBanner(current, h, p)
					})
				})
				ui.Watch(func() bool {
					configRevision.Get()
					revision()
					h := current()
					if state.ConfigListOpen && len(h.Configs) == 0 {
						return true
					}
					if state.ConfigOpen != "" {
						if _, ok := findConfig(h.Configs, state.ConfigOpen); !ok {
							return true
						}
					}
					return false
				}, func(invalid, _ bool) {
					if invalid {
						closeConfig(state)
					}
				})
				ui.DynamicOn(func() string {
					configRevision.Get()
					revision()
					return configOpenKey(state)
				}, func(key string) {
					if key == "closed" {
						return
					}
					ui.Shortcut(0, ui.KeyEscape, func() {
						state.AdvancedOpen = false
						closeConfig(state)
						state.Input.Focus()
					})
					if state.AdvancedOpen {
						ui.DynamicOn(func() uint64 { return configPanelFingerprint(current(), state) }, func(uint64) {
							advancedSettings(state, current(), p)
						})
					} else if state.ConfigListOpen {
						ui.DynamicOn(func() uint64 { return configPanelFingerprint(current(), state) }, func(uint64) {
							configOverview(state, current, p)
						})
					} else if state.ConfigOpen != "" {
						configDropdown(state, current, p)
					}
				})
				// The composer is the drop target: a file dropped on the
				// message being written belongs to that message. It only
				// takes files when fx can take images — a drop that can
				// never be sent must not look like it landed.

				composer := ui.Column().Style(style.Width(style.Fill), style.Padding(Space5, Space6, Space4, Space6), style.Gap(Space3), style.Radius(RadiusBubble), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline))
				dragOver := ui.NewSignal(false)
				composer.Style(style.BorderColor(func() style.Color {
					if dragOver.Get() {
						return p.Accent
					}
					return p.Hairline
				}))
				ui.Watch(func() bool {
					h := current()
					return h.CanAttach && h.AttachFiles != nil
				}, func(enabled, _ bool) {
					if !enabled {
						composer.OnFileDrop(nil).OnFileDragOver(nil)
						dragOver.Set(false)
						return
					}
					composer.OnFileDragOver(dragOver.Set).OnFileDrop(func(paths []string) {
						h := current()
						if h.CanAttach && h.AttachFiles != nil {
							h.AttachFiles(paths)
						}
					})
				})
				composer.Children(func() {
					ui.DynamicOn(func() uint64 {
						attachRev.Get()
						revision()
						h := current()
						if !h.CanAttach || len(state.Attachments) == 0 {
							return 0
						}
						return attachmentFingerprint(state.Attachments)
					}, func(key uint64) {
						if key == 0 || !current().CanAttach {
							return
						}
						attachmentsRow(state, current(), p)
					})
					var field *ui.TextAreaElement
					mentionRevision := ui.NewSignal(uint64(0))
					mentionActive := ui.NewSignal(state.MentionActive)
					refreshMentions := func() {
						mentionActive.Set(state.MentionActive)
						mentionRevision.Update(func(version uint64) uint64 { return version + 1 })
					}
					syncMention := func(readCaret bool) {
						draft.Set(state.Draft)
						caret := state.MentionCaretAt
						state.MentionCaretPending = false
						c.Post(func() {
							if field == nil || !field.Valid() {
								return
							}
							field.SetTextSelection(caret, caret)
							if readCaret {
								followMention(state, current(), field)
							}
							refreshMentions()
						})
					}
					accept := func(file MentionFile) {
						acceptMention(state, current(), file)
						syncMention(false)
					}
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(Space4)).Children(func() {

						mono(ui.Text("❯")).Style(style.FontSize(TypeTitle), style.TextColor(p.Accent), style.Padding(Space2, Space0, Space0, Space1), style.NoShrink(true))
						// The prompt and the options under it are one strip:
						// they share a size so the composer reads as one
						// block instead of a headline over a caption.

						field = ui.TextAreaBase(draft).Placeholder("Ask fx anything about this project…").Lines(1, 5).
							OnTextKey(func(k ui.TextKey) bool {
								if mentionKey(state, current(), k, accept) {
									refreshMentions()
									return true
								}
								switch k.Key {
								case ui.KeyLeft, ui.KeyRight, ui.KeyHome, ui.KeyEnd:
									c.Post(func() {
										if field.Valid() {
											followMention(state, current(), field)
											refreshMentions()
										}
									})
								}
								if k.Key == ui.KeyEnter && k.Mods == 0 {
									dismissMention(state)
									refreshMentions()
									if send(k.Text()) {
										k.SetText("")
									}
									return true
								}
								return false
							})
						ui.Watch(draft.Get, func(value, _ string) {
							if state.Draft != value {
								state.Draft = value
								if edited := current().DraftEdited; edited != nil {
									edited()
								}
								wasOpen := state.MentionOpen
								prevQuery := state.MentionQuery
								prevActive := state.MentionActive
								followMention(state, current(), field)
								if state.MentionOpen || wasOpen || state.MentionQuery != prevQuery || state.MentionActive != prevActive {
									refreshMentions()
								}
							}
						})
						field.Label("Message fx").Style(style.MinHeight(32), style.Grow(1), style.MinWidth(0), style.Background(p.Surface), style.BorderWidth(0), style.FontSize(configLabelSize), style.Padding(Space2, Space1)).Ref(&state.Input).AutoFocus()
						// What a message can carry is shown by the controls
						// beside the field, not explained in a sentence
						// underneath it. Both buttons are absent when fx
						// cannot take that kind of content.
						ui.Show(func() bool { return current().CanMention }, func() {
							composerAttachmentButton(p, "Mention a file", "Mention a file (@)", func() { startMention(state, current()); syncMention(true) }).Children(func() {

								mono(ui.Text("@")).Style(style.FontSize(IconLarge), style.TextColor(p.InkMuted))
							})
						})
						ui.Show(func() bool {
							h := current()
							return h.CanAttach && h.PickImage != nil
						}, func() {
							composerAttachmentButton(p, "Attach image", "Attach image…", current().PickImage).
								Children(func() {

									ui.Icon(IconImage).Style(style.FontSize(IconLarge), style.TextColor(p.InkMuted))
								})
						})
					})
					type mentionPickerKey struct {
						open        bool
						canMention  bool
						loading     bool
						problem     string
						epoch       uint64
						recentEpoch uint64
						query       string
					}
					ui.DynamicOn(func() mentionPickerKey {
						mentionRevision.Get()
						if !state.MentionOpen {
							return mentionPickerKey{}
						}
						h := current()
						return mentionPickerKey{
							open:        true,
							canMention:  h.CanMention,
							loading:     h.MentionLoading,
							problem:     h.MentionProblem,
							epoch:       h.MentionEpoch,
							recentEpoch: h.MentionRecentEpoch,
							query:       state.MentionQuery,
						}
					}, func(key mentionPickerKey) {
						if !key.open {
							return
						}
						mentionPicker(state, current(), p, mentionActive, accept)
					})

					ui.DynamicOn(func() string {
						revision()
						return state.AttachError
					}, func(msg string) {
						if msg == "" {
							return
						}
						ui.Text(msg).Style(style.FontSize(TypeControl), style.TextColor(p.Warn))
					})
					// What fits on the row is measured from the widths of the
					// things that go on it — the workspace switch, each of fx's
					// options, the status and the controls — against the row's
					// own box from the frame before. Nothing on it is squeezed
					// to fit: an item that does not fit is left out, because a
					// segmented control squeezed by a few points drew "Cod"
					// for "Code" (§4.4).
					hasDraft := ui.NewMemo(func() bool {
						return strings.TrimSpace(draft.Get()) != ""
					})
					row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(composerRowGap))
					rowSize := row.Size()
					row.Children(func() {
						ui.DynamicOn(func() composerRowKey {
							h := current()
							configRevision.Get()
							return makeComposerRowKey(h, state, hasDraft.Get(), rowSize.Get().Width)
						}, func(key composerRowKey) {
							rowWidth := key.width
							h := current()
							fit := fitComposerRow(h, state, rowWidth, width)
							configStrip(state, h, p, fit.Options)
							ui.Box().Style(style.Grow(1))

							if fit.Status {
								// Shrink(0): the status is shown whole or left out
								// whole. Squeezed by a few pixels it ellipsised to
								// "Rea…", which reads as a bug, not a status.

								ui.Text(composerStatus(h, state)).Style(style.FontSize(composerStatusSize), style.TextColor(p.InkMuted), style.SingleLine(true), style.NoShrink(true))
							}
							if h.ConfigChanging && !h.Busy && h.CancelConfig != nil {
								cancelBtn := ui.Button("Cancel").Label("Cancel setting change").Tooltip("Cancel pending setting change").
									Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX), style.Radius(RadiusControl), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Background(p.Surface), style.TextColor(p.Ink), style.NoShrink(true)).
									OnClick(func() {
										if cancel := current().CancelConfig; cancel != nil {
											cancel()
										}
									})
								stateSurface(cancelBtn, p, false)
							}
							if h.Busy {
								// The stop square is drawn, not typed: a text
								// glyph sits on the baseline and never lines up
								// with the arrow beside it. Same 16pt icon in a
								// 16pt-padded circle, so the two buttons are
								// the same size and centre the same way.

								ui.Button("").Label("Stop response").Tooltip("Stop response (⌘.)").Style(style.Padding(Space4), style.Radius(RadiusPill), style.BorderWidth(0), style.Background(p.Ink), style.TextColor(p.OnInk)).Disabled(func() bool {
									h := current()
									return h.Stopping || h.Stop == nil
								}).OnClick(func() {
									if stop := current().Stop; stop != nil {
										stop()
									}
								}).
									Children(func() {

										ui.Icon(IconStop).Style(style.FontSize(IconXL), style.TextColor(p.OnInk))
									})
							}
							if !showComposerSend(h, state) {
								return
							}

							ui.Button("").Label("Send message").Tooltip(sendTooltip(h, state)).Style(style.Padding(Space4), style.Radius(RadiusPill), style.BorderWidth(0), style.Background(p.Ink), style.TextColor(p.OnInk)).
								Disabled(func() bool {
									h := current()
									return !h.Ready || h.ConfigChanging || h.Preparing || h.Busy && len(state.Attachments) > 0 ||
										!hasDraft.Get() && len(state.Attachments) == 0
								}).OnClick(func() { dismissMention(state); refreshMentions(); send(state.Draft) }).
								Children(func() {

									ui.Icon(IconArrowUp).Style(style.FontSize(IconXL), style.TextColor(p.OnInk))
								})
						})
					})
				})
				// No caption under the composer: the field, its two
				// affordances and the send arrow say what a message is.
			})
		})
	})
}

func attachmentFingerprint(attachments []Attachment) uint64 {
	if len(attachments) == 0 {
		return 0
	}
	h := fnvInit()
	for _, a := range attachments {
		h = fnvUint64(h, a.ID)
		h = fnvStr(h, a.Name)
	}
	if h == 0 {
		return 1
	}
	return h
}

type composerRowKey struct {
	busy            bool
	stopping        bool
	recovery        string
	hasThought      bool
	preparing       bool
	hasPerm         bool
	permQuestions   bool
	queued          int
	pausedQueued    int
	attachments     int
	canSteer        bool
	configChanging  bool
	hasCancelConfig bool
	problem         string
	ready           bool
	hasSwitchWS     bool
	hasDraft        bool
	configOpen      string
	configsHash     uint64
	width           float32
}

func makeComposerRowKey(h ConversationHost, state *ConversationState, hasDraft bool, width float32) composerRowKey {
	return composerRowKey{
		busy:            h.Busy,
		stopping:        h.Stopping,
		recovery:        h.Recovery,
		hasThought:      h.Thought != "",
		preparing:       h.Preparing,
		hasPerm:         h.Permission != nil,
		permQuestions:   h.Permission != nil && len(h.Permission.Questions) > 0,
		queued:          h.Queued,
		pausedQueued:    h.PausedQueued,
		attachments:     len(state.Attachments),
		canSteer:        h.CanSteer,
		configChanging:  h.ConfigChanging,
		hasCancelConfig: h.CancelConfig != nil,
		problem:         h.Problem,
		ready:           h.Ready,
		hasSwitchWS:     h.SwitchWorkspace != nil,
		hasDraft:        hasDraft,
		configOpen:      state.ConfigOpen,
		configsHash:     composerConfigsFingerprint(h.Configs),
		width:           width,
	}
}

func composerConfigsFingerprint(configs []ConfigOption) uint64 {
	h := fnvInit()
	for _, o := range configs {
		if o.Category == "mode" || o.ID == "mode" {
			continue
		}
		h = fnvStr(h, o.ID)
		h = fnvStr(h, o.Name)
		h = fnvStr(h, o.CurrentValue)
		h = fnvStr(h, choiceLabel(o, o.CurrentValue))
	}
	if mode, ok := ModeConfig(configs); ok {
		h = fnvByte(h, 0xff)
		h = fnvStr(h, mode.ID)
		h = fnvStr(h, permissionButtonLabel(mode))
		h = fnvInt(h, len(mode.Options))
	}
	return h
}

// composerRowDynamicKey fingerprints only what the composer's control row
// renders. Pure transcript publishes leave it unchanged.
func composerRowDynamicKey(h ConversationHost, state *ConversationState) string {
	return composerRowDynamicKeyWithDraft(h, state, strings.TrimSpace(state.Draft) != "")
}

func composerRowDynamicKeyWithDraft(h ConversationHost, state *ConversationState, hasDraft bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "busy=%t\x1estop=%t\x1erec=%s\x1ethought=%t\x1eprep=%t\x1eperm=%t\x1eq=%d\x1epq=%d\x1eatt=%d\x1esteer=%t\x1ecfgchg=%t\x1eprob=%s\x1eready=%t\x1esw=%t\x1edraft=%t\x1ecfg=%s\x1e",
		h.Busy, h.Stopping, h.Recovery, h.Thought != "", h.Preparing, h.Permission != nil, h.Queued, h.PausedQueued,
		len(state.Attachments), h.CanSteer, h.ConfigChanging, h.Problem, h.Ready, h.SwitchWorkspace != nil,
		hasDraft, state.ConfigOpen)
	for _, o := range selectableConfigs(h.Configs) {
		fmt.Fprintf(&b, "%s\x1e%s\x1e%s\x1f", o.ID, configButtonLabel(o), o.CurrentValue)
	}
	if mode, ok := ModeConfig(h.Configs); ok {
		fmt.Fprintf(&b, "mode=%s\x1e%s\x1e%d\x1f", mode.ID, permissionButtonLabel(mode), len(mode.Options))
	}
	return b.String()
}

func composerAttachmentButton(p Palette, label, tip string, click func()) ui.Element {

	button := ui.ButtonBase().Label(label).Tooltip(tip).OnClick(click).
		Style(style.Width(workspaceButtonWidth), style.Height(workspaceButtonWidth), style.NoShrink(true), style.Padding(Space0), style.Radius(controlRadius), style.Align(style.Center), style.Justify(style.Center), style.BorderWidth(0), style.Background(p.Surface))

	return stateSurface(button, p, false)
}

func showComposerSend(h ConversationHost, state *ConversationState) bool {
	return !h.Busy || h.Thought == "" && h.Ready && !h.ConfigChanging && !h.Preparing && !h.Stopping && len(state.Attachments) == 0 && strings.TrimSpace(state.Draft) != ""
}

// The composer row's gutter, and the size of the two round controls that end
// it: the arrow button wraps a 16pt icon with 8pt on each side, and the stop
// button asks for the same box. Named because the row decides from them
// whether the status fits.
const (
	composerRowGap     = 8
	composerControl    = 32
	composerStatusSize = 11
)

// composerStatusMinPane is the pane width the composer treated as room for a
// status while it had nothing to measure with. It decides the first frame only.
const composerStatusMinPane = 760

// composerFit is what the composer's row shows beside its controls: whether
// the status is drawn, and how many of fx's options are.
type composerFit struct {
	Status  bool
	Options int
}

// fitComposerRow decides the composer's row from the room it has. What the row
// never gives up is the workspace switch, followed by the status: a status that came and went
// as the window was dragged narrower would flicker, so whether one shows is
// decided against the row's floor rather than against whatever fx's options
// take this frame (TestConversationStatusIsShownWholeOrNotAtAll pins this).
// fx's options then fill what is left, whole and in fx's order, so the strip
// is a prefix of what fx published and an option that does not fit whole is
// left out rather than shown squeezed. Nothing here is ever shrunk to fit: a
// segmented control squeezed by a few points drew "Cod" for "Code".
//
// room is the row's own box from the frame before; 0 means nothing has been
// measured yet, and the pane stands in for that one frame.
func fitComposerRow(h ConversationHost, state *ConversationState, room, pane float32) composerFit {
	labels := configStripLabels(h.Configs)
	status := composerStatus(h, state)
	fit := composerFit{Options: len(labels)}
	if room <= 0 {
		fit.Status = status != "" && pane >= composerStatusMinPane
		return fit
	}
	entry := float32(0)
	if h.SwitchWorkspace != nil {
		entry = workspaceButtonWidth
	}
	if mode, ok := ModeConfig(h.Configs); ok {
		if entry > 0 {
			entry += configStripGap
		}
		entry += configButtonWidth(permissionButtonLabel(mode))
	}
	statusWidth := float32(0)
	if status != "" {

		statusWidth = ui.ShapeText(status, style.Of(style.Font(MonoFont), style.FontSize(composerStatusSize)), 0).Width
	}
	// base is the room the row keeps beside the strip: one gutter between each
	// of its children, plus the controls that end it. The status leaving takes
	// its gutter with it.
	base := func(withStatus bool) float32 {
		gaps := 2
		if withStatus {
			gaps = 3
		}
		b := float32(gaps)*composerRowGap + composerControl
		if h.Busy && showComposerSend(h, state) {
			b += composerControl + composerRowGap
		}
		return b
	}
	fit.Status = statusWidth > 0 && entry+statusWidth+base(true) <= room
	// What the row has spent so far: the status is part of it, so the options
	// below only ever take room the status did not need (§4.8.2).
	used := entry
	if fit.Status {
		used += statusWidth
	}
	avail := room - base(fit.Status)
	for i, label := range labels {
		w := configButtonWidth(label)
		// The gutter between items belongs to the item that follows one.
		if used > 0 {
			w += configStripGap
		}
		if used+w > avail {
			fit.Options = i
			break
		}
		used += w
	}
	return fit
}

// composerStatus says what the session is doing, beside the control that acts
// on it: the one thing the composer cannot otherwise show. A disabled arrow
// with no explanation reads as a broken app (§4.4).
func composerStatus(h ConversationHost, state *ConversationState) string {
	switch {
	case h.Stopping:
		return "Stopping…"
	case h.Recovery != "":
		return h.Recovery
	case h.Busy && h.Thought != "":
		return "Thinking…"
	case h.Preparing:
		return "Preparing… · reading mentioned files"
	case h.Permission != nil && len(h.Permission.Questions) > 0:
		return "Waiting for answers"
	case h.Permission != nil:
		return "Waiting for approval"
	case h.Busy && h.Queued == 1:
		return "Working… · next message queued"
	case h.Busy && h.Queued > 1:
		return fmt.Sprintf("Working… · %d messages queued", h.Queued)
	case h.Busy && len(state.Attachments) > 0:
		return "Working… · images wait for the next turn"
	case h.Busy && h.CanSteer:
		return "Working… · ↵ steers this turn"
	case h.Busy:
		return "Working… · ↵ queues the next message"
	case h.ConfigChanging:
		return "Changing setting…"
	case h.Problem != "" && !h.Ready:
		return "Connection unavailable"
	case h.PausedQueued == 1:
		return "1 queued message paused"
	case h.PausedQueued > 1:
		return fmt.Sprintf("%d queued messages paused", h.PausedQueued)
	case h.Ready:
		return "Ready"
	}
	return "Connecting to fx…"
}

// startMention writes the @ the picker follows. The picker is derived from
// the text under the caret, so a button opens it by producing the same
// character a user would type, rather than setting a second, competing flag.
func startMention(state *ConversationState, h ConversationHost) {
	state.MentionClosed = ""
	if state.Draft != "" && !strings.HasSuffix(state.Draft, " ") {
		state.Draft += " "
	}
	state.Draft += "@"
	if h.DraftEdited != nil {
		h.DraftEdited()
	}
	state.MentionCaretAt = len([]rune(state.Draft))
	state.MentionCaretPending = true
	state.Input.Focus()
}

// sendTooltip explains why the arrow may be disabled: a session mid-turn
// cannot take the attached images, and that is worth saying before the click.
func sendTooltip(h ConversationHost, state *ConversationState) string {
	if h.Busy && len(state.Attachments) > 0 {
		return "Images are sent with the next message; wait for this turn to end"
	}
	return "Send message (Enter)"
}

// maxDiffRenderLines bounds how many diff lines one tool row draws. A
// 10k-line diff is data the app can hold but not a view the user can read;
// past the cap the row says how much it left out.
const maxDiffRenderLines = 400

// maxToolOutputLines bounds the raw payload an expanded tool call shows. The
// payload can be a whole session's JSON; the transcript keeps the part a
// person can scan and says how much it left out.
const maxToolOutputLines = 120

// toolStateLabel is the state a tool call ended in, for assistive
// technology: the row's own dot and duration carry it visually.
func toolStateLabel(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	case "pending":
		return "queued"
	case "cancelled":
		return "cancelled"
	default:
		return "working"
	}
}

// toolDuration is how long a tool call took. The app times the call as it
// arrives, so the transcript can say what the call cost.
func toolDuration(m ChatMessage) (time.Duration, bool) {
	if m.Shell != nil && m.Shell.DurationMS > 0 && m.Shell.DurationMS <= (1<<63-1)/int64(time.Millisecond) {
		return time.Duration(m.Shell.DurationMS) * time.Millisecond, true
	}
	if m.Started.IsZero() || m.Ended.IsZero() || !m.Ended.After(m.Started) {
		return 0, false
	}
	return m.Ended.Sub(m.Started), true
}

// formatDuration reads as a measurement, the way the design's audit log
// does: milliseconds for the quick calls, seconds for the slow ones.
func formatDuration(d time.Duration) string {
	switch {
	case d > 0 && d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return itoa(int(d.Milliseconds())) + "ms"
	case d < time.Minute:
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
	default:
		return d.Round(time.Second).String()
	}
}

// toolPayload caps a tool call's output and reports what it left out.
func toolPayload(text string, limit int) (string, int) {
	trimmed := strings.TrimRight(text, "\n")
	if limit <= 0 {
		if trimmed == "" {
			return "", 1
		}
		return "", strings.Count(trimmed, "\n") + 1
	}
	pos := 0
	for seen := 0; seen < limit; seen++ {
		nl := strings.IndexByte(trimmed[pos:], '\n')
		if nl < 0 {
			return text, 0
		}
		if seen == limit-1 {
			cut := pos + nl
			return trimmed[:cut], strings.Count(trimmed[cut+1:], "\n") + 1
		}
		pos += nl + 1
	}
	return text, 0
}

// toolOutput is the payload behind an expanded tool call: one framed
// component under the bar that opens it, so the call reads as one block
// instead of a log dump spilled across the page. A JSON payload is data with
// structure and takes the data grid; anything else stays verbatim.
func toolOutput(state *ConversationState, m ChatMessage, p Palette) {
	if m.Shell != nil {
		shellOutput(m, p)
		return
	}
	text := m.Text
	if text == "" {
		text = "No additional output."
	}

	ui.Column().Style(style.Width(style.Fill), style.Radius(RadiusChip), style.Background(p.Sunken), style.BorderWidth(1), style.BorderColor(p.Hairline)).Children(func() {

		if lines, omitted, ok := payloadLines(state, m); ok {
			ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(260)).Children(func() {
				jsonText(lines, p).Style(style.Width(style.Fill), style.Padding(Space5, Space5))
			})
			if omitted > 0 {
				payloadFooter(omitted, p)
			}
			return
		}
		textPayload(text, p)
	})
}

// textPayload is a tool payload that stays verbatim: a framed block capped at
// the transcript's line budget, with a hairline foot saying what it left out.
func textPayload(text string, p Palette) {
	payload, omitted := toolPayload(text, maxToolOutputLines)
	ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(260)).Children(func() {

		ui.Text(payload).Style(style.Font(MonoFont), style.FontSize(jsonSize), style.TextColor(p.InkMuted), style.Width(style.Fill), style.Padding(Space5, Space5)).Selectable()
	})
	if omitted > 0 {
		payloadFooter(omitted, p)
	}
}

// payloadFooter reports a payload's cut, below a hairline so the note does not
// run into the last line it kept.
func payloadFooter(omitted int, p Palette) {
	hairlineH(p)

	mono(ui.Text("… "+itoa(omitted)+" more lines")).Style(style.FontSize(TypeLabel), style.TextColor(p.InkFaint), style.Padding(Space3, Space5, Space4, Space5))
}

// shellOutput is the expanded payload of a shell call. fx's ACP result is a
// 200-byte preview of its own envelope — session, capture mode, handles — cut
// before the command's output. The envelope is bookkeeping, not a payload, so
// the block shows the call itself: the command that ran, and the output when
// the envelope was complete enough to carry one. Only a result that lost
// something gets a note, under a hairline, so a routine call stays quiet.
func shellOutput(m ChatMessage, p Palette) {

	ui.Column().Style(style.Width(style.Fill), style.Radius(RadiusChip), style.Background(p.Sunken), style.BorderWidth(1), style.BorderColor(p.Hairline)).Children(func() {
		if m.Command != "" {
			ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(200)).Children(func() {
				ui.RichText(func() {
					ui.Text("$ ").Style(style.TextColor(p.InkMuted))
					ui.Text(m.Command).Style(style.TextColor(p.Ink))
				}).Style(style.Font(MonoFont), style.FontSize(jsonSize), style.Width(style.Fill), style.Padding(Space5, Space5)).Selectable()
			})
		}
		if m.Text != "" {
			if m.Command != "" {
				hairlineH(p)
			}
			textPayload(m.Text, p)
		}
		if m.Command == "" && m.Text == "" {

			ui.Text("No additional output.").Style(style.Font(MonoFont), style.FontSize(jsonSize), style.TextColor(p.InkMuted), style.Width(style.Fill), style.Padding(Space5, Space5))
		}

		if notes := shellNotes(m.Shell, p); len(notes) > 0 {
			hairlineH(p)
			ui.Row().Style(style.Align(style.Center), style.Gap(Space3), style.Padding(Space3, Space5, Space4, Space5)).Children(func() {
				for i, note := range notes {
					if i > 0 {

						mono(ui.Text("·")).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
					}

					mono(ui.Text(note.text)).Style(style.FontSize(TypeLabel), style.TextColor(note.col))
				}
			})
		}
	})
}

type shellNote struct {
	text string
	col  style.Color
}

// shellNotes is the shell block's footer vocabulary: only facts that change
// what the result means. fx's capture mode, persistence and handles are
// plumbing and stay out of the transcript.
func shellNotes(r *ShellResult, p Palette) []shellNote {
	if r == nil {
		return nil
	}
	var notes []shellNote
	if r.Truncated {
		notes = append(notes, shellNote{"output truncated", p.Warn})
	}
	if r.Incomplete {
		notes = append(notes, shellNote{"output incomplete", p.Warn})
	}
	if r.TimedOut {
		notes = append(notes, shellNote{"timed out", p.Warn})
	}
	if r.Indeterminate {
		notes = append(notes, shellNote{"termination unknown", p.Danger})
	}
	if r.Signal != "" {
		notes = append(notes, shellNote{"signal " + r.Signal, p.Danger})
	}
	return notes
}

// diffBlock renders one changed file as classified lines. It shows by
// default — a change is what the user came to see — and the header folds it
// away (§4.2).
func diffBlock(state *ConversationState, m ChatMessage, p Palette) {
	d := m.Diff
	added, removed, exact := diffCounts(d)
	folded := ui.NewSignal(state.DiffFolded[m.ID])

	ui.Column().Style(style.Width(style.Fill), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline)).Children(func() {
		ui.ButtonBase().Label(diffLabel(d, added, removed)).Style(style.Width(style.Fill), style.Padding(Space3, panelPad)).
			OnClick(func() {
				if state.DiffFolded == nil {
					state.DiffFolded = map[uint64]bool{}
				}
				state.DiffFolded[m.ID] = !folded.Peek()
				folded.Set(state.DiffFolded[m.ID])
			}).Children(func() {

			ui.Icon(IconChevron).Style(style.FontSize(IconCompact), style.TextColor(p.InkMuted))

			ui.Text(d.Path).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(p.InkStrong), style.SingleLine(true))
			ui.Box().Style(style.Grow(1))
			// The counts are readouts and the hint is an action: squashed
			// together they read as one token ("+1-1Hide"), so they keep the
			// row's own gutter between them. The minus is the app's own
			// (U+2212, as the rail and the review drawer draw it).
			ui.Row().Style(style.Gap(Space3), style.Align(style.Center)).Children(func() {

				if !exact {
					// No exact count exists, so the header says what it is
					// instead of showing a number the reader would trust.

					ui.Text("preview").Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.NoShrink(true))
				} else {

					ui.Text("+"+itoa(added)).Style(style.FontSize(TypeLabel), style.TextColor(p.OK), style.NoShrink(true))

					ui.Text("−"+itoa(removed)).Style(style.FontSize(TypeLabel), style.TextColor(p.Danger), style.NoShrink(true))
					if d.Truncated {

						ui.Text("partial").Style(style.FontSize(TypeLabel), style.TextColor(p.Warn), style.NoShrink(true))
					}
				}

				ui.Text(func() string { return diffFoldHint(folded.Get()) }).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.NoShrink(true))
			})
		})
		ui.Show(func() bool { return !folded.Get() }, func() {
			diffLinesList(d.Lines, p, maxDiffRenderLines, d.ComparisonSkipped, false, 320)
		})
	})
}

// diffCounts counts classified lines only when the two sides were actually
// compared. A skipped comparison yields a preview of one side, and counting
// that as additions would present a guess as an exact figure.
func diffCounts(d *DiffInfo) (added, removed int, exact bool) {
	if d.ComparisonSkipped {
		return 0, 0, false
	}
	for _, line := range d.Lines {
		switch line.Kind {
		case DiffAdd:
			added++
		case DiffDel:
			removed++
		}
	}
	return added, removed, true
}

// diffLabel is the header's accessible/clickable name. It carries the same
// completeness fact the header row draws.
func diffLabel(d *DiffInfo, added, removed int) string {
	switch {
	case d.ComparisonSkipped:
		return d.Path + " preview"
	case d.Truncated:
		return fmt.Sprintf("%s +%d −%d partial", d.Path, added, removed)
	default:
		return fmt.Sprintf("%s +%d −%d", d.Path, added, removed)
	}
}

// diffLines draws classified diff lines, at most max of them (max <= 0 means
// no cap), and says how many it left out. The timeline and the review drawer
// both show diffs, so the rules live in one place: one mark column, a
// monospace body, and an empty line that still gets a body so the diff keeps
// its spacing instead of collapsing. preview means the lines were not
// classified against the other side, so they keep the neutral mark.
type indexedDiffLine struct {
	idx  int
	line DiffLine
}

func renderDiffLine(line DiffLine, p Palette, preview bool) {
	kind := line.Kind
	if preview {
		kind = DiffContext
	}
	mark, col := " ", p.InkMuted
	switch kind {
	case DiffAdd:
		mark, col = "+", p.OK
	case DiffDel:
		mark, col = "-", p.Danger
	}
	row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(Space3), style.Padding(Space0, panelPad))
	switch kind {
	case DiffAdd:
		row.Style(style.Background(p.OK.Alpha(0.09)))
	case DiffDel:
		row.Style(style.Background(p.Danger.Alpha(0.10)))
	}
	row.Children(func() {
		ui.Text(mark).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(col), style.NoShrink(true))
		if line.Text == "" {
			ui.Text(" ").Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(col), style.Width(style.Fill))
			return
		}
		ui.Text(line.Text).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(col), style.Width(style.Fill))
	})
}

// diffLinesList renders classified diff lines inside a virtualized ui.List so
// multi-hundred-line diffs only build widgets for visible rows.
func diffLinesList(lines []DiffLine, p Palette, max int, preview, grow bool, maxH float32) {
	shown := len(lines)
	if max > 0 && shown > max {
		shown = max
	}
	if shown > 0 {
		items := make([]indexedDiffLine, shown)
		for i := 0; i < shown; i++ {
			items[i] = indexedDiffLine{idx: i, line: lines[i]}
		}
		list := ui.List(func() []indexedDiffLine { return items }, func(it indexedDiffLine) int { return it.idx }, func(it indexedDiffLine, _ ui.ListRow) {
			renderDiffLine(it.line, p, preview)
		}).Label("Diff lines")
		if grow {
			list.Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Padding(Space0, Space0, Space3, Space0))
		} else {
			list.Style(style.Width(style.Fill), style.MaxHeight(maxH), style.Padding(Space0, Space0, Space3, Space0))
		}
	}
	if omitted := len(lines) - shown; omitted > 0 {
		ui.Textf("… %d more lines", omitted).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Padding(Space2, panelPad), style.NoShrink(true))
	}
}

func diffLines(lines []DiffLine, p Palette, max int, preview bool) {
	shown := 0
	for _, line := range lines {
		if max > 0 && shown >= max {
			break
		}
		shown++
		renderDiffLine(line, p, preview)
	}
	if omitted := len(lines) - shown; omitted > 0 {
		ui.Textf("… %d more lines", omitted).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Padding(Space2, panelPad))
	}
}

func diffFoldHint(folded bool) string {
	if folded {
		return "Show"
	}
	return "Hide"
}

// permissionCard is the sticky approval block: what fx wants to do, the
// affected surface, and the scope buttons (once / session / deny).
func permissionCard(host func() ConversationHost, p Palette, permission *ChatPermission) {

	ui.Column().Style(style.Width(style.Fill), style.Padding(Space6, Space7), style.Gap(Space4), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Warn)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(Space3)).Children(func() {
			signalDot(p.Warn, 6)

			mono(ui.Text("Approval required")).Style(style.FontSize(TypeLabel), style.FontWeight(600), style.LetterSpacing(0.4), style.TextColor(p.Warn))
		})

		ui.Text(permission.Title).Style(style.FontSize(TypeTitle), style.TextColor(p.Ink))

		if permission.Detail != "" {
			ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(100)).Children(func() {
				// The detail is fx's raw input for the call: usually JSON.
				// It reads as the same data grid the transcript uses, so an
				// approval and the tool row it belongs to speak one language.
				if lines, _, ok := formatJSONCapped(permission.Detail, 40); ok {
					jsonText(lines, p).Style(style.Width(style.Fill))
					return
				}

				ui.Text(permission.Detail).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted)).Selectable()
			})
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(Space4)).Children(func() {

			for _, option := range permission.Options {
				option := option
				ui.Button(option.Name).Style(style.FontSize(TypeControl), style.Padding(Space3, Space5)).Disabled(func() bool {
					return host().Stopping
				}).OnClick(func() {
					if fn := host().ChoosePermission; fn != nil {
						fn(permission.ID, option.ID)
					}
				})
			}
		})
	})
}

func pausedQueueBanner(host func() ConversationHost, h ConversationHost, p Palette) {
	label := "1 queued message paused (not sent)"
	if h.PausedQueued > 1 {
		label = fmt.Sprintf("%d queued messages paused (not sent)", h.PausedQueued)
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, Space6), style.Gap(Space4), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Warn), style.Align(style.Center)).Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(Space3)).Children(func() {
			signalDot(p.Warn, 6)
			ui.Text(label).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0))
		})
		ui.Row().Style(style.Gap(Space3), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Button("Send queued").Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX), style.Radius(RadiusControl), style.NoShrink(true)).Disabled(func() bool {
				h := host()
				return !h.Ready || h.Busy || h.Stopping || h.ConfigChanging || h.Preparing || h.ResumeQueued == nil
			}).OnClick(func() {
				h := host()
				if !h.Ready || h.Busy || h.Stopping || h.ConfigChanging || h.Preparing || h.ResumeQueued == nil {
					return
				}
				h.ResumeQueued()
			})
			ui.Button("Discard").Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX), style.Radius(RadiusControl), style.NoShrink(true)).Disabled(func() bool {
				h := host()
				return h.PausedQueued <= 0 || h.DiscardQueued == nil
			}).OnClick(func() {
				h := host()
				if h.PausedQueued <= 0 || h.DiscardQueued == nil {
					return
				}
				h.DiscardQueued()
			})
		})
	})
}

func userMessageStatus(status string, p Palette) (string, style.Color) {
	switch status {
	case "queued":
		return "Queued", p.InkMuted
	case "paused":
		return "Not sent · paused", p.Warn
	case "discarded":
		return "Not sent · discarded", p.InkFaint
	case "failed":
		return "Not sent · failed", p.Danger
	default:
		return "", p.InkMuted
	}
}

// thinkingPending reports whether the "Thinking…" row belongs in the flow:
// the turn is running, and the latest transcript entry is not already an
// in-flight reply or tool call that shows its own progress.
func thinkingPending(h ConversationHost) bool {
	if !h.Busy || h.Permission != nil {
		return false
	}
	if n := len(h.Messages); n > 0 {
		last := h.Messages[n-1]
		if (last.Role == "assistant" || last.Role == "tool") && !last.Done {
			return false
		}
	}
	return true
}

func findChatMessage(msgs []ChatMessage, id uint64, hint int) (ChatMessage, bool) {
	if hint >= 0 && hint < len(msgs) && msgs[hint].ID == id {
		return msgs[hint], true
	}
	if hint-1 >= 0 && hint-1 < len(msgs) && msgs[hint-1].ID == id {
		return msgs[hint-1], true
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ID == id {
			return msgs[i], true
		}
	}
	return ChatMessage{}, false
}

func showHistoryHeader(h ConversationHost) bool {
	return h.HasOlderHistory || h.HistoryLoading || h.HistoryDamaged || h.HistoryProblem != ""
}

type historyHeaderKey struct {
	hasOlder  bool
	loading   bool
	damaged   bool
	problem   string
	cursorKey string
}

func conversationHistoryHeaderRow(state *ConversationState, current func() ConversationHost, p Palette) {
	c := ui.Current()
	// Mounting the sentinel signals a scroll to the top. A changed cursor
	// while that same row is still mounted is not another scroll.
	initial := current()
	key := initial.HistoryCursorKey
	if key != "" && initial.HasOlderHistory && !initial.HistoryLoading && initial.HistoryProblem == "" && len(initial.Messages) > 0 {
		stop := c.After(0, func() {
			latest := current()
			if !latest.HasOlderHistory || latest.HistoryCursorKey != key || latest.HistoryLoading || latest.HistoryProblem != "" || latest.LoadOlderHistory == nil || state.historyAutoLoadedCursor == key || state.List == nil || !state.List.Valid() || state.List.AtEnd() {
				return
			}
			first, _ := state.List.Visible()
			if first == 0 && latest.LoadOlderHistory() {
				state.historyAutoLoadedCursor = key
			}
		})
		ui.OnCleanup(stop)
	}
	ui.DynamicOn(func() historyHeaderKey {
		h := current()
		return historyHeaderKey{
			hasOlder:  h.HasOlderHistory,
			loading:   h.HistoryLoading,
			damaged:   h.HistoryDamaged,
			problem:   h.HistoryProblem,
			cursorKey: h.HistoryCursorKey,
		}
	}, func(k historyHeaderKey) {
		h := current()
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Align(style.Center), style.Gap(Space4), style.Padding(Space3, Space0)).Children(func() {
			switch {
			case k.loading:
				mono(ui.Text("Loading earlier messages…")).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
			case k.damaged:
				ui.Text("Earlier history unavailable").Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
			case k.problem != "":
				ui.Text("Could not load earlier messages.").Style(style.FontSize(TypeLabel), style.TextColor(p.Warn))
				retryBtn := ui.Button("Retry").Label("Retry loading earlier messages").
					Style(style.FontSize(TypeLabel), style.Padding(Space2, Space5), style.Radius(RadiusControl), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Background(p.Surface), style.TextColor(p.Ink)).
					Disabled(h.LoadOlderHistory == nil).
					OnClick(func() {
						if load := current().LoadOlderHistory; load != nil {
							load()
						}
					})
				stateSurface(retryBtn, p, false)
			case k.hasOlder:
				loadBtn := ui.Button("Load earlier messages").Label("Load earlier messages").
					Style(style.FontSize(TypeLabel), style.Padding(Space2, Space5), style.Radius(RadiusControl), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Background(p.Surface), style.TextColor(p.InkMuted)).
					Disabled(h.LoadOlderHistory == nil).
					OnClick(func() {
						if load := current().LoadOlderHistory; load != nil {
							load()
						}
					})
				stateSurface(loadBtn, p, false)
			}
		})
	})
}

func chatMessageRowKey(m ChatMessage) string {
	switch m.Role {
	case "notice":
		return m.Text
	case "user":
		if len(m.Images) == 0 && m.Status == "" {
			return m.Text
		}
		var b strings.Builder
		b.WriteString(m.Text)
		if m.Status != "" {
			b.WriteByte('\x1e')
			b.WriteString(m.Status)
		}
		for _, img := range m.Images {
			b.WriteByte('\x1e')
			b.WriteString(img)
		}
		return b.String()
	default:
		var b strings.Builder
		fmt.Fprintf(&b, "%s\x1e%s\x1e%s\x1e%s\x1e%t\x1e%d\x1e%d",
			m.Title, m.Status, m.Text, m.Command, m.Done, m.Started.UnixNano(), m.Ended.UnixNano())
		if m.Diff != nil {
			fmt.Fprintf(&b, "\x1ediff=%s:%d:%t:%t", m.Diff.Path, len(m.Diff.Lines), m.Diff.Truncated, m.Diff.ComparisonSkipped)
		}
		if m.Shell != nil {
			fmt.Fprintf(&b, "\x1eshell=%t:%t:%t:%t:%d:%s",
				m.Shell.Truncated, m.Shell.Incomplete, m.Shell.Indeterminate, m.Shell.TimedOut, m.Shell.DurationMS, m.Shell.Signal)
		}
		return b.String()
	}
}

type messageRowVersionKey struct {
	version  uint64
	fallback string
}

func conversationMessageRow(state *ConversationState, current func() ConversationHost, row transcriptRow, hint func() int, p Palette) {
	if row.role == "user" || row.role == "tool" || row.role == "notice" {
		ui.DynamicOn(func() messageRowVersionKey {
			m, ok := findChatMessage(current().Messages, row.id, hint())
			if !ok {
				return messageRowVersionKey{}
			}
			if m.Version != 0 {
				return messageRowVersionKey{version: m.Version}
			}
			return messageRowVersionKey{fallback: chatMessageRowKey(m)}
		}, func(messageRowVersionKey) {
			if m, ok := findChatMessage(current().Messages, row.id, hint()); ok {
				conversationMessage(state, m, p)
			}
		})
		return
	}
	c := ui.Current()
	text := ui.NewMemo(func() string {
		if m, ok := findChatMessage(current().Messages, row.id, hint()); ok {
			return m.Text
		}
		return ""
	})
	done := ui.NewMemo(func() bool {
		if m, ok := findChatMessage(current().Messages, row.id, hint()); ok {
			return m.Done
		}
		return true
	})
	ui.Row().Style(style.Align(style.Center), style.Gap(Space3)).Children(func() {
		signalDot(p.Accent, 6)
		strongText("fx", p.InkStrong)
	})
	markdown.Stream(text.Get, done.Get, &state.Markdown).Style(style.Width(style.Fill))
	ui.Show(func() bool { return done.Get() && text.Get() != "" }, func() {
		copied := ui.NewSignal(false)
		label := func() string {
			if copied.Get() {
				return "Copied"
			}
			return "Copy response"
		}
		ui.Row().Style(style.Width(style.Fill)).Children(func() {
			cancel := func() {}
			ui.OnCleanup(func() { cancel() })
			ui.Button(label).Label(label).Style(style.FontSize(TypeLabel), style.BorderWidth(0), style.Background(p.Window), style.TextColor(p.InkMuted), style.Padding(Space2, Space0)).OnClick(func() {
				c.Clipboard().SetText(text.Peek())
				copied.Set(true)
				cancel()
				cancel = c.After(copyFeedbackDuration, func() { copied.Set(false) })
			})
		})
	})
}

func conversationMessage(state *ConversationState, m ChatMessage, p Palette) {
	c := ui.Current()
	switch m.Role {
	case "user":
		ui.Column().Style(style.Width(style.Fill), style.Align(style.End), style.Gap(Space3)).Children(func() {
			// What was sent with the words, so a message written to go with a
			// screenshot still reads as that message weeks later.
			for _, name := range m.Images {

				ui.Row().Style(style.MaxWidth(600), style.Padding(Space3, Space6), style.Radius(RadiusPill), style.Background(p.SurfaceHi), style.Align(style.Center), style.Gap(Space3)).Children(func() {

					ui.Icon(IconImage).Style(style.FontSize(IconSmall), style.TextColor(p.InkMuted))

					ui.Text(name).Style(style.FontSize(TypeInput), style.TextColor(p.InkMuted), style.SingleLine(true))
				})
			}

			ui.Text(m.Text).Selectable().Style(style.FontSize(ContentBody), style.TextColor(p.Ink), style.MaxWidth(600), style.Padding(Space5, Space7), style.Radius(RadiusBubble), style.Background(p.SurfaceHi))
			if statusText, statusCol := userMessageStatus(m.Status, p); statusText != "" {
				mono(ui.Text(statusText)).Style(style.FontSize(TypeBadge), style.TextColor(statusCol))
			}
		})
	case "tool":
		expanded := ui.NewSignal(state.Expanded[m.ID])
		label := m.Title
		if label == "" {
			label = "Tool activity"
		}
		// The right-hand slot is the state and the scale, not a word that
		// contradicts the title: a row that reads "Running … Completed"
		// tells the reader nothing. A dot says how the call ended, and the
		// duration says what it cost — the design's audit log.
		stateCol := p.InkMuted
		stateText := ""
		switch m.Status {
		case "completed":
			stateCol = p.OK
		case "failed":
			stateText = "failed"
			stateCol = p.Danger
		case "pending":
			stateCol = p.InkFaint
			stateText = "queued"
		default:
			// A call still in flight is the one state the reader has to
			// notice: it gets the attention tone, not the muted one.
			stateCol = p.Warn
			stateText = "working"
		}
		if m.Status == "completed" || m.Status == "failed" {
			if d, ok := toolDuration(m); ok {
				if m.Status == "failed" {
					// A failure has to say so in words: a red dot alone
					// leaves the reader guessing what the red meant.
					stateText = "failed · " + formatDuration(d)
				} else {
					stateText = formatDuration(d)
				}
			}
		}
		ui.Column().Style(style.Width(style.Fill), style.Gap(Space3)).Children(func() {

			ui.ButtonBase().Label(fmt.Sprintf("%s — %s", label, toolStateLabel(m.Status))).Style(style.Width(style.Fill), style.Padding(Space3, Space5), style.Gap(Space4), style.Radius(RadiusChip), style.Background(p.Sunken), style.BorderWidth(1), style.BorderColor(p.Hairline)).OnClick(func() {
				if state.Expanded == nil {
					state.Expanded = map[uint64]bool{}
				}
				state.Expanded[m.ID] = !expanded.Peek()
				expanded.Set(state.Expanded[m.ID])
			}).Children(func() {
				// The chevron is the disclosure: it has to say which way the
				// payload is folded.

				ui.Icon(IconChevron).Style(style.FontSize(IconCompact), style.TextColor(p.InkFaint), style.Rotate(func() float32 {
					if expanded.Get() {
						return 90
					}
					return 0
				}))

				mono(ui.Text("❯")).Style(style.FontSize(TypeLabel), style.TextColor(p.Accent))

				ui.Text(label).Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.SingleLine(true))
				ui.Box().Style(style.Grow(1))
				signalDot(stateCol, 5)
				if stateText != "" {

					mono(ui.Text(stateText)).Style(style.FontSize(TypeBadge), style.TextColor(stateCol))
				}
				if m.Diff != nil {
					add, del, exact := diffCounts(m.Diff)
					summary := "preview"
					if exact {
						summary = "+" + itoa(add) + " −" + itoa(del)
						if m.Diff.Truncated {
							summary += " partial"
						}
					}

					mono(ui.Text(summary)).Style(style.FontSize(TypeBadge), style.TextColor(p.InkFaint))
				}
			})
			// The diff is the exception to "tool output starts collapsed":
			// the change is what the user came to review, so it renders by
			// default and only the raw output waits behind the toggle.
			if m.Diff != nil {
				diffBlock(state, m, p)
			}
			ui.Show(expanded.Get, func() { toolOutput(state, m, p) })
		})
	case "notice":

		ui.Text(m.Text).Style(style.FontSize(TypeInput), style.TextColor(p.InkMuted)).Selectable()
	default:
		ui.Row().Style(style.Align(style.Center), style.Gap(Space3)).Children(func() {
			signalDot(p.Accent, 6)
			strongText("fx", p.InkStrong)
		})
		if m.Done {
			markdown.View(m.Text, &state.Markdown).Style(style.Width(style.Fill))
		} else {
			markdown.Stream(m.Text, m.Done, &state.Markdown).Style(style.Width(style.Fill))
		}
		if m.Done && m.Text != "" {

			copied := ui.NewSignal(false)
			label := func() string {
				if copied.Get() {
					return "Copied"
				}
				return "Copy response"
			}
			ui.Row().Style(style.Width(style.Fill)).Children(func() {
				cancel := func() {}
				ui.OnCleanup(func() { cancel() })
				ui.Button(label).Label(label).Style(style.FontSize(TypeLabel), style.BorderWidth(0), style.Background(p.Window), style.TextColor(p.InkMuted), style.Padding(Space2, Space0)).OnClick(func() {
					c.Clipboard().SetText(m.Text)
					copied.Set(true)
					cancel()
					cancel = c.After(copyFeedbackDuration, func() { copied.Set(false) })
				})
			})
		}
	}
}
