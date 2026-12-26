package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unsafe"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/brand"
	"fx-desktop/internal/conversation"
	"fx-desktop/internal/fxbin"
	"fx-desktop/internal/sessionstats"
	"fx-desktop/internal/workspace"
)

// compactProgress is the desktop's own compact status. Agent text and
// stopReason end_turn are not compact progress: fx uses both for ordinary turns.
const compactProgress = "Compacting context…"

// shutdownGrace is how long fx is given to exit after stdin EOF before it is
// terminated; shutdownTimeout bounds the whole teardown, kill included.
const (
	shutdownGrace   = time.Second
	shutdownTimeout = 5 * time.Second
)

// messageRef identifies one local transcript row in O(1) by its slice index
// paired with its unique message ID. Checking both guards against stale or
// uninitialized indices if rows are ever removed, reordered, or hand-built in
// tests.
type messageRef struct {
	id    uint64
	index int
}

// promptDelivery tracks one in-flight user prompt (the active turn or an
// active steer) so ACP user_message_chunk echoes can be attributed back to its
// existing local transcript row without duplicating text or swallowing
// unrelated messages.
type promptDelivery struct {
	ref       messageRef
	turnGen   int
	requestID string
	text      string
	// One candidate per remote identity, in first-chunk arrival order.
	pendingEchoes []pendingEcho
}

// pendingEcho is one tentative prefix match between a remote user message
// and a delivery's local text. matchedBytes counts bytes of the local text
// already consumed; the matched text itself is text[:matchedBytes], so no
// second copy is held.
type pendingEcho struct {
	remoteID     string
	reqID        string
	matchedBytes int
	rowID        uint64 // reserved on arrival, before later rows can be appended
}

// Bounds on tentative candidates per delivery. Past them a chunk is kept
// verbatim as its own row instead of being speculatively swallowed.
const (
	maxPendingEchoCandidates = 8
	maxPendingEchoBytes      = 64 << 10
)

// Every incomplete candidate shares one per-delivery byte budget. A full
// match needs only its identity for detecting a later suffix on the same ID.
func (d *promptDelivery) fitsEchoBudget(extra int) bool {
	return d.fitsEchoBudgetExcluding(extra, -1)
}

func (d *promptDelivery) fitsEchoBudgetExcluding(extra, exclude int) bool {
	remaining := maxPendingEchoBytes
	for i, e := range d.pendingEchoes {
		if i == exclude {
			continue
		}
		if e.matchedBytes < len(d.text) {
			remaining -= e.matchedBytes
		}
	}
	return extra <= remaining
}

// echoTier ranks a candidate on this delivery so capacity eviction preserves
// explicit steering request matches and the earliest complete match.
//
//	3: explicit requestId match + complete text
//	2: explicit requestId match + incomplete prefix
//	1: complete text (without explicit requestId match)
//	0: incomplete prefix (without explicit requestId match)
func (d *promptDelivery) echoTier(reqID string, matchedBytes int) int {
	explicit := d.requestID != "" && reqID == d.requestID
	full := len(d.text) > 0 && matchedBytes == len(d.text)
	switch {
	case explicit && full:
		return 3
	case explicit:
		return 2
	case full:
		return 1
	default:
		return 0
	}
}

// evictableEchoIndex chooses a candidate to materialize when pendingEchoes is
// already at maxPendingEchoCandidates. Only a strictly lower-tier candidate may
// be displaced; explicit request matches and the earliest complete match are
// never evicted. Among eligible victims, the newest lowest-tier candidate is
// chosen so earliest arrivals stay protected and reinsertion scans stay short.
func (d *promptDelivery) evictableEchoIndex(incomingTier int) int {
	earliestFull := -1
	for i, e := range d.pendingEchoes {
		if len(d.text) > 0 && e.matchedBytes == len(d.text) {
			earliestFull = i
			break
		}
	}
	victim := -1
	victimTier := incomingTier
	for i := len(d.pendingEchoes) - 1; i >= 0; i-- {
		e := d.pendingEchoes[i]
		tier := d.echoTier(e.reqID, e.matchedBytes)
		if tier >= incomingTier || tier >= 2 || i == earliestFull {
			continue
		}
		if victim < 0 || tier < victimTier {
			victim = i
			victimTier = tier
			if tier == 0 {
				break
			}
		}
	}
	return victim
}

func (d *promptDelivery) echoIndexByRemote(messageID string) int {
	if messageID == "" {
		return -1
	}
	for i, e := range d.pendingEchoes {
		if e.remoteID == messageID {
			return i
		}
	}
	return -1
}

func (d *promptDelivery) echoIndexByReq(reqID string) int {
	if reqID == "" {
		return -1
	}
	for i, e := range d.pendingEchoes {
		if e.matchedBytes > 0 && e.reqID == reqID {
			return i
		}
	}
	return -1
}

// queuedPrompt is one message waiting for the running turn to end. The text
// and the files it named travel together: the file contents were read when
// the message was sent, and must not be looked up again under a different
// project state. messageID and messageIndex point at the transcript row
// appended when the message was accepted so delivery state updates happen in
// place in O(1).
type queuedPrompt struct {
	messageID    uint64
	messageIndex int
	text         string
	mentions     []promptMention
}

func (q queuedPrompt) ref() messageRef {
	return messageRef{id: q.messageID, index: q.messageIndex}
}

func releaseQueuedPrompts(items []queuedPrompt) {
	for i := range items {
		for j := range items[i].mentions {
			items[i].mentions[j] = promptMention{}
		}
		items[i] = queuedPrompt{}
	}
}

// chatSession is independent of frame state. Workers publish snapshots; rendering
// never waits for a process, network, approval, or mutex held over I/O.
// closeResult is the evidence the one teardown leaves behind (§4.1). A
// replacement conversation may start only on a reaped result: the process is
// confirmed gone, or it was definitely never created. problem explains a
// teardown that could not establish that.
type closeResult struct {
	reaped  bool
	problem error
}

// producerGroup is the quit drain's independent completion signal (Q5).
// closedDone only says the process teardown has a result; a runTurn that got
// its response may still be summing tokens and calling saveStats. Every such
// producer takes a slot here, and stop() returns a channel that closes only
// when the last one is gone. enter() refuses new work once the drain began.
type producerGroup struct {
	mu       sync.Mutex
	count    int
	closed   bool
	signaled bool
	done     chan struct{}
}

func (g *producerGroup) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.count++
	return true
}

func (g *producerGroup) exit() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.count > 0 {
		g.count--
	}
	g.signalLocked()
}

func (g *producerGroup) stopped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

func (g *producerGroup) stop() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	if g.done == nil {
		g.done = make(chan struct{})
	}
	g.signalLocked()
	return g.done
}

func (g *producerGroup) signalLocked() {
	if g.closed && g.count == 0 && !g.signaled {
		g.signaled = true
		close(g.done)
	}
}

type chatSession struct {
	login            *pendingLogin
	sessionUsage     bool
	renameAdvertised bool
	lastUsage        string
	failed           *failedPrompt
	forkAfter        bool
	forking          bool
	fork             sessionForkResult
	// producers tracks every goroutine that can still write session stats.
	// It is separate from closedDone on purpose (Q5).
	producers producerGroup
	// closedDone is closed once the teardown has a result: the fx process is
	// confirmed reaped, or there is definitely no process. A replacement
	// conversation waits on it and then reads that result (§4.3).
	closedDone chan struct{}
	closeOnce  sync.Once
	// closeResult is written before closedDone is closed, so a consumer that
	// waited on the signal reads a definite answer rather than reassembling
	// one from a nil client and an empty ExitProblem (R1).
	closeResult closeResult
	// shutdownOnce makes exactly one goroutine the owner of process
	// termination (R2). A start that fails hands the process to it instead
	// of killing the process itself, so a polite stdin-EOF exit is still
	// possible.
	shutdownOnce sync.Once
	// started records whether the connection attempt ever began: a session
	// that never connected has no process to reap.
	started bool
	// processDone is closed once the process exists or its creation failed —
	// before any handshake RPC, and only after that result is published
	// under mu. Close waits on this, not on a finished start: being able to
	// reap must not be delayed by an initialize, session/new or session/load
	// that is still in flight (§4.2, N3).
	processDone chan struct{}
	processOnce sync.Once
	// processErr is the creation result published alongside client: non-nil
	// means fx was never created. It is read under mu, after processDone.
	processErr error
	// startedHook is a test seam that runs after acp.StartWithGlobals
	// returned and before the handle is published — the window R1 is about.
	// It is nil in the app.
	startedHook func()
	// publishHook is a test seam at the publication boundary: it runs after
	// the creation result is readable and before it is announced. An
	// announcement that overtook the publication is exactly the R1 defect,
	// and it is observable here without depending on a scheduler.
	publishHook func()
	// handshakeCtx bounds the opening RPCs and is cancelled by Close, so a
	// stalled handshake is released at once. It is separate from ctx on
	// purpose: cancelling a handshake must not be the same act as killing the
	// process, which gets its bounded stdin-EOF grace instead.
	handshakeCtx    context.Context
	handshakeCancel context.CancelFunc
	// handshakeTimeout bounds initialize and session open. Zero uses the
	// default. Continue recovery does not use this budget: it is a turn.
	handshakeTimeout time.Duration
	notices          []string
	mu               sync.Mutex
	client           *acp.Client
	cancel           context.CancelFunc
	ctx              context.Context
	project          string
	executable       string
	// bound is the fx identity this process was started with. A later
	// install updates the coordinator's identity and leaves this one, so
	// the status can show the running version beside the binary that is ready.
	bound fxbin.Identity
	// compactAdvertised is the session's available_commands_update for
	// compact. commandSession is the session id that advertisement named.
	compactAdvertised bool
	commandSession    string
	compacting        bool
	// continueRecovery asks start to follow session/load with the empty
	// prompt fx uses to resume an interrupted turn. History replay does not set it.
	continueRecovery bool
	// historyLoaded becomes true once session/new or session/load finishes
	// replaying history. Adopted paused prompts stay staged until then so
	// replayed history precedes newer unsent local rows.
	historyLoaded bool
	// registry is the app-level record of which saved conversations this app
	// may write to, and which conversation may write which one (T9, T15). It
	// is deliberately not the window list: a conversation whose window has
	// closed keeps its claim until its process is confirmed reaped, because fx
	// may still be writing that directory. sessionClaims are this
	// conversation's places in it — the bookings taken before the RPCs that
	// open each ID, and the exclusive lease once acquired. There can be more
	// than one: fx may answer session/load with a different conversation, and
	// the directory it was told to load is still open in that process, so its
	// lease is held until this conversation's process is confirmed gone (S6).
	registry      *sessionRegistry
	sessionUseID  string
	sessionClaims []*sessionClaim
	// args are the flags fx acp itself accepts. globalArgs are the fx launch
	// flags that must precede the `acp` subcommand (context-limit, add-dir and
	// no-additional-dirs). Provider, effort and fast are acp flags on
	// fx 0.0.17, so an explicit launch value is placed there once.
	// providerArgv, effortArgv and fastArgv record that placement so the
	// same value is not sent again through session/set_config_option.
	args       []string
	globalArgs []string
	resume     string
	loadCwd    string
	sessionID  string
	messages   []conversation.Message
	// msgBuf is the backing array messages windows into, with msgHead
	// spare rows before messages[0] and the rest of the capacity spare
	// after the last row. Prepending an older history page then writes
	// only the new rows into the head spare instead of copying the whole
	// transcript on every page (O(pages^2)); growth doubles the backing
	// geometrically when either spare runs out. appendLocked and
	// publishOlderHistoryLocked are the only writers and keep the window
	// in sync via syncMsgBufferLocked.
	msgBuf  []conversation.Message
	msgHead int
	// headPrepend* backs messages[0].Text across consecutive continues=true
	// history page merges with a head-spare byte slice (mirroring msgBuf/msgHead).
	// Each prepend writes strictly before headPrependOff, and growth allocates a
	// new slice, so strings already handed to snapshots stay immutable.
	headPrependID  uint64
	headPrependBuf []byte
	headPrependOff int
	// staleViewTextID is the row whose view copy still aliases a released
	// head-prepend buffer while its transcript text was cloned away from
	// it: the next syncViewLocked replaces that one view row from the dirty
	// index. If the session closes before any frame syncs, Close cannot
	// rewrite the (possibly published) view row in place, so this ID lets
	// it detach the view instead of pinning the released buffer.
	staleViewTextID uint64
	byID            map[string]int
	// finishedThrough separates the last settled prefix from newly appended
	// rows. A tool update or a continuation chunk can reopen an older row
	// without rescanning the prefix; reopenedRows holds every such row
	// that finishMessagesLocked still has to settle.
	finishedThrough int
	reopenedRows    map[int]struct{}
	// viewMessages is the transcript the window renders. It is kept in sync
	// with messages incrementally: copying a session-sized transcript on every
	// frame is O(messages) allocation just to read one screen of it
	// (§4.10.6). snapshotForView owns this slice and may reuse its storage;
	// snapshot() still returns an independent copy for callers that keep it.
	viewMessages []conversation.Message
	// viewBuf/viewHead give the view the same head-spare layout as
	// msgBuf/msgHead, so prepending a history page writes only the new
	// rows. The slots before viewHead are disjoint from the window a
	// previous snapshotForView handed out, so a worker can prepend while
	// the renderer is still drawing that snapshot.
	viewBuf      []conversation.Message
	viewHead     int
	viewDirty    map[int]struct{}
	viewFullSync bool
	// Paged history state (fx 0.0.20+). historyPages mirrors
	// agentCapabilities._meta.fx.historyPages; historyCursor is the opaque JSON
	// cursor fx returned for _fx/session/history.
	historyPages     bool
	historyNewestEnd bool
	historyCursor    json.RawMessage
	historyCursorKey string
	historyVisited   map[string]struct{}
	historyDamaged   bool
	historyLoading   bool
	historyProblem   string
	historyGen       uint64
	// lastAssistantID/RowID memoize the most recently appended streaming assistant
	// row so consecutive agent_message_chunk frames avoid key string allocation
	// and byID map lookup.
	lastAssistantID    string
	lastAssistantRowID uint64
	// detached marks the throwaway session buildHistoryPage replays an
	// older page into. It is never rendered, so markMessageDirtyLocked
	// skips the viewDirty map inserts a live session would need.
	detached bool
	// Config request cancellation state ($/cancel_request).
	configGen    uint64
	configCancel context.CancelFunc
	// streams holds the builder a message is still arriving into. Appending
	// a chunk to a string copies everything already received, so a long
	// reply cost time quadratic in its length (§4.10.2). The builder grows
	// instead; Text is a view of the same bytes.
	streams                                    map[int]*strings.Builder
	next                                       uint64
	transcriptSeq                              uint64
	ready, busy, stopping, closed, configuring bool
	// steering mirrors fx's advertised agentCapabilities._meta.fx.steering.
	// Without it the app never pretends a running turn can be interrupted
	// with a message (§8 step 7).
	steering bool
	// images mirrors fx's advertised promptCapabilities.image. Without it
	// the composer offers no way to attach a picture, because fx would
	// refuse one (§8 step 8).
	images bool
	// files mirrors fx's advertised promptCapabilities.embeddedContext.
	// Without it a message that names a file with @ is sent as the text it
	// is: fx would take no content block, and a mention that carried nothing
	// would be worse than the words alone (§12.3.3).
	files bool
	// queued holds the messages typed while a turn was running on an fx that
	// cannot steer. They are delivered in order as the turn ends, so no
	// message that is already in the transcript is silently dropped, with the
	// files each named, which were read from the project when it was accepted.
	//
	// pausedQueued holds previously queued messages that were paused because
	// the running turn stopped or failed. A later independent turn never
	// unpauses them automatically; the user must explicitly resume or discard.
	queued       []queuedPrompt
	pausedQueued []queuedPrompt
	// activeDelivery and activeSteers track the local transcript rows currently
	// in flight on ACP so user_message_chunk echoes bind back to their own row
	// rather than guessing from the tail of messages.
	activeDelivery *promptDelivery
	activeSteers   []*promptDelivery
	// remoteUserReq remembers the explicit steering requestId bound to each
	// materialized remote user row (keyed by local message ID) for the current
	// turn so a conflicting requestId reusing the same messageId cannot silently
	// splice text into another request's row.
	remoteUserReq map[uint64]string
	// contextUsed/contextTotal mirror fx's usage_update: provider-confirmed
	// context consumption and the window size, both 0 until fx knows.
	contextUsed, contextTotal int
	// inputTokens/outputTokens accumulate the usage reported by each
	// completed session/prompt result, separately from context occupancy
	// and account-level usage or allowance reports.
	inputTokens, outputTokens int
	// stats is the app's per-conversation usage record. It is attached by
	// the window that owns this session and stays nil in tests and in
	// command sessions, where nothing should be written.
	stats *sessionstats.Store
	// configs and modes are the session's live configuration, taken from
	// fx's answer to session/new and refreshed by every set_config_option.
	configs []conversation.ConfigOption
	modes   []conversation.ModeOption
	// effort, fast and ultra are accepted by fx through the same
	// session/set_config_option method even though session/new does not list
	// them. They are model-dependent; an unsupported value is reported on the
	// settings panel without ending the conversation.
	effort             string
	fast, ultra        bool
	initialEffort      string
	initialFast        *bool
	initialProvider    string
	systemInstructions string
	providerArgv       bool
	effortArgv         bool
	fastArgv           bool
	advancedProblem    string
	recovery           string
	thought            string
	turnGen            int
	ignoreRecovery     bool
	// title is the conversation name fx generates. It arrives after the
	// first turn as session_info_update, so it is empty until then.
	title                string
	problem, model, mode string
	permission           *conversation.Permission
	// permissionQueue holds approvals that arrived while another one was on
	// screen. fx can ask for several tool calls before the first is answered,
	// and every request is a JSON-RPC call the agent waits on: replacing the
	// shown request dropped the earlier one unanswered and the turn never
	// ended. They are shown one at a time, in arrival order.
	permissionQueue []*conversation.Permission
	changed         func()
	chatChanged     func()
}

// configOptionWire is one entry of fx's configOptions. The shell re-renders
// whatever fx lists, so a new fx option needs no code change.
type configOptionWire struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

func toConfigOptions(entries []configOptionWire) []conversation.ConfigOption {
	out := make([]conversation.ConfigOption, 0, len(entries))
	for _, e := range entries {
		option := conversation.ConfigOption{ID: e.ID, Name: e.Name, Category: e.Category, Type: e.Type, CurrentValue: e.CurrentValue}
		for _, choice := range e.Options {
			option.Options = append(option.Options, conversation.ConfigChoice{Value: choice.Value, Name: choice.Name})
		}
		out = append(out, option)
	}
	return out
}

func findConfigOption(options []conversation.ConfigOption, id string) (conversation.ConfigOption, bool) {
	for _, o := range options {
		if o.ID == id {
			return o, true
		}
	}
	return conversation.ConfigOption{}, false
}

type chatSnapshot struct {
	login                                 *pendingLogin
	loginRunning                          bool
	failed                                *failedPrompt
	lastUsage                             string
	fork                                  sessionForkResult
	forkPending                           bool
	Notices                               []string
	Messages                              []conversation.Message
	TranscriptSeq                         uint64
	Ready, Busy, Stopping, ConfigChanging bool
	// Steering is fx's capability; Queued is how many messages are waiting
	// for the running turn to end.
	Steering     bool
	Queued       int
	PausedQueued int
	// Images is fx's promptCapabilities.image: whether the composer may
	// offer to attach pictures at all.
	Images bool
	// Files is fx's promptCapabilities.embeddedContext: whether a message may
	// name a file with @ and have fx read it.
	Files bool
	// ContextUsed/ContextTotal come from usage_update; InputTokens and
	// OutputTokens are the conversation's accumulated prompt usage.
	ContextUsed, ContextTotal int
	InputTokens, OutputTokens int
	// Configs, Modes and Mode are what fx says this session may be set to.
	Configs []conversation.ConfigOption
	Modes   []conversation.ModeOption
	Mode    string
	// SessionTitle is fx's generated conversation name, empty until the
	// first turn names it.
	SessionTitle              string
	Problem, Model, SessionID string
	// Effort/Fast/Ultra are the model-dependent settings fx accepts through
	// set_config_option. AdvancedProblem is a rejected value, not a dead
	// session.
	Effort, AdvancedProblem string
	Fast, Ultra             bool
	// Recovery and Thought are status, never transcript text.
	Recovery, Thought string
	Permission        *conversation.Permission
	// Paged history state for older-history loading in the transcript view.
	HistoryPages     bool
	HasOlderHistory  bool
	HistoryLoading   bool
	HistoryDamaged   bool
	HistoryProblem   string
	HistoryCursorKey string
}

func newChatSession(executable, project string, args []string, changed func()) *chatSession {
	return newChatSessionWithContext(context.Background(), executable, project, args, changed)
}

// newChatSessionWithContext gives a connection its own cancellation scope.
// It is deliberately not derived from the window context: closing a window must
// not yank the ACP process away before it has had its stdin-EOF grace period.
// The session's own Close performs that shutdown and then cancels this scope;
// the window's context only stops the window's other background work (§2.1).
func newChatSessionWithContext(ctx context.Context, executable, project string, args []string, changed func()) *chatSession {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	handshakeCtx, handshakeCancel := context.WithCancel(ctx)
	c := &chatSession{closedDone: make(chan struct{}), processDone: make(chan struct{}), ctx: ctx, cancel: cancel, handshakeCtx: handshakeCtx, handshakeCancel: handshakeCancel, executable: executable, project: project, byID: make(map[string]int), changed: changed, effort: "auto"}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--sessions-v2":
			// fx 0.0.15 removed the experimental store flag. Drop it rather
			// than passing it to `fx acp`, where it is now unknown.
		case "--no-additional-dirs":
			// fx global flag, not an fx acp flag. Keeping it in a separate
			// slice lets acp.Start put it before the subcommand.
			c.globalArgs = append(c.globalArgs, args[i])
		case "--context-limit", "--add-dir", "--tool-placement":
			// Context, tool placement and additional directories are global. They
			// must precede `acp`; fx rejects them after the subcommand.
			if i+1 < len(args) {
				i++
				c.globalArgs = append(c.globalArgs, args[i-1], args[i])
			}
		case "--ultrafast":
			c.args = append(c.args, args[i])
			c.ultra = true
		case "--no-ultrafast":
			c.args = append(c.args, args[i])
			c.ultra = false
		case "--log-file":
			if i+1 < len(args) {
				i++
				c.args = append(c.args, "--log-file", args[i])
			}
		case "--model":
			if i+1 < len(args) {
				i++
				c.args = append(c.args, "--model", args[i])
				c.model = args[i]
			}
		case "--provider":
			if i+1 < len(args) {
				i++
				c.initialProvider = strings.TrimSpace(args[i])
				if c.initialProvider != "" {
					c.args = append(c.args, "--provider", c.initialProvider)
					c.providerArgv = true
				}
			}
		case "--effort":
			if i+1 < len(args) {
				i++
				c.initialEffort = strings.TrimSpace(args[i])
				if c.initialEffort != "" && !strings.EqualFold(c.initialEffort, "auto") {
					c.effort = c.initialEffort
					c.args = append(c.args, "--effort", c.initialEffort)
					c.effortArgv = true
				}
			}
		case "--fast":
			value := true
			c.initialFast = &value
			c.fast = true
			c.args = append(c.args, "--fast")
			c.fastArgv = true
		case "--no-fast":
			value := false
			c.initialFast = &value
			c.fast = false
			c.args = append(c.args, "--no-fast")
			c.fastArgv = true
		case "--resume":
			if i+1 < len(args) {
				i++
				c.resume = args[i]
			}
		case "-c", "--continue":
			c.resume = "last"
		}
	}
	return c
}

// canTakeImages reports fx's promptCapabilities.image. It is read while
// building a window's actions, outside the per-frame snapshot, so it takes the
// lock and answers the one question the palette asks.
func (c *chatSession) canTakeImages() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.images && c.ready
}

// snapshot returns the shell's view of the session.
// chatStatus is the conversation's state without its transcript; the type
// belongs to the conversation package because it is business state, not a
// rendering decision.
type chatStatus = conversation.Status

func (c *chatSession) statusLocked() chatStatus {
	return chatStatus{
		Ready:          c.ready,
		Busy:           c.busy,
		Stopping:       c.stopping,
		ConfigChanging: c.configuring,
		Permission:     c.permission != nil,
		Steering:       c.steering,
		Images:         c.images,
		Files:          c.files,
		Queued:         len(c.queued),
		PausedQueued:   len(c.pausedQueued),
		ContextUsed:    c.contextUsed,
		ContextTotal:   c.contextTotal,
		InputTokens:    c.inputTokens,
		OutputTokens:   c.outputTokens,
		MessageCount:   len(c.messages),
		Problem:        c.problem,
		Model:          c.model,
		Mode:           c.mode,
		SessionID:      c.sessionID,
		SessionTitle:   c.title,
		Recovery:       c.recovery,
		Thought:        c.thought,
	}
}

func (c *chatSession) bindIdentity(id fxbin.Identity) {
	c.mu.Lock()
	c.bound = id
	c.mu.Unlock()
}

func (c *chatSession) boundVersionLabel() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bound.Label
}

func (c *chatSession) exportPaused() []queuedPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := make([]queuedPrompt, 0, len(c.pausedQueued)+len(c.queued))
	items = append(items, c.pausedQueued...)
	items = append(items, c.queued...)
	return cloneQueuedPrompts(items)
}

func (c *chatSession) resumableSessionIDLocked() string {
	if c.sessionID != "" {
		return c.sessionID
	}
	if c.resume != "" && c.resume != "last" {
		return c.resume
	}
	return ""
}

func (c *chatSession) resumableSessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resumableSessionIDLocked()
}

// adoptPaused takes ownership of paused prompts on this connection. Message
// rows are created here once history replay is done (or immediately when this
// connection is not resuming a saved session): ids from the connection that
// prepared the prompts must not resolve onto a replayed history row, and
// replayed history must appear before newer unsent rows. The mention backing
// array is copied, so closing the old connection cannot blank this queue.
func (c *chatSession) adoptPaused(items []queuedPrompt) {
	if len(items) == 0 {
		return
	}
	owned := cloneQueuedPrompts(items)
	for i := range owned {
		owned[i].messageID = 0
		owned[i].messageIndex = -1
	}
	c.mu.Lock()
	c.pausedQueued = append(c.pausedQueued, owned...)
	if c.resume == "" || c.historyLoaded {
		c.bindUnboundPausedLocked()
	}
	c.mu.Unlock()
	c.invalidate()
}

func (c *chatSession) bindUnboundPausedLocked() {
	for i := range c.pausedQueued {
		if c.pausedQueued[i].messageID != 0 {
			continue
		}
		index := c.appendLocked("user", "", c.pausedQueued[i].text)
		c.messages[index].Done = true
		c.messages[index].Status = "paused"
		c.pausedQueued[i].messageID = c.messages[index].ID
		c.pausedQueued[i].messageIndex = index
	}
}

func cloneQueuedPrompts(items []queuedPrompt) []queuedPrompt {
	if len(items) == 0 {
		return nil
	}
	out := make([]queuedPrompt, len(items))
	for i, item := range items {
		out[i] = item
		if len(item.mentions) > 0 {
			out[i].mentions = append([]promptMention(nil), item.mentions...)
		}
	}
	return out
}

// status is the per-frame read: no message slice is copied.
func (c *chatSession) status() chatStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

// restoreStats seeds this connection from the last usage the app recorded for
// id. fx replays no usage_update on session/load, so without this a resumed
// conversation would read as an empty one until its next turn ends. Live
// values always win: the guards keep a reconnect from replacing measurements
// with an older record.
func (c *chatSession) restoreStats(id string) {
	if c.stats == nil || id == "" {
		return
	}
	st := c.stats.Get(id)
	if st.Empty() {
		return
	}
	c.mu.Lock()
	if c.contextUsed == 0 && c.contextTotal == 0 {
		c.contextUsed, c.contextTotal = st.ContextUsed, st.ContextTotal
	}
	if c.inputTokens == 0 && c.outputTokens == 0 {
		c.inputTokens, c.outputTokens = st.InputTokens, st.OutputTokens
	}
	c.mu.Unlock()
}

// saveStats records the conversation's current counters. It must be called
// without c.mu held: the store writes a file, and the app loop must never
// wait for that. A refused slot means the quit drain has begun; the drain
// takes one final snapshot after every producer is gone, so skipping this
// write cannot lose the last counters (Q5).
func (c *chatSession) saveStats() {
	if c.stats == nil || !c.producers.enter() {
		return
	}
	defer c.producers.exit()
	c.snapshotStats()
}

// snapshotStats is the unconditional write used by the quit owner after it
// has waited for all producers. It does not take a producer slot.
func (c *chatSession) snapshotStats() {
	if c.stats == nil {
		return
	}
	c.mu.Lock()
	id := c.sessionID
	st := sessionstats.Stats{
		ContextUsed:  c.contextUsed,
		ContextTotal: c.contextTotal,
		InputTokens:  c.inputTokens,
		OutputTokens: c.outputTokens,
	}
	c.mu.Unlock()
	if id == "" || st.Empty() {
		return
	}
	if err := c.stats.Put(id, st); err != nil && !errors.Is(err, sessionstats.ErrClosed) {
		log.Println("session stats:", err)
	}
}

func (c *chatSession) snapshot() chatSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked(append([]conversation.Message(nil), c.messages...))
}

// snapshotForView is the per-frame read. It returns a transcript owned by the
// session and updates only the messages that changed since the last frame,
// rather than allocating one copy of the whole conversation per frame. The
// caller must finish with it before the next call; the native UI renders the
// slice synchronously, and the only other caller is the test harness.
func (c *chatSession) snapshotForView() chatSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncViewLocked()
	return c.snapshotLocked(c.viewMessages)
}

func (c *chatSession) snapshotLocked(messages []conversation.Message) chatSnapshot {
	st := c.statusLocked()
	if len(c.historyCursor) == 0 {
		c.historyCursorKey = ""
	} else if string(c.historyCursor) != c.historyCursorKey {
		c.historyCursorKey = string(c.historyCursor)
	}
	s := chatSnapshot{login: c.login, loginRunning: c.login != nil && c.login.running, failed: c.failed, lastUsage: c.lastUsage, fork: c.fork, forkPending: c.forkAfter || c.forking,
		Ready: st.Ready, Busy: st.Busy, Stopping: st.Stopping, ConfigChanging: st.ConfigChanging,
		Problem: st.Problem, Model: st.Model, Mode: st.Mode, SessionID: st.SessionID,
		Steering: st.Steering, Images: st.Images, Files: st.Files, Queued: st.Queued, PausedQueued: st.PausedQueued,
		ContextUsed: st.ContextUsed, ContextTotal: st.ContextTotal,
		InputTokens: st.InputTokens, OutputTokens: st.OutputTokens,
		Configs: c.configs, Modes: c.modes,
		SessionTitle: st.SessionTitle,
		Recovery:     st.Recovery,
		Thought:      st.Thought,
		Effort:       c.effort, Fast: c.fast, Ultra: c.ultra,
		AdvancedProblem:  c.advancedProblem,
		Messages:         messages,
		TranscriptSeq:    c.transcriptSeq,
		Notices:          c.notices,
		HistoryPages:     c.historyPages,
		HasOlderHistory:  len(c.historyCursor) > 0 && !c.historyDamaged,
		HistoryLoading:   c.historyLoading,
		HistoryDamaged:   c.historyDamaged,
		HistoryProblem:   c.historyProblem,
		HistoryCursorKey: c.historyCursorKey,
	}
	if c.permission != nil {
		p := *c.permission
		s.Permission = &p
	}
	return s
}

// syncViewBufferLocked re-adopts viewMessages as the view backing window
// when it no longer matches viewBuf[viewHead:], mirroring
// syncMsgBufferLocked for the transcript proper.
func (c *chatSession) syncViewBufferLocked() {
	if c.viewHead < 0 || c.viewHead > len(c.viewBuf) {
		c.viewHead = 0
	}
	if len(c.viewBuf) == 0 {
		c.viewHead = 0
		if cap(c.viewMessages) > 0 {
			c.viewBuf = c.viewMessages[:cap(c.viewMessages)]
		}
		return
	}
	if unsafe.SliceData(c.viewMessages) != unsafe.SliceData(c.viewBuf[c.viewHead:c.viewHead]) {
		c.viewBuf = c.viewMessages[:cap(c.viewMessages)]
		c.viewHead = 0
	}
}

// growViewBufferLocked is growMsgBufferLocked for the view window.
func (c *chatSession) growViewBufferLocked(needed, prepend int) {
	oldLen := len(c.viewMessages)
	if needed < oldLen+prepend {
		needed = oldLen + prepend
	}
	// Twice the needed size, rounded up to a power of two (the size
	// classes the allocator rounds to anyway): geometric growth keeps
	// cumulative allocation linear while the rounding keeps the
	// page-count doubling ratio near 2 instead of landing just past a
	// growth boundary.
	newCap := 64
	for newCap < needed*2 {
		newCap <<= 1
	}
	dest := (newCap-needed)/2 + prepend
	buf := make([]conversation.Message, newCap)
	copy(buf[dest:dest+oldLen], c.viewMessages)
	c.viewBuf = buf
	c.viewHead = dest
	c.viewMessages = buf[dest : dest+oldLen]
}

// prependViewLocked folds a just-published older page into the view
// incrementally: the page rows land in the view's head spare and any
// pending dirty indices shift by the same amount, so only the new rows
// are copied. It falls back to the historical full rebuild
// (viewFullSync) when the view cannot be a prefix of the pre-prepend
// transcript, which external mutation of viewMessages could cause.
func (c *chatSession) prependViewLocked(shift, oldLen int) {
	if shift <= 0 {
		return
	}
	viewLen := len(c.viewMessages)
	if viewLen > oldLen {
		c.viewFullSync = true
		clear(c.viewDirty)
		return
	}
	c.syncViewBufferLocked()
	if c.viewHead < shift {
		c.growViewBufferLocked(viewLen+shift, shift)
	}
	copy(c.viewBuf[c.viewHead-shift:c.viewHead], c.messages[:shift])
	c.viewHead -= shift
	c.viewMessages = c.viewBuf[c.viewHead : c.viewHead+viewLen+shift]
	if len(c.viewDirty) > 0 {
		shifted := make(map[int]struct{}, len(c.viewDirty))
		for idx := range c.viewDirty {
			shifted[idx+shift] = struct{}{}
		}
		c.viewDirty = shifted
	}
	c.viewFullSync = false
}

// syncViewLocked brings the rendered transcript up to date. Appending to the
// view is cheap, and only the dirty message values are copied; a changed
// message is one whose fields were written since the last frame. Prepending
// an older history page normally folds into the view incrementally (see
// prependViewLocked); viewFullSync remains the fallback full rebuild.
func (c *chatSession) syncViewLocked() {
	if c.viewFullSync {
		c.viewMessages = append(c.viewMessages[:0], c.messages...)
		c.viewFullSync = false
		if len(c.viewDirty) > 64 {
			c.viewDirty = nil
		} else {
			clear(c.viewDirty)
		}
		c.syncViewBufferLocked()
		return
	}
	c.syncViewBufferLocked()
	if len(c.viewMessages) != len(c.messages) {
		if len(c.viewMessages) > len(c.messages) {
			c.viewMessages = c.viewBuf[c.viewHead : c.viewHead+len(c.messages)]
		} else {
			from := len(c.viewMessages)
			if c.viewHead+len(c.messages) > len(c.viewBuf) {
				c.growViewBufferLocked(len(c.messages), 0)
			}
			copy(c.viewBuf[c.viewHead+from:c.viewHead+len(c.messages)], c.messages[from:])
			c.viewMessages = c.viewBuf[c.viewHead : c.viewHead+len(c.messages)]
		}
	}
	for index := range c.viewDirty {
		if index >= 0 && index < len(c.messages) {
			c.viewMessages[index] = c.messages[index]
		}
	}
	if len(c.viewDirty) > 64 {
		c.viewDirty = nil
	} else {
		clear(c.viewDirty)
	}
}

func (c *chatSession) markMessageDirtyLocked(index int) {
	if index >= 0 && index < len(c.messages) {
		c.messages[index].Version++
	}
	if c.detached || c.viewFullSync || index >= len(c.viewMessages) {
		return
	}
	if c.viewDirty == nil {
		c.viewDirty = make(map[int]struct{}, 4)
	}
	c.viewDirty[index] = struct{}{}
}

// finishMessagesLocked marks every live row done. It marks only the rows that
// changed, so ending a turn does not copy a long transcript into the view.
//
// It also retires the streaming builders. Text is a view into a builder's
// buffer, whose capacity can be much larger than the finished reply; cloning
// the exact bytes lets that spare capacity be collected. Keeping the builder
// itself would pin it for the life of the session (T32).
func (c *chatSession) finishMessagesLocked() {
	for i := range c.streams {
		c.messages[i].Text = strings.Clone(c.messages[i].Text)
		c.messages[i].Done = true
		c.markMessageDirtyLocked(i)
	}
	if len(c.streams) > 16 {
		c.streams = nil
	} else {
		clear(c.streams)
	}
	for i := range c.reopenedRows {
		c.messages[i].Done = true
		c.markMessageDirtyLocked(i)
	}
	clear(c.reopenedRows)
	for i := c.finishedThrough; i < len(c.messages); i++ {
		if !c.messages[i].Done {
			c.messages[i].Done = true
			c.markMessageDirtyLocked(i)
		}
	}
	c.finishedThrough = len(c.messages)
}
func (c *chatSession) invalidate() {
	if c.changed != nil {
		c.changed()
	}
}
func (c *chatSession) invalidateChat() {
	if c.chatChanged != nil {
		c.chatChanged()
		return
	}
	c.invalidate()
}
func (c *chatSession) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.problem = err.Error()
	c.busy = false
	c.configuring = false
	c.stopping = false
	c.permission = nil
	c.permissionQueue = nil
	c.login = nil
	// Settlement must run before the deliveries are dropped: a confirmed
	// echo plus a pending short remote message would otherwise lose the
	// short message when the connection dies before finishTurnLocked.
	// Idempotent with that path — whichever cleanup runs first settles,
	// the other finds the deliveries already gone (C1).
	c.flushPendingEchoesLocked()
	c.activeDelivery = nil
	c.activeSteers = nil
	c.pauseQueuedLocked()
	c.bindUnboundPausedLocked()
	c.finishMessagesLocked()
	c.mu.Unlock()
	c.invalidate()
}
func (c *chatSession) connect() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		// A close that won the race forbids a launch: a closed object does
		// not start a process afterwards (§4.2, N3).
		c.signalProcessReady()
		return
	}
	c.started = true
	c.mu.Unlock()
	client, err := c.start()
	if client != nil {
		// closedDone follows the process, not the protocol: a replacement
		// conversation waits until fx has really been reaped (§4.3). This
		// goroutine is also the second chance for a teardown that ran out of
		// budget: a real Exited upgrades an unconfirmed close (§4.1).
		go func() {
			<-client.Exited()
			c.markReaped()
		}()
	}
	if err != nil {
		if !errors.Is(err, errChatClosed) {
			c.fail(err)
		}
		return
	}
	<-client.Done()
	c.mu.Lock()
	c.ready = false
	closed := c.closed
	c.mu.Unlock()
	if !closed {
		c.fail(errors.New("The fx connection ended. Reopen this project to reconnect."))
	}
}

// errChatClosed says the window closed while the connection was starting. The
// process that was created is still reaped; it is just not usable.
var errChatClosed = errors.New("connection closed while starting")

// start launches fx and opens the session. On success it leaves the client in
// c.client, so a Close racing with this attempt always finds what to reap.
//
// Every failure after the process exists hands the process to shutdown rather
// than killing it here (R2): a handshake cancelled by Close, a protocol error
// and a failed session/load all end the same way — stdin EOF, fx's own
// cleanup, and a kill only when the grace period is spent. One owner, one
// policy.
func (c *chatSession) start() (*acp.Client, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		// Close arrived before the process was created: create nothing.
		c.signalProcessReady()
		return nil, errChatClosed
	}
	if c.executable == "" {
		c.publishProcess(nil, errFxUnavailable)
		return nil, errFxUnavailable
	}
	client, err := acp.StartWithGlobals(c.ctx, c.executable, c.project, c.globalArgs, c.args, c.event)
	if hook := c.startedHook; hook != nil {
		// The process exists and nobody knows it yet: the exact window R1
		// described.
		hook()
	}
	// Publish the definite creation result before any handshake RPC, and only
	// then announce it: a consumer that waits for processDone reads nothing
	// but the real handle or the real failure (R1).
	c.publishProcess(client, err)
	if err != nil {
		return nil, fmt.Errorf("Could not start fx: %w", err)
	}
	c.mu.Lock()
	closed = c.closed
	c.mu.Unlock()
	if closed {
		// Close already owns the teardown; this attempt only reports why it
		// is not usable.
		return client, errChatClosed
	}
	// The opening RPCs are cancelled by Close, not by killing the process:
	// a stalled initialize must release the close budget, while the process
	// still gets its own stdin-EOF grace (§4.2, N3).
	ctx, cancel := context.WithTimeout(c.handshakeCtx, c.openingBudget())
	defer cancel()
	var init struct {
		AuthMethods     []terminalMethod
		ProtocolVersion int `json:"protocolVersion"`
		// Negotiate steering and history paging independently of the fx version.
		AgentCapabilities struct {
			PromptCapabilities struct {
				// Image gates the composer's attach affordances: a session
				// whose fx cannot take images must not offer to.
				Image bool `json:"image"`
				// EmbeddedContext gates @ mentions: it is fx saying it takes
				// a file's content in the prompt itself.
				EmbeddedContext bool `json:"embeddedContext"`
			} `json:"promptCapabilities"`
			SessionCapabilities struct {
				SystemPrompt *struct{} `json:"systemPrompt"`
			} `json:"sessionCapabilities"`
			Meta struct {
				FX struct {
					Steering     bool `json:"steering"`
					HistoryPages bool `json:"historyPages"`
					SessionUsage bool
				} `json:"fx"`
			} `json:"_meta"`
		} `json:"agentCapabilities"`
	}
	if err = client.Call(ctx, "initialize", map[string]any{"protocolVersion": 1, "clientInfo": map[string]string{"name": brand.Slug, "version": "0.2.210"}, "clientCapabilities": clientCapabilities(), "_meta": map[string]any{"fx": map[string]bool{"terminal": false}}}, &init); err != nil {
		return client, c.abandonStart(client, err)
	}
	if init.ProtocolVersion != 1 {
		return client, c.abandonStart(client, errors.New("This fx ACP version is not supported"))
	}
	resume := c.resume
	if resume == "last" {
		saved, err := fxSessions(ctx, c.executable, c.project)
		if err != nil {
			return client, c.abandonStart(client, err)
		}
		resume = ""
		var latest int64
		for _, s := range saved {
			if resume == "" || s.UpdatedAtMS > latest {
				resume = s.ID
				latest = s.UpdatedAtMS
			}
		}
	}
	// fx does not inherit the servers in ~/.fx/mcp.json unless the client
	// asks: the docs say profile servers "are not inherited unless the
	// client sets _meta.fx.profileMcpServers: true". A desktop client is a
	// full client, so it asks — otherwise the servers the user configured
	// for fx silently vanish here. Client entries still combine with the
	// project's approved .mcp.json servers; a client entry wins a same-name
	// project entry, and mcpServers:[] claims none, so nothing is shadowed.
	fxMeta := map[string]bool{"profileMcpServers": true}
	if resume != "" && init.AgentCapabilities.Meta.FX.HistoryPages {
		fxMeta["historyPages"] = true
	}
	loadCwd := c.project
	if resume != "" && c.loadCwd != "" {
		loadCwd = c.loadCwd
	}
	params := map[string]any{
		"cwd":        loadCwd,
		"mcpServers": []any{},
		"_meta":      map[string]any{"fx": fxMeta},
	}
	method := "session/new"
	if resume == "" && c.systemInstructions != "" {
		if init.AgentCapabilities.SessionCapabilities.SystemPrompt == nil {
			return client, c.abandonStart(client, errors.New("This fx ACP version does not accept session instructions"))
		}
		params["systemPrompt"] = []map[string]string{{"type": "text", "text": c.systemInstructions}}
		params["systemPromptMode"] = "append"
	}
	if resume != "" {
		// The target of a restore is claimed before the RPC that opens it:
		// fx starts writing that directory as soon as it accepts the load, so
		// protection cannot wait for the reply (T9, R3), and the lease must
		// already be ours (the swap took it before the process started, when
		// the flags named the ID). A deletion that owns the ID refuses the
		// load here, and so does a second window still writing it.
		if err := c.takeSession(resume); err != nil {
			return client, c.abandonStart(client, err)
		}
		method = "session/load"
		params["sessionId"] = resume
		c.mu.Lock()
		c.sessionID = resume
		c.bindCommandSessionLocked()
		c.mu.Unlock()
		// fx sends no usage_update when it loads a conversation, so the
		// last numbers we saw are the only ones available until this
		// session finishes another turn.
		c.restoreStats(resume)
	}
	var result struct {
		SessionID     string             `json:"sessionId"`
		ConfigOptions []configOptionWire `json:"configOptions"`
		Modes         struct {
			Current        string `json:"currentModeId"`
			AvailableModes []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"availableModes"`
		} `json:"modes"`
		Meta struct {
			FX struct {
				HistoryCursor  json.RawMessage `json:"historyCursor"`
				HistoryDamaged bool            `json:"historyDamaged"`
			} `json:"fx"`
		} `json:"_meta"`
	}
	if err = c.openWithLogin(ctx, client, method, params, &result, init.AuthMethods); err != nil {
		return client, c.abandonStart(client, err)
	}
	if result.SessionID == "" {
		result.SessionID = resume
	}
	if result.SessionID == "" {
		return client, c.abandonStart(client, errors.New("fx did not return a conversation ID"))
	}
	if err := c.takeSession(result.SessionID); err != nil {
		return client, c.abandonStart(client, err)
	}
	continueTurn := c.continueRecovery && method == "session/load"
	c.mu.Lock()
	c.sessionID = result.SessionID
	c.bindCommandSessionLocked()
	// Ready waits until an interrupted turn has been resumed or refused.
	// The handshake budget ends with this function's context; the resume
	// itself is a stoppable turn on the session context.
	c.ready = !continueTurn
	c.mode = result.Modes.Current
	c.steering = init.AgentCapabilities.Meta.FX.Steering
	c.historyPages = init.AgentCapabilities.Meta.FX.HistoryPages
	c.sessionUsage = init.AgentCapabilities.Meta.FX.SessionUsage
	if fxMeta["historyPages"] {
		c.historyDamaged = result.Meta.FX.HistoryDamaged
		if !c.historyDamaged {
			c.historyCursor = normalizeHistoryCursor(result.Meta.FX.HistoryCursor)
		}
	}
	c.images = init.AgentCapabilities.PromptCapabilities.Image
	c.files = init.AgentCapabilities.PromptCapabilities.EmbeddedContext
	c.configs = toConfigOptions(result.ConfigOptions)
	c.modes = make([]conversation.ModeOption, 0, len(result.Modes.AvailableModes))
	for _, m := range result.Modes.AvailableModes {
		c.modes = append(c.modes, conversation.ModeOption{ID: m.ID, Name: m.Name, Description: m.Description})
	}
	if option, ok := findConfigOption(c.configs, "model"); ok {
		c.model = option.CurrentValue
	}
	c.finishMessagesLocked()
	c.historyLoaded = true
	if !continueTurn {
		c.bindUnboundPausedLocked()
	}
	c.mu.Unlock()
	c.invalidate()
	if continueTurn {
		c.continueLoadedTurn(client, result.SessionID)
		c.mu.Lock()
		c.bindUnboundPausedLocked()
		if !c.closed {
			c.ready = true
		}
		c.mu.Unlock()
		c.invalidate()
	}
	c.applyInitialAdvanced(client)
	return client, nil
}

func (c *chatSession) openingBudget() time.Duration {
	if c.handshakeTimeout > 0 {
		return c.handshakeTimeout
	}
	return 20 * time.Second
}

// applyInitialAdvanced sends launch-time choices that were not already
// placed on the acp command line. fx 0.0.17 accepts --provider, --effort
// and --fast there, and those values take effect before initialize, so
// repeating them as set_config_option would apply the same choice twice.
// A live change after the session exists still uses set_config_option.
func (c *chatSession) applyInitialAdvanced(client *acp.Client) {
	c.mu.Lock()
	effort, fast, provider, sid := c.initialEffort, c.initialFast, c.initialProvider, c.sessionID
	providerArgv, effortArgv, fastArgv := c.providerArgv, c.effortArgv, c.fastArgv
	c.mu.Unlock()
	if effort == "" && fast == nil && provider == "" {
		return
	}
	type request struct{ id, value string }
	var requests []request
	if provider != "" && !providerArgv {
		requests = append(requests, request{"provider", provider})
	}
	if effort != "" && !strings.EqualFold(effort, "auto") && !effortArgv {
		requests = append(requests, request{"effort", effort})
	}
	if fast != nil && !fastArgv {
		value := "false"
		if *fast {
			value = "true"
		}
		requests = append(requests, request{"fast", value})
	}
	if len(requests) == 0 {
		return
	}
	for _, request := range requests {
		ctx, cancel := context.WithTimeout(c.handshakeCtx, c.openingBudget())
		var result struct {
			ConfigOptions []configOptionWire `json:"configOptions"`
		}
		err := client.Call(ctx, "session/set_config_option", map[string]string{"sessionId": sid, "configId": request.id, "value": request.value}, &result)
		cancel()
		c.mu.Lock()
		if err != nil {
			c.advancedProblem = err.Error()
			c.mu.Unlock()
			c.invalidate()
			continue
		}
		if len(result.ConfigOptions) > 0 {
			c.configs = toConfigOptions(result.ConfigOptions)
			if option, ok := findConfigOption(c.configs, "model"); ok {
				c.model = option.CurrentValue
			}
			if mode, ok := conversation.ModeConfig(c.configs); ok {
				c.mode = mode.CurrentValue
			}
		}
		c.applyAdvancedLocked(request.id, request.value)
		c.advancedProblem = ""
		c.mu.Unlock()
		c.invalidate()
	}
}

// publishProcess records the definite creation result under the lock, then
// announces it. The two are one publication, not two (R1): everything that
// waits for processDone reads a handle or a reason, never a "not yet".
func (c *chatSession) publishProcess(client *acp.Client, err error) {
	c.mu.Lock()
	c.client = client
	c.processErr = err
	c.mu.Unlock()
	if hook := c.publishHook; hook != nil {
		hook()
	}
	c.signalProcessReady()
}

// processResult is what a teardown acts on: the published handle, and whether
// creation failed instead. Callers must have observed processDone first.
func (c *chatSession) processResult() (*acp.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client, c.processErr
}

// abandonStart ends a start that failed while the process was alive. The
// process is handed to the one teardown owner, which closes stdin and gives fx
// its own grace to clean up; killing here would skip that (R2).
func (c *chatSession) abandonStart(client *acp.Client, err error) error {
	if client != nil {
		c.beginShutdown()
	}
	return err
}

// signalProcessReady records that the process handle exists or that creation
// failed — the point from which a close can reap, without waiting for the
// handshake RPCs (§4.2, N3).
func (c *chatSession) signalProcessReady() { c.processOnce.Do(func() { close(c.processDone) }) }

// beginShutdown schedules the one teardown. Every path that has to end the
// process — Close, a failed start, a refused protocol version — goes through
// here, so exactly one goroutine decides how the process stops (R2).
func (c *chatSession) beginShutdown() { c.shutdownOnce.Do(func() { go c.shutdown() }) }

// finishClose records the teardown's result and only then releases whoever
// waits on closedDone (§4.1). The result is written under mu, so a consumer
// that reads it after the channel closes sees a complete answer.
func (c *chatSession) finishClose(reaped bool, problem error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		if reaped || c.closeResult.reaped {
			// A real Exited is the strongest evidence there is; a bounded
			// teardown that gave up must not overwrite it with its own
			// failure (§4.1).
			c.closeResult = closeResult{reaped: true}
		} else {
			c.closeResult = closeResult{problem: problem}
		}
		confirmed := c.closeResult.reaped
		c.mu.Unlock()
		if confirmed {
			// The claim is given back before the signal, so a consumer that
			// wakes on closedDone can act on the ID at once: "reaped" and
			// "still in use" must never be true at the same time (T9, R3).
			c.releaseClaim()
		}
		close(c.closedDone)
	})
}

// releaseClaim (sessionregistry.go) gives the claim back exactly once: it is
// the hand-back that lets the next window write the same saved conversation
// (T15). finishClose calls it before signalling, so a consumer that wakes on
// closedDone can act on the ID at once.

// signalClosed records a confirmed reaping: the process is gone, or there was
// definitely none.
func (c *chatSession) signalClosed() { c.finishClose(true, nil) }

// markReaped records a real Exited observed after the bounded teardown. It
// upgrades an "unconfirmed" result, because a process that is confirmed gone
// must not keep blocking replacements on a stale reason (§4.1).
func (c *chatSession) markReaped() {
	c.mu.Lock()
	c.closeResult = closeResult{reaped: true}
	c.mu.Unlock()
	// finishClose first: whichever goroutine runs the teardown's one body
	// releases the claim and then closes the signal, in that order. Taking
	// the claim here first would let the other goroutine close the signal
	// while this one still held the claim to release (T9, R3).
	c.finishClose(true, nil)
	// If the teardown had already signalled an unconfirmed result, its body
	// is spent and this is the hand-back that ends the uncertainty.
	c.releaseClaim()
}

// CloseResult is the teardown's evidence: whether fx is confirmed gone (or was
// never created), and why that could not be established. Meaningful once
// closedDone is closed.
func (c *chatSession) CloseResult() (reaped bool, problem error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeResult.reaped, c.closeResult.problem
}

// Close stops the conversation without blocking the app loop. closedDone is
// closed by the teardown once it has a result, so a caller that waits on it
// knows the process is gone — or, if shutdown could not be confirmed,
// CloseResult says why (§4.3).
//
// The shutdown budget starts here, when the close is asked for. A handshake in
// flight is cancelled immediately so it cannot spend that budget waiting for
// an answer that will never come; it is a separate act from killing the
// process, which still gets its polite stdin-EOF grace (§4.2, N3).
func (c *chatSession) Close() {
	c.mu.Lock()
	if c.closed {
		c.clearAllQueuedLocked()
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.permission = nil
	c.permissionQueue = nil
	c.activeDelivery = nil
	c.activeSteers = nil
	c.configGen++
	configCancel := c.configCancel
	c.configCancel = nil
	c.configuring = false
	c.clearAllQueuedLocked()
	c.releaseMsgSpareLocked()
	started := c.started
	c.mu.Unlock()
	if configCancel != nil {
		configCancel()
	}
	if c.handshakeCancel != nil {
		c.handshakeCancel()
	}
	if !started {
		// The connection was never attempted, so no process can exist and a
		// caller waiting for the reaping would wait for nothing.
		c.cancel()
		c.signalProcessReady()
		c.signalClosed()
		return
	}
	c.beginShutdown()
}

// shutdown is the only goroutine that ends a process (R2). It waits for the
// creation result — which is published before processDone closes, so it reads
// a definite handle (R1) — closes stdin, gives fx its grace to cancel its own
// tools, and only then, if the budget is spent, lets the client terminate it.
func (c *chatSession) shutdown() {
	defer c.cancel()
	// One deadline covers the whole teardown: waiting for the handle, the
	// stdin-EOF grace period, termination and reaping (§4.2, N3).
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	select {
	case <-c.processDone:
	case <-ctx.Done():
		// The creation result never arrived within the budget. Report that
		// instead of claiming a reaped process.
		c.finishClose(false, fmt.Errorf("fx did not start: %w", ctx.Err()))
		return
	}
	client, _ := c.processResult()
	if client == nil {
		// Creation failed, or was refused before it began: there is
		// definitely no process, so the barrier may lift. The failure itself
		// is already the session's problem.
		c.finishClose(true, nil)
		return
	}
	if err := client.Shutdown(ctx, shutdownGrace); err != nil {
		c.finishClose(false, err)
		return
	}
	c.finishClose(true, nil)
}

// ExitProblem reports a teardown that could not confirm the fx process exited.
// It is one reading of CloseResult, kept for the callers that only ask "may a
// replacement start".
func (c *chatSession) ExitProblem() error {
	_, problem := c.CloseResult()
	return problem
}

// abandon fails a connection that was never started; used when a replacement
// must not begin.
func (c *chatSession) abandon(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	// Record the reason before closing: fail() refuses to publish anything to
	// a closed session, and this one never had a turn to end.
	c.problem = err.Error()
	c.closed = true
	c.permission = nil
	c.permissionQueue = nil
	c.activeDelivery = nil
	c.activeSteers = nil
	c.releaseMsgSpareLocked()
	c.configGen++
	configCancel := c.configCancel
	c.configCancel = nil
	c.configuring = false
	c.pauseQueuedLocked()
	c.bindUnboundPausedLocked()
	c.mu.Unlock()
	if configCancel != nil {
		configCancel()
	}
	if c.handshakeCancel != nil {
		c.handshakeCancel()
	}
	c.cancel()
	c.invalidate()
	c.signalProcessReady()
	c.signalClosed()
}

// syncMsgBufferLocked re-adopts c.messages as the backing window when it
// no longer matches msgBuf[msgHead:] — a fixture or test assigned a fresh
// slice, or an append outside appendLocked reallocated it. The exported
// transcript layout (one continuous slice) is unchanged either way.
func (c *chatSession) syncMsgBufferLocked() {
	if c.msgHead < 0 || c.msgHead > len(c.msgBuf) {
		c.msgHead = 0
	}
	if len(c.msgBuf) == 0 {
		c.msgHead = 0
		if cap(c.messages) > 0 {
			c.msgBuf = c.messages[:cap(c.messages)]
		}
		return
	}
	if unsafe.SliceData(c.messages) != unsafe.SliceData(c.msgBuf[c.msgHead:c.msgHead]) {
		c.msgBuf = c.messages[:cap(c.messages)]
		c.msgHead = 0
	}
}

// growMsgBufferLocked reallocates the transcript backing at roughly twice
// the needed size, split between head spare (prepends) and tail spare
// (appends). needed counts the rows the caller is about to add (prepend
// rows included in prepend); the existing rows land after the head spare.
func (c *chatSession) growMsgBufferLocked(needed, prepend int) {
	oldLen := len(c.messages)
	if needed < oldLen+prepend {
		needed = oldLen + prepend
	}
	// Twice the needed size, rounded up to a power of two (the size
	// classes the allocator rounds to anyway): geometric growth keeps
	// cumulative allocation linear while the rounding keeps the
	// page-count doubling ratio near 2 instead of landing just past a
	// growth boundary.
	newCap := 64
	for newCap < needed*2 {
		newCap <<= 1
	}
	dest := (newCap-needed)/2 + prepend
	buf := make([]conversation.Message, newCap)
	copy(buf[dest:dest+oldLen], c.messages)
	c.msgBuf = buf
	c.msgHead = dest
	c.messages = buf[dest : dest+oldLen]
}

// releaseMsgSpareLocked drops excess head/tail spare capacity when the
// session closes, so a retained closed session does not pin up to twice
// its transcript size. The rows themselves are kept (exact copy). Small
// spares are left alone: copying the live rows to reclaim them would
// cost more time and allocation at close than the spare is worth, and
// the retained overhead stays bounded by the threshold.
func releaseRowSpare(buf, rows []conversation.Message, head int) ([]conversation.Message, []conversation.Message, int) {
	spare := len(buf) - len(rows)
	limit := len(rows) / 2
	if limit < 1024 {
		limit = 1024
	}
	if spare <= limit {
		return buf, rows, head
	}
	exact := make([]conversation.Message, len(rows))
	copy(exact, rows)
	return exact, exact, 0
}

func (c *chatSession) releaseMsgSpareLocked() {
	c.releaseHeadPrependLocked(true)
	c.releaseStaleViewTextLocked()
	c.syncMsgBufferLocked()
	c.msgBuf, c.messages, c.msgHead = releaseRowSpare(c.msgBuf, c.messages, c.msgHead)
	c.syncViewBufferLocked()
	c.viewBuf, c.viewMessages, c.viewHead = releaseRowSpare(c.viewBuf, c.viewMessages, c.viewHead)
}

func (c *chatSession) prependHeadTextLocked(head *conversation.Message, prefix string) {
	if prefix == "" {
		return
	}
	existing := head.Text
	if c.headPrependBuf != nil &&
		c.headPrependID == head.ID &&
		len(existing) == len(c.headPrependBuf)-c.headPrependOff &&
		(len(existing) == 0 || unsafe.StringData(existing) == unsafe.SliceData(c.headPrependBuf[c.headPrependOff:])) {
		if c.headPrependOff >= len(prefix) {
			c.headPrependOff -= len(prefix)
			copy(c.headPrependBuf[c.headPrependOff:], prefix)
			head.Text = unsafe.String(unsafe.SliceData(c.headPrependBuf[c.headPrependOff:]), len(c.headPrependBuf)-c.headPrependOff)
			return
		}
		need := len(existing) + len(prefix)
		newCap := max(len(c.headPrependBuf)*2, need*2)
		buf := make([]byte, newCap)
		off := newCap - len(existing)
		copy(buf[off:], existing)
		off -= len(prefix)
		copy(buf[off:], prefix)
		c.headPrependBuf = buf
		c.headPrependOff = off
		head.Text = unsafe.String(unsafe.SliceData(buf[off:]), newCap-off)
		return
	}
	need := len(existing) + len(prefix)
	newCap := max(need*2, 4096)
	buf := make([]byte, newCap)
	off := newCap - len(existing)
	copy(buf[off:], existing)
	off -= len(prefix)
	copy(buf[off:], prefix)
	c.headPrependID = head.ID
	c.headPrependBuf = buf
	c.headPrependOff = off
	head.Text = unsafe.String(unsafe.SliceData(buf[off:]), newCap-off)
}

// releaseHeadPrependLocked drops the head-spare prepend buffer. When shrinkText
// is true, any message text still aliasing the oversized backing array is
// cloned so the unused head spare can be reclaimed without mutating published
// snapshots in place.
func (c *chatSession) releaseHeadPrependLocked(shrinkText bool) {
	if c.headPrependBuf == nil {
		c.headPrependID = 0
		c.headPrependOff = 0
		return
	}
	if shrinkText && c.headPrependOff > 0 {
		base := uintptr(unsafe.Pointer(unsafe.SliceData(c.headPrependBuf)))
		end := base + uintptr(len(c.headPrependBuf))
		aliases := func(s string) bool {
			if len(s) == 0 {
				return false
			}
			p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
			return p >= base && p < end
		}
		for i := range c.messages {
			if c.messages[i].ID == c.headPrependID {
				if aliases(c.messages[i].Text) {
					c.messages[i].Text = strings.Clone(c.messages[i].Text)
					c.markMessageDirtyLocked(i)
				}
				break
			}
		}
		for i := range c.viewMessages {
			if c.viewMessages[i].ID == c.headPrependID {
				if aliases(c.viewMessages[i].Text) {
					if c.closed {
						// No later frame can be relied on to sync the
						// row, so detach the cached view slice without
						// mutating any previously returned snapshot
						// window in place.
						c.viewBuf = nil
						c.viewMessages = nil
						c.viewHead = 0
						c.viewFullSync = true
					} else {
						// Leave the view row alone: writing it here
						// would mutate a snapshot the renderer may
						// still be drawing. The transcript row above
						// was cloned and marked dirty, so the next
						// syncViewLocked — which the snapshotForView
						// contract guarantees runs only after the
						// previous frame finished — replaces just
						// this row instead of rebuilding the whole
						// view. Remember the row so a Close with no
						// intervening frame can still drop the view's
						// reference to the released buffer.
						c.staleViewTextID = c.headPrependID
					}
				}
				break
			}
		}
	}
	c.headPrependID = 0
	c.headPrependBuf = nil
	c.headPrependOff = 0
}

// releaseStaleViewTextLocked detaches the cached view when a row's view
// text still aliases a head-prepend buffer that was released and cloned
// away from the transcript, and no frame synced the row in between. It runs
// at close, where rewriting the view row in place could mutate a snapshot
// still being drawn; dropping the session's view slice cannot. A row whose
// view text already is the transcript text (synced since) is left alone.
func (c *chatSession) releaseStaleViewTextLocked() {
	id := c.staleViewTextID
	if id == 0 {
		return
	}
	c.staleViewTextID = 0
	var msgText, viewText string
	foundMsg, foundView := false, false
	for i := range c.messages {
		if c.messages[i].ID == id {
			msgText, foundMsg = c.messages[i].Text, true
			break
		}
	}
	for i := range c.viewMessages {
		if c.viewMessages[i].ID == id {
			viewText, foundView = c.viewMessages[i].Text, true
			break
		}
	}
	if foundMsg && foundView && len(msgText) > 0 && len(viewText) > 0 &&
		unsafe.StringData(msgText) != unsafe.StringData(viewText) {
		c.viewBuf = nil
		c.viewMessages = nil
		c.viewHead = 0
		c.viewFullSync = true
	}
}

// shiftMessageRefsLocked moves references to the suffix displaced by an
// insertion. Hidden tools and unbound queued prompts use negative sentinels.
func (c *chatSession) shiftMessageRefsLocked(from, count int) {
	shift := func(index int) int {
		if index >= from {
			return index + count
		}
		return index
	}
	for k, idx := range c.byID {
		c.byID[k] = shift(idx)
	}
	if len(c.streams) > 0 {
		streams := make(map[int]*strings.Builder, len(c.streams))
		for idx, b := range c.streams {
			streams[shift(idx)] = b
		}
		c.streams = streams
	}
	if len(c.reopenedRows) > 0 {
		rows := make(map[int]struct{}, len(c.reopenedRows))
		for idx := range c.reopenedRows {
			rows[shift(idx)] = struct{}{}
		}
		c.reopenedRows = rows
	}
	for i := range c.queued {
		c.queued[i].messageIndex = shift(c.queued[i].messageIndex)
	}
	for i := range c.pausedQueued {
		c.pausedQueued[i].messageIndex = shift(c.pausedQueued[i].messageIndex)
	}
	if d := c.activeDelivery; d != nil {
		d.ref.index = shift(d.ref.index)
	}
	for _, d := range c.activeSteers {
		if d != nil {
			d.ref.index = shift(d.ref.index)
		}
	}
}

func (c *chatSession) appendLocked(role, key, text string) int {
	c.next++
	index := len(c.messages)
	c.insertMessageLocked(index, conversation.Message{ID: c.next, Version: 1, Role: role, Text: text})
	if key != "" {
		if c.byID == nil {
			c.byID = make(map[string]int)
		}
		c.byID[key] = index
	}
	return index
}

// Only a deferred remote echo can insert inside the live suffix. Older
// history has its own prepend path and never needs to move the suffix.
func (c *chatSession) insertMessageLocked(index int, row conversation.Message) {
	c.transcriptSeq++
	c.syncMsgBufferLocked()
	n := len(c.messages)
	if n == cap(c.messages) {
		c.growMsgBufferLocked(n+1, 0)
	}
	c.messages = c.msgBuf[c.msgHead : c.msgHead+n+1]
	if index < n {
		copy(c.messages[index+1:], c.messages[index:n])
		c.shiftMessageRefsLocked(index, 1)
		// Invalidate the shifted suffix without writing to a frame still
		// being rendered. syncViewLocked copies it on the next snapshot.
		if index < len(c.viewMessages) {
			c.viewMessages = c.viewMessages[:index]
		}
	}
	c.messages[index] = row
}

// appendStreamText adds one chunk to a message that is still arriving. The
// builder owns the growing buffer and Text is a view of it, so each chunk
// costs its own length rather than the whole reply. It must be called with
// c.mu held. The builder is never reset while its string is still shown:
// append-only writes leave the bytes a published string names unchanged.
func (c *chatSession) appendStreamText(index int, text string) {
	if text == "" || index < 0 || index >= len(c.messages) {
		return
	}
	b := c.streams[index]
	if b == nil && c.messages[index].Text == "" {
		// First chunk: the decoded string is already exact and immutable,
		// so publish it directly instead of copying it into a builder now
		// and cloning it back down at finishMessagesLocked. History replay
		// delivers most messages as a single chunk, so this removes one
		// builder allocation and two whole-text copies per replayed row.
		// A second chunk finds Text non-empty and seeds a builder below;
		// strings already handed to a snapshot stay valid because they
		// name immutable bytes, not the builder's buffer.
		c.messages[index].Text = text
		if c.messages[index].Role == "assistant" {
			c.messages[index].Done = false
		}
		if index < c.finishedThrough {
			// A continuation reopened a settled row (the replayed row was
			// empty, so a single chunk takes this builder-less path). The
			// finish loop starts at finishedThrough and would never settle
			// it, leaving the view permanently Done=false: track it in the
			// reopened set instead. Ordinary first chunks of a new row sit
			// at or after finishedThrough and need no entry.
			if c.reopenedRows == nil {
				c.reopenedRows = make(map[int]struct{})
			}
			c.reopenedRows[index] = struct{}{}
			c.messages[index].Done = false
		}
		c.markMessageDirtyLocked(index)
		return
	}
	if b == nil {
		b = &strings.Builder{}
		b.WriteString(c.messages[index].Text)
		if c.messages[index].Role == "assistant" {
			// Recovery can append to the last assistant row from session/load.
			// Its builder now owns the row until the next turn finishes.
			c.messages[index].Done = false
		}
		// The builder path settles through c.streams in
		// finishMessagesLocked, so a reopened-set entry from the first
		// chunk would only mark the row dirty twice.
		delete(c.reopenedRows, index)
		if c.streams == nil {
			c.streams = make(map[int]*strings.Builder)
		}
		c.streams[index] = b
	}
	b.WriteString(text)
	c.messages[index].Text = b.String()
	if index == 0 && c.headPrependBuf != nil && c.headPrependID == c.messages[0].ID {
		c.releaseHeadPrependLocked(false)
	}
	c.markMessageDirtyLocked(index)
}

// recoveryValue distinguishes a missing modelResponseRecovery key from an
// explicit null. A missing key leaves the current status alone; null clears it.
type recoveryValue struct {
	seen       bool
	clear      bool
	state      string
	attempt    int
	message    string
	cause      string
	generation *int
}

func (r *recoveryValue) UnmarshalJSON(b []byte) error {
	r.seen = true
	if string(b) == "null" {
		r.clear = true
		return nil
	}
	var body struct {
		State      string `json:"state"`
		Attempt    int    `json:"attempt"`
		Message    string `json:"message"`
		Cause      string `json:"cause"`
		Generation *int   `json:"generation"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return err
	}
	r.state = body.State
	r.attempt = body.Attempt
	r.message = body.Message
	r.cause = body.Cause
	r.generation = body.Generation
	return nil
}

func (c *chatSession) applyRecoveryLocked(r recoveryValue) {
	if c.ignoreRecovery {
		return
	}
	if r.generation != nil && *r.generation < c.turnGen {
		return
	}
	if r.clear {
		c.recovery = ""
		return
	}
	c.recovery = recoveryLabel(r.state, r.attempt, r.message)
	if r.cause != "" && c.recovery != "" {
		c.recovery += " · " + recoveryCauseLabel(r.cause)
	}
}

func recoveryCauseLabel(cause string) string {
	return strings.ReplaceAll(strings.TrimSpace(cause), "_", " ")
}

func recoveryLabel(state string, attempt int, message string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "retry", "retrying":
		if attempt > 0 {
			return fmt.Sprintf("Retrying model response · attempt %d", attempt)
		}
		return "Retrying model response…"
	case "need", "need_user":
		if strings.TrimSpace(message) != "" {
			return "Needs attention · " + strings.TrimSpace(message)
		}
		return "Needs attention"
	case "recovered":
		return "Recovered"
	default:
		if strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
		return strings.TrimSpace(state)
	}
}

func (c *chatSession) event(p acp.Packet) {
	if p.Method == "elicitation/create" {
		c.requestForm(p)
		return
	}
	if p.Method == "session/request_permission" {
		var params struct {
			SessionID string `json:"sessionId"`
			ToolCall  struct {
				Title    string          `json:"title"`
				RawInput json.RawMessage `json:"rawInput"`
			} `json:"toolCall"`
			Options []conversation.PermissionOption `json:"options"`
		}
		if json.Unmarshal(p.Params, &params) != nil {
			c.mu.Lock()
			client := c.client
			c.mu.Unlock()
			if client != nil {
				go client.Reject(p.ID)
			}
			return
		}
		c.mu.Lock()
		if c.sessionID != "" && params.SessionID != c.sessionID {
			client := c.client
			c.mu.Unlock()
			if client != nil {
				go client.Reject(p.ID)
			}
			return
		}
		request := &conversation.Permission{ID: string(p.ID), Title: params.ToolCall.Title, Detail: truncateText(string(params.ToolCall.RawInput), 8000), Options: params.Options}
		// A turn that is being cancelled answers every approval with the
		// cancelled outcome (ACP session/cancel), including one that arrives
		// after Stop. A flood past the queue bound is refused the same way
		// rather than held without limit.
		if c.closed || c.stopping || !c.enqueuePermissionLocked(request) {
			client := c.client
			c.mu.Unlock()
			if client != nil {
				go client.Respond(p.ID, permissionCancelled())
			}
			return
		}
		c.mu.Unlock()
		c.invalidate()
		return
	}
	if p.Method != "session/update" {
		if len(p.ID) > 0 {
			c.mu.Lock()
			client := c.client
			c.mu.Unlock()
			if client != nil {
				go client.Reject(p.ID)
			}
		}
		return
	}
	c.applySessionUpdate(p.Params, false)
}

// updateContent decodes sessionUpdate.content in a single JSON pass: message
// and thought chunks carry an object {"type":"text","text":"..."} decoded
// inline, while tool calls carry an array retained for toolContent.
type updateContent struct {
	hasText bool
	kind    string
	text    string
	raw     json.RawMessage
}

func (u *updateContent) UnmarshalJSON(b []byte) error {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	trimmed := b[start:end]
	if len(trimmed) == 0 || (len(trimmed) == 4 && string(trimmed) == "null") {
		return nil
	}
	if trimmed[0] == '{' {
		var obj struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		u.hasText = true
		u.kind = obj.Type
		u.text = obj.Text
		return nil
	}
	u.raw = append(u.raw[:0], trimmed...)
	return nil
}

// Historical updates are reduced on a detached session. Share text and tool
// decoding with the newest page but never replay session state or usage.
func (c *chatSession) applySessionUpdate(raw json.RawMessage, historical bool) {
	var params struct {
		SessionID string `json:"sessionId"`
		Meta      struct {
			Fx struct {
				HistoryNewestEnd bool `json:"historyNewestEnd"`
			} `json:"fx"`
		} `json:"_meta"`
		Update struct {
			Kind          string          `json:"sessionUpdate"`
			MessageID     string          `json:"messageId"`
			ToolID        string          `json:"toolCallId"`
			Name          string          `json:"name"`
			Title         string          `json:"title"`
			Status        string          `json:"status"`
			RawInput      json.RawMessage `json:"rawInput"`
			CommandResult json.RawMessage `json:"command_result"`
			Content       updateContent   `json:"content"`
			// usage_update carries provider-confirmed context usage:
			// {"sessionUpdate":"usage_update","used":N,"size":N}.
			Used              int `json:"used"`
			Size              int `json:"size"`
			AvailableCommands []struct {
				Name string `json:"name"`
			} `json:"availableCommands"`
			Commands []struct {
				Name string `json:"name"`
			} `json:"commands"`
			Meta struct {
				Fx struct {
					Tool struct {
						Internal bool `json:"internal"`
					} `json:"toolCall"`
					Recovery recoveryValue   `json:"modelResponseRecovery"`
					Steering json.RawMessage `json:"steering"`
				} `json:"fx"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return
	}
	u := params.Update
	if historical {
		switch u.Kind {
		case "agent_message_chunk", "user_message_chunk", "tool_call", "tool_call_update":
		default:
			return
		}
		if params.SessionID == "" {
			params.SessionID = c.sessionID
		}
	}
	// Pre-parse all JSON sub-payloads outside c.mu so large tool inputs, outputs,
	// diffs, shell envelopes, and steering metadata never stall frame snapshots.
	var preToolCmd string
	var preCmdFacts conversation.ShellResult
	var preCmdCommand string
	var preCmdOK bool
	var preParsedTool bool
	var preToolText string
	var preToolDiff *conversation.DiffInfo
	var preShellFacts conversation.ShellResult
	var preShellShown string
	var preShellOK bool
	var preIsSteer bool
	var preSteerReqID string

	switch u.Kind {
	case "user_message_chunk":
		if u.Content.hasText && u.Content.kind == "text" && u.Content.text != "" && len(u.Meta.Fx.Steering) > 0 {
			preIsSteer, preSteerReqID = parseSteeringMeta(u.Meta.Fx.Steering)
		}
	case "tool_call", "tool_call_update":
		if !u.Meta.Fx.Tool.Internal && (u.Kind == "tool_call" || u.ToolID != "") {
			if len(u.RawInput) > 0 {
				preToolCmd = toolCommand(u.RawInput)
			}
			if len(u.CommandResult) > 0 {
				preCmdFacts, preCmdCommand, preCmdOK = shellCommandResult(u.CommandResult)
			}
			if len(u.Content.raw) > 0 {
				parseContent := u.Kind == "tool_call" || historical
				if !parseContent {
					c.mu.Lock()
					closedOrWrong := c.closed || (c.sessionID != "" && params.SessionID != c.sessionID)
					_, hiddenTool := c.byID["hidden-tool:"+u.ToolID]
					c.mu.Unlock()
					if closedOrWrong {
						return
					}
					parseContent = !hiddenTool
				}
				if parseContent {
					preToolText, preToolDiff = toolContent(u.Content.raw)
					preParsedTool = true
					if len(preToolText) > 0 {
						trimmed := strings.TrimLeft(preToolText, " \t\r\n")
						if len(trimmed) > 0 && trimmed[0] == '{' {
							preShellFacts, preShellShown, preShellOK = shellResult(preToolText)
						}
					}
				}
			}
		}
	}

	preContentType, preContentText, preContentOK := u.Content.kind, u.Content.text, u.Content.hasText
	c.mu.Lock()
	if c.closed || (c.sessionID != "" && params.SessionID != c.sessionID) {
		c.mu.Unlock()
		return
	}
	recoveryChanged := false
	if u.Meta.Fx.Recovery.seen {
		before := c.recovery
		c.applyRecoveryLocked(u.Meta.Fx.Recovery)
		recoveryChanged = c.recovery != before
	}
	prevCount := len(c.messages)
	chatOnly := false
	switch u.Kind {
	case "available_commands_update":
		names := make([]string, 0, len(u.AvailableCommands)+len(u.Commands))
		for _, command := range u.AvailableCommands {
			names = append(names, command.Name)
		}
		for _, command := range u.Commands {
			names = append(names, command.Name)
		}
		changed := c.noteCommandsLocked(params.SessionID, names)
		c.mu.Unlock()
		if changed || recoveryChanged {
			c.invalidate()
		}
		return
	case "agent_thought_chunk":
		if preContentOK && preContentType == "text" && preContentText != "" {
			if c.thought == preContentText && !recoveryChanged {
				c.mu.Unlock()
				return
			}
			c.thought = preContentText
			chatOnly = !recoveryChanged
		} else if !recoveryChanged {
			c.mu.Unlock()
			return
		}
	case "agent_message_chunk", "user_message_chunk":
		if !preContentOK || preContentType != "text" {
			c.mu.Unlock()
			return
		}
		if u.Kind == "user_message_chunk" {
			if preContentText == "" {
				if !recoveryChanged {
					c.mu.Unlock()
					return
				}
				break
			}
			if consumed, mutated := c.matchUserEchoDetailLocked(u.MessageID, preIsSteer, preSteerReqID, preContentText); consumed {
				// A confirmed echo or overflow/conflict may have released or updated remote rows.
				if !recoveryChanged && !mutated {
					c.mu.Unlock()
					return
				}
			} else {
				c.appendRemoteUserLocked(u.MessageID, preSteerReqID, 0, preContentText)
			}
			chatOnly = !recoveryChanged && prevCount > 0
			break
		}
		var index int
		lastIdx := len(c.messages) - 1
		if lastIdx >= 0 && c.lastAssistantRowID != 0 && c.messages[lastIdx].ID == c.lastAssistantRowID && c.lastAssistantID == u.MessageID {
			index = lastIdx
		} else {
			key := "assistant:" + u.MessageID
			var ok bool
			index, ok = c.byID[key]
			if ok && index != lastIdx {
				index = c.appendLocked("assistant", key, "")
			} else if !ok {
				index = c.appendLocked("assistant", key, "")
			}
			c.lastAssistantID = u.MessageID
			c.lastAssistantRowID = c.messages[index].ID
		}
		c.appendStreamText(index, preContentText)
		chatOnly = !recoveryChanged && prevCount > 0
	case "tool_call", "tool_call_update":
		if u.Meta.Fx.Tool.Internal {
			c.byID["hidden-tool:"+u.ToolID] = -1
			c.mu.Unlock()
			return
		}
		if _, hidden := c.byID["hidden-tool:"+u.ToolID]; hidden && u.Kind == "tool_call_update" {
			c.mu.Unlock()
			return
		}
		key := "tool:" + u.ToolID
		index, ok := c.byID[key]
		if u.Kind == "tool_call" {
			delete(c.byID, "hidden-tool:"+u.ToolID)
			if u.ToolID == "" {
				// Without a wire identity, later updates cannot safely be
				// associated with this row.
				key, ok = "", false
			} else if ok && c.messages[index].Done {
				ok = false
			}
		} else if u.ToolID == "" {
			c.mu.Unlock()
			return
		}
		if !ok {
			index = c.appendLocked("tool", key, "")
		}
		m := &c.messages[index]
		if u.Kind == "tool_call" && u.Name != "" {
			m.ToolName = u.Name
		}
		if u.Title != "" {
			m.Title = u.Title
		}
		if m.Title == "" {
			m.Title = "Tool activity"
		}
		if u.Status != "" {
			m.Status = u.Status
		}
		// A shell call's arguments are the command it ran, and fx's result
		// preview never gets far enough to show it. Keep the command when
		// the call is announced, so even a running row has something to
		// show behind its chevron.
		if preToolCmd != "" {
			m.Command = preToolCmd
		}
		if u.Name == "shell" || m.Command != "" {
			if m.Shell == nil {
				m.Shell = &conversation.ShellResult{}
			}
		}
		if len(u.Content.raw) > 0 {
			var text string
			var diff *conversation.DiffInfo
			if preParsedTool {
				text, diff = preToolText, preToolDiff
			} else {
				text, diff = toolContent(u.Content.raw)
			}
			if m.Shell != nil {
				if preParsedTool {
					if preShellOK {
						facts := preShellFacts
						m.Shell = &facts
						text = preShellShown
					}
				} else if facts, shown, ok := shellResult(text); ok {
					// The envelope is fx's bookkeeping, not the payload:
					// its flags are kept, its text is dropped in favour of
					// the command (or the output it carried, if complete).
					m.Shell = &facts
					text = shown
				}
			}
			m.Text, m.Diff = text, diff
		}
		if preCmdOK {
			facts := preCmdFacts
			if m.Shell != nil {
				facts.Truncated = facts.Truncated || m.Shell.Truncated
				facts.Incomplete = facts.Incomplete || m.Shell.Incomplete
				facts.Indeterminate = facts.Indeterminate || m.Shell.Indeterminate
				if facts.Signal == "" {
					facts.Signal = m.Shell.Signal
				}
			}
			m.Shell = &facts
			if m.Command == "" {
				m.Command = preCmdCommand
			}
		}
		m.Done = m.Status == "completed" || m.Status == "failed" || m.Status == "cancelled"
		if index < c.finishedThrough {
			if m.Done {
				delete(c.reopenedRows, index)
			} else {
				if c.reopenedRows == nil {
					c.reopenedRows = make(map[int]struct{})
				}
				c.reopenedRows[index] = struct{}{}
			}
		}
		// Only a live announcement and a later completion delimit an
		// observed interval. A session/load replay can deliver both at once.
		if c.busy && !ok && u.Kind == "tool_call" && !m.Done {
			m.Started = time.Now()
		}
		if m.Done && !m.Started.IsZero() && m.Ended.IsZero() {
			m.Ended = time.Now()
		}
		c.markMessageDirtyLocked(index)
		chatOnly = !recoveryChanged && prevCount > 0
	case "session_info_update":
		// fx names the conversation. It arrives after the first turn, which
		// is what tells the rail to show this name instead of guessing from
		// the directory. In paged history loads, fx also emits an empty
		// session_info_update marked _meta.fx.historyNewestEnd to delimit the
		// newest page from late tool-title renames.
		prevNewest, prevTitle := c.historyNewestEnd, c.title
		if params.Meta.Fx.HistoryNewestEnd {
			c.historyNewestEnd = true
		}
		if title := strings.TrimSpace(u.Title); title != "" {
			c.title = title
		}
		if c.historyNewestEnd == prevNewest && c.title == prevTitle && !recoveryChanged {
			c.mu.Unlock()
			return
		}
	case "usage_update":
		// fx only sends this once the context window is known; keep the
		// last good value if a later update is missing one.
		prevUsed, prevTotal := c.contextUsed, c.contextTotal
		if u.Used > 0 {
			c.contextUsed = u.Used
		}
		if u.Size > 0 {
			c.contextTotal = u.Size
		}
		if c.contextUsed == prevUsed && c.contextTotal == prevTotal && !recoveryChanged {
			c.mu.Unlock()
			return
		}
	case "notice":
		start := 0
		if len(c.notices) >= 8 {
			start = len(c.notices) - 7
		}
		next := make([]string, 0, len(c.notices)-start+1)
		next = append(next, c.notices[start:]...)
		next = append(next, truncateText(u.Title, 8000))
		c.notices = next
		chatOnly = !recoveryChanged
	default:
		if !recoveryChanged {
			c.mu.Unlock()
			return
		}
	}
	usage := u.Kind == "usage_update"
	c.mu.Unlock()
	if usage {
		// Persist outside c.mu: writing the record must not make the next
		// frame wait for the disk.
		c.saveStats()
	}
	if chatOnly {
		c.invalidateChat()
		return
	}
	c.invalidate()
}

const (
	maxToolContentTextBytes = 128 * 1024
	toolContentTruncSuffix  = "\n… Output truncated"
)

// toolTextAccumulator computes truncateText(strings.TrimSpace(joined), limit)
// across tool content blocks without copying megabytes of text past the
// truncation window into an unbounded builder.
type toolTextAccumulator struct {
	limit         int
	started       bool
	truncated     bool
	buf           []byte
	logicalLen    int
	lastNonSpace  int
	single        string
	singleBacking int
}

func (a *toolTextAccumulator) addBlock(text string) {
	if a.truncated {
		return
	}
	if !a.started {
		trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
		if trimmed == "" {
			// Leading whitespace and the inter-block '\n' are all trimmed away.
			return
		}
		a.started = true
		if len(trimmed) <= a.limit {
			a.single = trimmed
			a.singleBacking = len(text)
			a.logicalLen = len(trimmed) + 1
			a.lastNonSpace = len(strings.TrimRightFunc(trimmed, unicode.IsSpace))
			return
		}
		a.appendChunk(trimmed)
		a.appendChunk("\n")
		return
	}
	if a.single != "" {
		a.materializeSingle(len(text))
	}
	a.appendChunk(text)
	a.appendChunk("\n")
}

func (a *toolTextAccumulator) materializeSingle(nextLen int) {
	wantCap := min(a.limit+1, len(a.single)+1+nextLen+1)
	a.buf = make([]byte, 0, wantCap)
	a.buf = append(a.buf, a.single...)
	a.buf = append(a.buf, '\n')
	a.single = ""
	a.singleBacking = 0
}

func (a *toolTextAccumulator) appendChunk(s string) {
	if a.truncated || len(s) == 0 {
		return
	}
	maxBuf := a.limit + 1
	if len(a.buf) < maxBuf {
		take := min(maxBuf-len(a.buf), len(s))
		if cap(a.buf)-len(a.buf) < take {
			nextCap := max(cap(a.buf)*2, len(a.buf)+take)
			if nextCap > maxBuf {
				nextCap = maxBuf
			}
			grown := make([]byte, len(a.buf), nextCap)
			copy(grown, a.buf)
			a.buf = grown
		}
		a.buf = append(a.buf, s[:take]...)
	}
	trimmed := strings.TrimRightFunc(s, unicode.IsSpace)
	if len(trimmed) > 0 {
		if a.logicalLen > a.limit || len(trimmed) > a.limit-a.logicalLen {
			a.truncated = true
		} else {
			a.lastNonSpace = a.logicalLen + len(trimmed)
		}
	}
	if a.logicalLen <= a.limit {
		if len(s) > a.limit-a.logicalLen {
			a.logicalLen = a.limit + 1
		} else {
			a.logicalLen += len(s)
		}
	}
}

func (a *toolTextAccumulator) finish() string {
	if !a.started {
		return ""
	}
	if a.single != "" {
		res := a.single[:a.lastNonSpace]
		if a.singleBacking-len(res) > 4096 {
			return strings.Clone(res)
		}
		return res
	}
	if !a.truncated {
		return string(a.buf[:a.lastNonSpace])
	}
	cut := a.limit
	for cut > 0 && (a.buf[cut]&0xc0) == 0x80 {
		cut--
	}
	var out strings.Builder
	out.Grow(cut + len(toolContentTruncSuffix))
	out.Write(a.buf[:cut])
	out.WriteString(toolContentTruncSuffix)
	return out.String()
}

func toolContent(raw json.RawMessage) (string, *conversation.DiffInfo) {
	var blocks []struct {
		Type                   string                      `json:"type"`
		Content                struct{ Type, Text string } `json:"content"`
		Path, OldText, NewText string
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", nil
	}
	acc := toolTextAccumulator{limit: maxToolContentTextBytes}
	var diff *conversation.DiffInfo
	diffBlocks := 0
	sectionPath := ""
	// fallbackPath is only for the all-empty diff: a zero-line block must
	// not claim the header, or the first block that actually shows lines
	// would be titled after a file it never touched (and would not trigger
	// the path marker either, since the header was already taken).
	fallbackPath := ""
	budgetFull := false
	for _, b := range blocks {
		switch {
		case b.Type == "content" && b.Content.Type == "text":
			acc.addBlock(b.Content.Text)
		case b.Type == "diff":
			// A single edit before this flattened to "path\nnewText",
			// which threw away the old text and left the user comparing
			// prose. Keep it structured so the timeline can colour it
			// (§4.2).
			if diff == nil {
				diff = &conversation.DiffInfo{}
			}
			diffBlocks++
			if diffBlocks > 8 || budgetFull || len(diff.Lines) >= workspace.MaxDiffLines {
				diff.Truncated = true
				continue
			}
			part := workspace.CompareTexts(b.OldText, b.NewText)
			if part.Truncated {
				diff.Truncated = true
			}
			if part.ComparisonSkipped {
				diff.ComparisonSkipped = true
			}
			if len(part.Lines) == 0 {
				if fallbackPath == "" && b.Path != "" {
					fallbackPath = b.Path
				}
				continue
			}
			room := workspace.MaxDiffLines - len(diff.Lines)
			needMarker := len(diff.Lines) > 0 && b.Path != "" && b.Path != sectionPath
			if needMarker && room < 2 {
				// One remaining slot cannot hold both a path marker and a diff line.
				diff.Truncated = true
				budgetFull = true
				continue
			}
			if diff.Path == "" && b.Path != "" {
				diff.Path = b.Path
			}
			if needMarker {
				diff.Lines = append(diff.Lines, workspace.DiffLine{Kind: workspace.DiffContext, Text: b.Path})
				room--
			}
			lines := part.Lines
			if len(lines) > room {
				lines = lines[:room]
				diff.Truncated = true
				budgetFull = true
			}
			diff.Lines = append(diff.Lines, lines...)
			sectionPath = b.Path
		}
	}
	// The fallback titles only a diff with no visible lines at all; once
	// lines exist the header belongs to the first block that produced
	// them, and a pathless block leaves it empty rather than borrowing
	// an empty block's path.
	if diff != nil && diff.Path == "" && len(diff.Lines) == 0 {
		diff.Path = fallbackPath
	}
	return acc.finish(), diff
}
func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && (s[limit]&0xc0) == 0x80 {
		limit--
	}
	return s[:limit] + "\n… Output truncated"
}

// promptImage is one image on a prompt, already validated: the type is the
// one its bytes really are, and the size is inside fx's limit (chrome
// refuses anything else before it reaches here). The name rides along for the
// transcript; the wire carries only the type and the bytes.
type promptImage struct {
	Name     string
	MimeType string
	Data     []byte
}

// submit reserves the turn synchronously so double-clicks cannot send
// duplicates. While a turn is running the message is steered into it (when
// fx can) or queued (when it cannot) rather than rejected: the composer must
// not go dead for the length of a turn.
//
// Images are the exception, and say so: steering takes text alone and a queued
// message carries only what was written with it, so a message with images
// waits for an idle turn instead of arriving without them (§4.4.2). A mention
// is text that named a file, so it rides along either way, with the file read
// when the message is sent.
func (c *chatSession) submit(text string, images []promptImage, mentions []promptMention) bool {
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return false
	}
	return c.send(text, images, mentions, true)
}

// send starts a turn, steers the running one, or queues the text until it
// ends. appending is false only when the text is already in the transcript
// (a queued message being delivered).
func (c *chatSession) send(text string, images []promptImage, mentions []promptMention, appending bool) bool {
	if c.producers.stopped() {
		return false
	}
	c.mu.Lock()
	if !c.ready || c.configuring || c.closed || c.forking {
		c.mu.Unlock()
		return false
	}
	if bareCompact(text, images, mentions) {
		return c.beginCommandLocked("/compact", c.compactAdvertised)
	}
	if len(images) == 0 && len(mentions) == 0 && (text == "/rename" || strings.HasPrefix(text, "/rename ")) {
		return c.beginCommandLocked(text, c.renameAdvertised)
	}
	if c.busy {
		if len(images) > 0 || !appending || c.stopping {
			c.mu.Unlock()
			return false
		}
		if c.steering && !c.compacting {
			if c.client == nil {
				c.mu.Unlock()
				return false
			}
			client, sid := c.client, c.sessionID
			delivery := c.beginSteerLocked(text)
			c.mu.Unlock()
			c.invalidate()
			go c.deliverSteer(client, sid, delivery, text, mentions)
			return true
		}
		index := c.appendLocked("user", "", text)
		c.messages[index].Done = true
		c.messages[index].Status = "queued"
		c.queued = append(c.queued, queuedPrompt{
			messageID:    c.messages[index].ID,
			messageIndex: index,
			text:         text,
			mentions:     mentions,
		})
		c.mu.Unlock()
		c.invalidate()
		return true
	}
	// The turn is a stats producer from the moment it is reserved. A quit
	// that has begun must not admit another one (Q5).
	if !c.producers.enter() {
		c.mu.Unlock()
		return false
	}
	client, sid, turnGen := c.beginTurnLocked(messageRef{}, text, images, appending)
	c.mu.Unlock()
	c.invalidate()
	go c.runTurn(client, sid, turnGen, text, images, mentions)
	return true
}

func bareCompact(text string, images []promptImage, mentions []promptMention) bool {
	return strings.TrimSpace(text) == "/compact" && len(images) == 0 && len(mentions) == 0
}

func (c *chatSession) noteCommandsLocked(sessionID string, names []string) bool {
	if sessionID != "" && c.sessionID != "" && sessionID != c.sessionID {
		return false
	}
	prevSession := c.commandSession
	prevCompact := c.compactAdvertised
	prevRename := c.renameAdvertised
	c.commandSession = sessionID
	c.compactAdvertised = false
	c.renameAdvertised = false
	for _, name := range names {
		switch strings.TrimPrefix(strings.TrimSpace(name), "/") {
		case "compact":
			c.compactAdvertised = true
		case "rename":
			c.renameAdvertised = true
		}
	}
	return c.commandSession != prevSession || c.compactAdvertised != prevCompact || c.renameAdvertised != prevRename
}

func (c *chatSession) bindCommandSessionLocked() {
	if c.commandSession != "" && c.sessionID != "" && c.commandSession != c.sessionID {
		c.compactAdvertised = false
		c.renameAdvertised = false
	}
}

// Commands share cancellation and usage accounting, without creating a
// transcript row. The palette keeps the draft, typed /rename consumes it.
func (c *chatSession) beginCommandLocked(text string, offered bool) bool {
	name, _, _ := strings.Cut(text, " ")
	switch {
	case c.busy || c.stopping || c.forking:
		c.problem = name + " waits until the session is idle."
	case !offered || c.client == nil || c.sessionID == "":
		c.problem = "This session has not offered " + name + "."
	case !c.producers.enter():
		c.mu.Unlock()
		return false
	default:
		client, sid := c.client, c.sessionID
		c.busy = true
		c.compacting = true
		c.problem = ""
		c.recovery = compactProgress
		if name == "/rename" {
			c.recovery = "Renaming session…"
		}
		c.turnGen++
		gen := c.turnGen
		c.mu.Unlock()
		c.invalidate()
		go c.runCommandTurn(client, sid, gen, text)
		return name == "/rename"
	}
	c.mu.Unlock()
	c.invalidate()
	return false
}

type promptUsage struct {
	CachedReadTokens, CachedWriteTokens, ThoughtTokens *int
	CacheReadTokens, CacheWriteTokens, ReasoningTokens *int
	InputTokens                                        int `json:"inputTokens"`
	OutputTokens                                       int `json:"outputTokens"`
}

type promptResult struct {
	StopReason string `json:"stopReason"`
	// Usage is the provider-reported total for this ACP prompt, which
	// can include several main-agent rounds. A provider that does not report token
	// counts leaves it out.
	Usage *promptUsage `json:"usage"`
}

// finishTurnLocked performs the turn-completion cleanup shared by normal
// prompts, /compact, and interrupted-turn continuations. Publication is gated
// on turnGen so a superseded completion never clears a newer turn's state.
func (c *chatSession) finishTurnLocked(turnGen int, usage *promptUsage) bool {
	if c.turnGen != turnGen {
		return false
	}
	c.busy = false
	c.compacting = false
	c.stopping = false
	c.ignoreRecovery = false
	// Displaced echo candidates proven independent by a confirmed echo
	// become their own rows before the deliveries are dropped. This must
	// run before finishMessagesLocked so the new rows settle with the turn.
	c.flushPendingEchoesLocked()
	if c.activeDelivery != nil && c.activeDelivery.turnGen == turnGen {
		c.activeDelivery = nil
	}
	c.clearSteersForTurnLocked(turnGen)
	if c.recovery == compactProgress || c.recovery == "Renaming session…" || strings.HasPrefix(c.recovery, "Retrying") {
		c.recovery = ""
	}
	c.thought = ""
	// The turn is over: fx is no longer waiting on any approval it asked for.
	c.permission = nil
	c.permissionQueue = nil
	c.finishMessagesLocked()
	c.lastUsage = usage.label()
	if usage != nil {
		// The result describes one ACP prompt, while
		// the stat is for the whole conversation.
		if usage.InputTokens > 0 {
			c.inputTokens += usage.InputTokens
		}
		if usage.OutputTokens > 0 {
			c.outputTokens += usage.OutputTokens
		}
	}
	return true
}

// turnOutcome classifies how an ACP session/prompt call ended so normal turns
// and command turns (/compact, /rename) share one queue disposition rule.
type turnOutcome int

const (
	turnSucceeded turnOutcome = iota
	turnCancelled
	turnFailed
)

func classifyTurnOutcome(err error, wasStopping bool, stopReason string) turnOutcome {
	if wasStopping || strings.EqualFold(stopReason, "cancelled") {
		return turnCancelled
	}
	if err != nil || strings.EqualFold(stopReason, "failed") || strings.EqualFold(stopReason, "refusal") {
		return turnFailed
	}
	return turnSucceeded
}

// settleQueuedAfterTurnLocked decides the queue disposition under c.mu once a
// turn or command turn finishes: closed sessions clear everything, successful
// turns reserve the oldest queued message in FIFO order, and cancelled or
// failed turns pause the queue for explicit resume or discard.
func (c *chatSession) settleQueuedAfterTurnLocked(outcome turnOutcome) (activeTurn, bool) {
	if c.closed {
		c.clearAllQueuedLocked()
		return activeTurn{}, false
	}
	if outcome == turnSucceeded {
		return c.nextQueuedLocked()
	}
	c.pauseQueuedLocked()
	return activeTurn{}, false
}

func (c *chatSession) runCommandTurn(client *acp.Client, sid string, turnGen int, text string) {
	var result promptResult
	err := client.Call(c.ctx, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    promptBlocks(text, nil, nil),
	}, &result)
	c.mu.Lock()
	wasStopping := c.stopping
	var usage *promptUsage
	if err == nil {
		usage = result.Usage
	}
	var next activeTurn
	var hasNext bool
	if c.finishTurnLocked(turnGen, usage) {
		outcome := classifyTurnOutcome(err, wasStopping, result.StopReason)
		if !c.closed {
			label := "Compact"
			if text != "/compact" {
				label = "Rename"
			}
			switch {
			case err != nil:
				c.problem = err.Error()
			case outcome == turnCancelled:
				c.problem = label + " was cancelled."
			case outcome == turnFailed:
				c.problem = label + " stopped · " + result.StopReason
			}
		}
		// A message typed while the command ran was queued behind it. Share the
		// exact terminal classification with runTurn so failed, refused,
		// cancelled, or RPC-errored commands pause the queue while successful
		// commands advance it in FIFO order under this same lock.
		next, hasNext = c.settleQueuedAfterTurnLocked(outcome)
	}
	c.mu.Unlock()
	if usage != nil {
		c.saveStats()
	}
	c.invalidate()
	if hasNext {
		// The producer slot travels with the chain, as in runTurn.
		go c.runTurn(next.client, next.sid, next.turnGen, next.prompt.text, nil, next.prompt.mentions)
		return
	}
	c.producers.exit()
}

// continueLoadedTurn resumes an interrupted turn after session/load. The
// prompt is empty: completed tool calls already arrived in the load replay,
// and the desktop does not send them again. The call is a normal busy turn
// on the session context, so Stop can cancel it and a short handshake budget
// cannot. A cancelled, failed or refused turn and an upstream "no turn"
// error are reported and not retried as a user message. The paused queue
// is not drained.
func (c *chatSession) continueLoadedTurn(client *acp.Client, sessionID string) {
	if !c.producers.enter() {
		return
	}
	defer c.producers.exit()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.busy = true
	c.stopping = false
	c.ignoreRecovery = false
	c.recovery = ""
	c.thought = ""
	c.problem = ""
	c.turnGen++
	turnGen := c.turnGen
	c.mu.Unlock()
	c.invalidate()

	var result promptResult
	err := client.Call(c.ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{},
		"_meta":     map[string]any{"fx": map[string]any{"continueRecovery": true}},
	}, &result)
	c.mu.Lock()
	wasStopping := c.stopping
	var usage *promptUsage
	if err == nil {
		usage = result.Usage
	}
	if c.finishTurnLocked(turnGen, usage) && !c.closed {
		// Share the terminal classification with ordinary and command turns:
		// a failed or refused continuation must say so instead of looking
		// like a clean finish. No failed-prompt retry is created (there is
		// no user text to resend) and the paused queue is not drained.
		switch outcome := classifyTurnOutcome(err, wasStopping, result.StopReason); {
		case err != nil:
			c.problem = "Could not continue the interrupted turn: " + err.Error()
		case outcome == turnCancelled:
			c.problem = "The interrupted turn was cancelled and was not run again."
		case outcome == turnFailed:
			c.problem = "The interrupted turn stopped · " + result.StopReason
		}
	}
	c.mu.Unlock()
	if usage != nil {
		c.saveStats()
	}
	c.invalidate()
}

// beginTurnLocked reserves the next prompt while c.mu is held, so a turn end
// and a newly typed message cannot both believe the session is idle. It also
// forgets the reply, user and tool bindings of the last turn: a new prompt is
// a new reply even if fx reuses a message or tool-call ID across prompts.
func (c *chatSession) beginTurnLocked(ref messageRef, text string, images []promptImage, appending bool) (*acp.Client, string, int) {
	c.failed = nil
	c.busy = true
	c.problem = ""
	c.turnGen++
	c.ignoreRecovery = false
	c.recovery = ""
	c.thought = ""
	c.activeSteers = nil
	clear(c.remoteUserReq)
	// Every wire-ID binding is scoped to one turn: user echoes keyed by
	// messageId (user:) or by steering requestId (user-steer:), assistant
	// and tool rows likewise. Clearing user-steer: matters when fx reuses
	// a requestId across prompts: without it the next turn's echo would
	// append to the previous turn's row. continueLoadedTurn does not call
	// beginTurnLocked, so resuming the same interrupted turn keeps its
	// bindings; new prompts and queue dequeues both pass through here.
	for key := range c.byID {
		if strings.HasPrefix(key, "user:") || strings.HasPrefix(key, "user-steer:") || strings.HasPrefix(key, "assistant:") || strings.HasPrefix(key, "tool:") || strings.HasPrefix(key, "hidden-tool:") {
			delete(c.byID, key)
		}
	}
	client, sid := c.client, c.sessionID
	if appending {
		index := c.appendLocked("user", "", text)
		c.messages[index].Done = true
		c.messages[index].Images = imageNames(images)
		ref = messageRef{id: c.messages[index].ID, index: index}
	} else if idx := c.resolveMessageLocked(ref); idx >= 0 {
		ref.index = idx
	}
	if ref.id != 0 {
		c.activeDelivery = &promptDelivery{
			ref:     ref,
			turnGen: c.turnGen,
			text:    text,
		}
	} else {
		c.activeDelivery = nil
	}
	return client, sid, c.turnGen
}

// runTurn owns one session/prompt call. When it ends, the next queued message
// is reserved under the same lock that clears busy: otherwise a message typed
// in the gap could start first, and the queued message would then be refused
// and lost even though it was already in the transcript.
func (c *chatSession) runTurn(client *acp.Client, sid string, turnGen int, text string, images []promptImage, mentions []promptMention) {
	var result promptResult
	err := client.Call(c.ctx, "session/prompt", map[string]any{"sessionId": sid, "prompt": promptBlocks(text, images, mentions)}, &result)
	c.mu.Lock()
	wasStopping := c.stopping
	var usage *promptUsage
	if err == nil {
		usage = result.Usage
	}
	var next activeTurn
	var hasNext bool
	if c.turnGen == turnGen && c.forkAfter {
		c.forkAfter = false
		if !wasStopping && err == nil && result.StopReason == "end_turn" && !c.closed {
			c.forking = true
			c.mu.Unlock()
			c.createFork(sid)
			c.mu.Lock()
			c.forking = false
		}
	}
	if c.finishTurnLocked(turnGen, usage) {
		outcome := classifyTurnOutcome(err, wasStopping, result.StopReason)
		if !c.closed {
			if outcome == turnFailed {
				c.failed = &failedPrompt{text, images, mentions}
				if err == nil {
					c.problem = "Request stopped · " + result.StopReason
				}
			}
			if err != nil {
				c.problem = err.Error()
			}
		}
		next, hasNext = c.settleQueuedAfterTurnLocked(outcome)
	}
	c.mu.Unlock()
	if usage != nil {
		c.saveStats()
	}
	c.invalidate()
	if hasNext {
		// The producer slot travels with the chain: a queued turn is still
		// the same stats producer, not a new one the drain could miss.
		go c.runTurn(next.client, next.sid, next.turnGen, next.prompt.text, nil, next.prompt.mentions)
		return
	}
	c.producers.exit()
}

// activeTurn is a queued message that has just been reserved as a prompt.
type activeTurn struct {
	client  *acp.Client
	sid     string
	turnGen int
	prompt  queuedPrompt
}

// nextQueuedLocked removes and reserves the oldest queued message. The caller
// holds c.mu, so the transcript order and the order fx receives match even if
// the UI is typing at the same moment.
func (c *chatSession) nextQueuedLocked() (activeTurn, bool) {
	if len(c.queued) == 0 {
		return activeTurn{}, false
	}
	if c.closed || !c.ready || c.client == nil {
		if !c.closed {
			c.pauseQueuedLocked()
		}
		return activeTurn{}, false
	}
	prompt := c.queued[0]
	if problem := promptOversizeProblem(prompt.text, nil, prompt.mentions); problem != "" {
		c.problem = problem
		c.pauseQueuedLocked()
		return activeTurn{}, false
	}
	c.queued[0] = queuedPrompt{}
	c.queued = c.queued[1:]
	if len(c.queued) == 0 {
		c.queued = nil
	}
	c.setMessageStatusLocked(prompt.ref(), "")
	client, sid, turnGen := c.beginTurnLocked(prompt.ref(), prompt.text, nil, false)
	return activeTurn{client: client, sid: sid, turnGen: turnGen, prompt: prompt}, true
}

// resolveMessageLocked locates ref in c.messages in O(1) for stable
// append-only transcripts while verifying the message ID so stale indices
// or synthetic fixtures still resolve safely.
func (c *chatSession) resolveMessageLocked(ref messageRef) int {
	if ref.id == 0 {
		return -1
	}
	if ref.index >= 0 && ref.index < len(c.messages) && c.messages[ref.index].ID == ref.id {
		return ref.index
	}
	if ref.id <= uint64(len(c.messages)) {
		if idx := int(ref.id - 1); c.messages[idx].ID == ref.id {
			return idx
		}
	}
	for i := len(c.messages) - 1; i >= 0; i-- {
		if c.messages[i].ID == ref.id {
			return i
		}
	}
	return -1
}

func (c *chatSession) setMessageStatusLocked(ref messageRef, status string) {
	index := c.resolveMessageLocked(ref)
	if index < 0 {
		return
	}
	if c.messages[index].Status != status {
		c.messages[index].Status = status
		c.markMessageDirtyLocked(index)
	}
}

func (c *chatSession) setMessageStatusByIDLocked(id uint64, status string) {
	c.setMessageStatusLocked(messageRef{id: id, index: -1}, status)
}

func (c *chatSession) pauseQueuedLocked() {
	if len(c.queued) == 0 {
		return
	}
	for _, item := range c.queued {
		c.setMessageStatusLocked(item.ref(), "paused")
	}
	c.pausedQueued = append(c.pausedQueued, c.queued...)
	for i := range c.queued {
		c.queued[i] = queuedPrompt{}
	}
	c.queued = nil
}

func (c *chatSession) clearAllQueuedLocked() {
	if len(c.queued) > 0 {
		releaseQueuedPrompts(c.queued)
		c.queued = nil
	}
	if len(c.pausedQueued) > 0 {
		releaseQueuedPrompts(c.pausedQueued)
		c.pausedQueued = nil
	}
}

// resumeQueued explicitly sends the paused queued messages in FIFO order.
// Queue transition, FIFO dequeue, size validation and turn reservation happen
// in one c.mu critical section so a concurrent send, stop, or close cannot
// interleave or deliver a message twice.
func (c *chatSession) resumeQueued() bool {
	if c.producers.stopped() {
		return false
	}
	c.mu.Lock()
	if len(c.pausedQueued) == 0 || !c.ready || c.busy || c.forking || c.stopping || c.configuring || c.closed || c.client == nil {
		c.mu.Unlock()
		return false
	}
	c.bindUnboundPausedLocked()
	prompt := c.pausedQueued[0]
	if problem := promptOversizeProblem(prompt.text, nil, prompt.mentions); problem != "" {
		c.problem = problem
		c.mu.Unlock()
		c.invalidate()
		return false
	}
	if !c.producers.enter() {
		c.mu.Unlock()
		return false
	}
	var rest []queuedPrompt
	if len(c.pausedQueued) > 1 {
		rest = make([]queuedPrompt, len(c.pausedQueued)-1)
		copy(rest, c.pausedQueued[1:])
		for _, item := range rest {
			c.setMessageStatusLocked(item.ref(), "queued")
		}
	}
	for i := range c.pausedQueued {
		c.pausedQueued[i] = queuedPrompt{}
	}
	c.pausedQueued = nil
	if len(rest) > 0 {
		c.queued = append(rest, c.queued...)
	}
	c.setMessageStatusLocked(prompt.ref(), "")
	client, sid, turnGen := c.beginTurnLocked(prompt.ref(), prompt.text, nil, false)
	c.mu.Unlock()
	c.invalidate()
	go c.runTurn(client, sid, turnGen, prompt.text, nil, prompt.mentions)
	return true
}

// discardQueued drops paused unsent messages and frees any @ file contents
// they carried. Sent messages and any running turn or its active queue are
// left untouched.
func (c *chatSession) discardQueued() int {
	c.mu.Lock()
	if len(c.pausedQueued) == 0 {
		c.mu.Unlock()
		return 0
	}
	dropped := len(c.pausedQueued)
	for _, item := range c.pausedQueued {
		c.setMessageStatusLocked(item.ref(), "discarded")
	}
	releaseQueuedPrompts(c.pausedQueued)
	c.pausedQueued = nil
	c.mu.Unlock()
	c.invalidate()
	return dropped
}

// promptBlocks builds the ACP prompt: the text, then one inline image block
// per attachment. The shape is measured, not guessed — fx 0.0.14 accepts
// {"type":"image","mimeType":…,"data":<base64>} and rejects anything else with
// -32602 "Invalid image prompt block" (§12.3.2).
//
// The image is left as []byte: encoding/json encodes a byte slice as a base64
// JSON string directly into its output buffer. Encoding it to a string here
// first would allocate a second full copy of every image before the writer
// even starts, which is the largest transient in a prompt with a photo.
func promptBlocks(text string, images []promptImage, mentions []promptMention) []map[string]any {
	blocks := make([]map[string]any, 0, len(images)+len(mentions)+1)
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, image := range images {
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": image.MimeType,
			"data":     image.Data,
		})
	}
	// A mention is a resource block whose text is the file, because that is
	// where fx reads a file from: the uri registers the file as a context
	// target, so the rules that apply to it come along too (§12.3.3).
	for _, mention := range mentions {
		blocks = append(blocks, map[string]any{
			"type": "resource",
			"resource": map[string]any{
				"uri":  fileURL(mention.Abs),
				"text": mention.Text,
			},
		})
	}
	return blocks
}

// fileURL is a file as fx takes it: a file:// URL of the absolute path. fx
// resolves it itself and refuses anything outside the workspace, so the path
// is the one the app already read the file from.
//
// The URI is built by net/url, not concatenated: #, ?, %, spaces and non-ASCII
// characters are all legal in a filename but carry meaning (or are invalid) in
// a URI. A Windows drive letter belongs to the path, not the authority, so it
// is given a leading slash to keep the host empty (N7).
func fileURL(path string) string {
	if path == "" {
		return ""
	}
	p := filepath.ToSlash(path)
	if isWindowsDrivePath(p) {
		// On Unix ToSlash leaves backslashes alone; a drive-letter path always
		// uses them as separators regardless of the machine running the app.
		p = "/" + strings.ReplaceAll(p, `\`, "/")
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// imageNames labels a transcript entry with what was sent with it, so the
// history reads as the message the user wrote, not as an empty bubble.
func imageNames(images []promptImage) []string {
	if len(images) == 0 {
		return nil
	}
	names := make([]string, 0, len(images))
	for _, image := range images {
		name := image.Name
		if name == "" {
			name = image.MimeType
		}
		names = append(names, name)
	}
	return names
}

func parseSteeringMeta(raw json.RawMessage) (isSteer bool, requestID string) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "false" {
		return false, ""
	}
	if trimmed == "true" {
		return true, ""
	}
	var obj struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return true, parseSteeringRequestID(obj.RequestID)
	}
	return false, ""
}

func parseSteeringRequestID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var s string
		if json.Unmarshal([]byte(trimmed), &s) == nil {
			return strings.TrimSpace(s)
		}
	}
	return trimmed
}

// matchUserEchoLocked attributes an incoming user_message_chunk to the active
// prompt delivery or an in-flight steer of the current turn when the event has
// sufficient identity to prove it echoes a local row. History replays during
// session/load have no active delivery and are never suppressed.
//
// Attribution is by remote identity, not by exclusive ownership of a
// delivery: several remote ids may tentatively prefix-match one delivery
// at once (see pendingEcho). Priority stays with explicit identity — a
// delivery's own steering requestId, then a candidate's requestId or
// messageId — and only then with starting a new tentative candidate on
// the earliest eligible delivery.
func (c *chatSession) matchUserEchoLocked(messageID string, isSteer bool, steerReqID, text string) bool {
	consumed, _ := c.matchUserEchoDetailLocked(messageID, isSteer, steerReqID, text)
	return consumed
}

func (c *chatSession) isActiveSteerLocked(target *promptDelivery) bool {
	for _, d := range c.activeSteers {
		if d != nil && d == target && d.turnGen == c.turnGen {
			return true
		}
	}
	return false
}

func (c *chatSession) findSteerDeliveryByReqLocked(reqID string) *promptDelivery {
	if reqID == "" {
		return nil
	}
	for _, d := range c.activeSteers {
		if d != nil && d.turnGen == c.turnGen && d.requestID == reqID {
			return d
		}
	}
	for _, d := range c.activeSteers {
		if d != nil && d.turnGen == c.turnGen && d.echoIndexByReq(reqID) >= 0 {
			return d
		}
	}
	return nil
}

func (c *chatSession) findPendingEchoByMessageLocked(messageID string) (*promptDelivery, int) {
	if messageID == "" {
		return nil, -1
	}
	if d := c.activeDelivery; d != nil && d.turnGen == c.turnGen {
		if i := d.echoIndexByRemote(messageID); i >= 0 {
			return d, i
		}
	}
	for _, d := range c.activeSteers {
		if d != nil && d.turnGen == c.turnGen {
			if i := d.echoIndexByRemote(messageID); i >= 0 {
				return d, i
			}
		}
	}
	return nil, -1
}

func (c *chatSession) findCompatibleSteerLocked(prefix, text string, unboundOnly bool) *promptDelivery {
	for _, emptyFirst := range []bool{true, false} {
		for _, d := range c.activeSteers {
			if d == nil || d.turnGen != c.turnGen {
				continue
			}
			if unboundOnly && d.requestID != "" {
				continue
			}
			if emptyFirst && len(d.pendingEchoes) != 0 {
				continue
			}
			if strings.HasPrefix(d.text, prefix) && strings.HasPrefix(d.text[len(prefix):], text) {
				return d
			}
		}
	}
	return nil
}

func (c *chatSession) matchUserEchoDetailLocked(messageID string, isSteer bool, steerReqID, text string) (consumed, mutated bool) {
	if text == "" {
		return false, false
	}
	reqID := ""
	if isSteer {
		reqID = steerReqID
	}

	// Resolve existing materialized bindings first, guarding against silent
	// cross-request splicing when a messageId and an explicit requestId disagree.
	matMsgIdx, matMsgOK := -1, false
	if messageID != "" {
		if i, ok := c.byID["user:"+messageID]; ok {
			matMsgIdx, matMsgOK = i, true
		}
	}
	matReqIdx, matReqOK := -1, false
	if reqID != "" {
		if i, ok := c.byID["user-steer:"+reqID]; ok {
			matReqIdx, matReqOK = i, true
		}
	}
	if matMsgOK {
		if reqID != "" {
			if matReqOK && matReqIdx != matMsgIdx {
				c.appendStreamText(matReqIdx, text)
				return true, true
			}
			if rowReq := c.remoteUserReq[c.messages[matMsgIdx].ID]; rowReq != "" && rowReq != reqID {
				messageID = ""
				matMsgOK = false
			}
		}
		if matMsgOK {
			return false, false
		}
	}

	prevD, prevIdx := c.findPendingEchoByMessageLocked(messageID)
	if matReqOK {
		if prevD != nil {
			prevE := prevD.pendingEchoes[prevIdx]
			if prevE.reqID != "" && prevE.reqID != reqID {
				c.appendStreamText(matReqIdx, text)
				return true, true
			}
			// prevE was only tentatively bound while reqID already owns a
			// materialized row. Preserve prevE's prefix at its reserved slot
			// without overwriting user-steer:reqID.
			prevD.pendingEchoes = slices.Delete(prevD.pendingEchoes, prevIdx, prevIdx+1)
			idx := c.appendRemoteUserLocked(messageID, "", prevE.rowID, prevD.text[:prevE.matchedBytes])
			c.appendStreamText(idx, text)
			return true, true
		}
		return false, false
	}

	prevCount := len(c.messages)
	consume := func(d *promptDelivery, msgID, rID string) bool {
		return c.consumeDeliveryEchoLocked(d, msgID, rID, text)
	}
	trySteers := func(msgID, rID string, eligible func(*promptDelivery) bool) bool {
		for _, d := range c.activeSteers {
			if d != nil && d.turnGen == c.turnGen && eligible(d) && consume(d, msgID, rID) {
				return true
			}
		}
		return false
	}
	routeByExplicitReq := func(msgID, rID string) bool {
		if d := c.findSteerDeliveryByReqLocked(rID); d != nil {
			return consume(d, msgID, rID)
		}
		return trySteers(msgID, rID, func(d *promptDelivery) bool { return d.requestID == "" && len(d.pendingEchoes) == 0 }) ||
			trySteers(msgID, rID, func(d *promptDelivery) bool { return d.requestID == "" })
	}

	// If messageID already has a pending candidate on some delivery of this
	// turn, reconcile its ownership before routing to a fresh delivery.
	if prevD != nil {
		prevE := prevD.pendingEchoes[prevIdx]
		if reqID != "" {
			if prevE.reqID != "" && prevE.reqID != reqID {
				// Explicit identity conflict: keep prevE on its original request
				// and route this chunk solely under reqID.
				if routeByExplicitReq("", reqID) {
					return true, len(c.messages) != prevCount
				}
				c.appendRemoteUserLocked("", reqID, 0, text)
				return true, true
			}
			if prevE.reqID == reqID {
				ok := consume(prevD, messageID, reqID)
				return ok, len(c.messages) != prevCount
			}
			// Tentative binding (prevE.reqID == ""): determine target delivery.
			targetD := c.findSteerDeliveryByReqLocked(reqID)
			if targetD == nil {
				if c.isActiveSteerLocked(prevD) && prevD.requestID == "" {
					targetD = prevD
				} else {
					prefix := prevD.text[:prevE.matchedBytes]
					targetD = c.findCompatibleSteerLocked(prefix, text, true)
				}
			}
			if targetD == prevD {
				if otherIdx := prevD.echoIndexByReq(reqID); otherIdx >= 0 && otherIdx != prevIdx {
					// Another candidate on prevD already owns reqID; materialize
					// prevE at its reserved slot without hijacking reqID.
					prevD.pendingEchoes = slices.Delete(prevD.pendingEchoes, prevIdx, prevIdx+1)
					idx := c.appendRemoteUserLocked(messageID, "", prevE.rowID, prevD.text[:prevE.matchedBytes])
					c.appendStreamText(idx, text)
					return true, true
				}
				ok := consume(prevD, messageID, reqID)
				return ok, len(c.messages) != prevCount
			}
			// Detach tentative candidate, recover its prefix from prevD, and
			// migrate to targetD or materialize at prevE.rowID.
			prevD.pendingEchoes = slices.Delete(prevD.pendingEchoes, prevIdx, prevIdx+1)
			prefix := prevD.text[:prevE.matchedBytes]
			c.migratePendingEchoLocked(targetD, prevE, prefix, messageID, reqID, text)
			return true, len(c.messages) != prevCount
		}
		if isSteer && prevD == c.activeDelivery && prevE.reqID == "" {
			prefix := prevD.text[:prevE.matchedBytes]
			targetD := c.findCompatibleSteerLocked(prefix, text, false)
			prevD.pendingEchoes = slices.Delete(prevD.pendingEchoes, prevIdx, prevIdx+1)
			c.migratePendingEchoLocked(targetD, prevE, prefix, messageID, "", text)
			return true, len(c.messages) != prevCount
		}
		ok := consume(prevD, messageID, "")
		return ok, len(c.messages) != prevCount
	}

	if reqID != "" {
		if routeByExplicitReq(messageID, reqID) {
			return true, len(c.messages) != prevCount
		}
		// If a conflicting messageID was stripped above, materialize under reqID
		// alone so the caller does not re-bind the conflicting messageID.
		if messageID == "" && matMsgIdx >= 0 {
			c.appendRemoteUserLocked("", reqID, 0, text)
			return true, true
		}
		return false, false
	}
	if isSteer {
		if trySteers(messageID, "", func(d *promptDelivery) bool { return len(d.pendingEchoes) == 0 }) {
			return true, len(c.messages) != prevCount
		}
	} else if c.activeDelivery != nil && consume(c.activeDelivery, messageID, "") {
		return true, len(c.messages) != prevCount
	}
	ok := trySteers(messageID, "", func(*promptDelivery) bool { return true })
	return ok, len(c.messages) != prevCount
}

func (c *chatSession) migratePendingEchoLocked(targetD *promptDelivery, prevE pendingEcho, prefix, messageID, reqID, text string) {
	bindReqID := reqID
	targetOK := targetD != nil && targetD.turnGen == c.turnGen
	if targetOK {
		if idx := c.resolveMessageLocked(targetD.ref); idx < 0 || c.messages[idx].Role != "user" {
			targetOK = false
		}
	}
	if targetOK && reqID != "" && targetD.echoIndexByReq(reqID) >= 0 {
		// Another candidate on targetD already owns reqID; materialize prevE
		// independently without hijacking user-steer:reqID.
		targetOK = false
		bindReqID = ""
	}
	if !targetOK || !strings.HasPrefix(targetD.text, prefix) || !strings.HasPrefix(targetD.text[len(prefix):], text) {
		idx := c.appendRemoteUserLocked(messageID, bindReqID, prevE.rowID, prefix)
		c.appendStreamText(idx, text)
		return
	}
	c.addPendingEchoLocked(targetD, messageID, reqID, len(prefix)+len(text), prevE.rowID)
}

func (c *chatSession) addPendingEchoLocked(d *promptDelivery, messageID, reqID string, matchedBytes int, rowID uint64) {
	isFull := matchedBytes == len(d.text)
	victim := -1
	if len(d.pendingEchoes) >= maxPendingEchoCandidates {
		victim = d.evictableEchoIndex(d.echoTier(reqID, matchedBytes))
		if victim < 0 {
			c.appendRemoteUserLocked(messageID, reqID, rowID, d.text[:matchedBytes])
			return
		}
	}
	if !isFull && !d.fitsEchoBudgetExcluding(matchedBytes, victim) {
		c.appendRemoteUserLocked(messageID, reqID, rowID, d.text[:matchedBytes])
		return
	}
	if victim >= 0 {
		evicted := d.pendingEchoes[victim]
		d.pendingEchoes = slices.Delete(d.pendingEchoes, victim, victim+1)
		c.materializeEchoLocked(d, evicted)
	}
	if rowID == 0 {
		c.next++
		rowID = c.next
	}
	d.pendingEchoes = append(d.pendingEchoes, pendingEcho{
		remoteID:     messageID,
		reqID:        reqID,
		matchedBytes: matchedBytes,
		rowID:        rowID,
	})
	if isFull && len(d.pendingEchoes) == 1 {
		c.confirmEchoLocked(d, 0)
	}
}

func (c *chatSession) remoteUserIndexLocked(messageID, reqID string) (int, bool) {
	if messageID != "" {
		if i, ok := c.byID["user:"+messageID]; ok {
			return i, true
		}
	}
	if reqID != "" {
		i, ok := c.byID["user-steer:"+reqID]
		return i, ok
	}
	return 0, false
}

// A tentative prefix reserves an ID, not a visible placeholder. Live rows
// following its local delivery have increasing IDs. History can get newer
// IDs too, but is always prepended before that delivery, so the backward
// scan stops within the live suffix even if pages arrived in the meantime.
func (c *chatSession) appendRemoteUserLocked(messageID, reqID string, reserved uint64, text string) int {
	idx, ok := c.remoteUserIndexLocked(messageID, reqID)
	if !ok {
		if reserved == 0 {
			idx = c.appendLocked("user", "", "")
		} else {
			idx = len(c.messages)
			for idx > 0 && c.messages[idx-1].ID > reserved {
				idx--
			}
			c.insertMessageLocked(idx, conversation.Message{ID: reserved, Version: 1, Role: "user"})
		}
	}
	// Remember both identities even if the second first appeared mid-stream.
	if messageID != "" || reqID != "" {
		if c.byID == nil {
			c.byID = make(map[string]int)
		}
		if messageID != "" {
			c.byID["user:"+messageID] = idx
		}
		if reqID != "" {
			if _, exists := c.byID["user-steer:"+reqID]; !exists {
				c.byID["user-steer:"+reqID] = idx
			}
			if c.remoteUserReq == nil {
				c.remoteUserReq = make(map[uint64]string)
			}
			rowID := c.messages[idx].ID
			if _, exists := c.remoteUserReq[rowID]; !exists {
				c.remoteUserReq[rowID] = reqID
			}
		}
	}
	c.appendStreamText(idx, text)
	return idx
}

// consumeDeliveryEchoLocked returns true if it consumed the entire chunk,
// including a chunk that proved a tentative prefix was independent.
func (c *chatSession) consumeDeliveryEchoLocked(d *promptDelivery, messageID, reqID, text string) bool {
	if d == nil || text == "" || d.turnGen != c.turnGen {
		return false
	}
	if idx := c.resolveMessageLocked(d.ref); idx < 0 || c.messages[idx].Role != "user" {
		return false
	}
	bound := -1
	if i := d.echoIndexByReq(reqID); i >= 0 {
		existing := d.pendingEchoes[i]
		if messageID == "" || existing.remoteID == "" || existing.remoteID == messageID {
			bound = i
		}
	}
	if bound < 0 {
		if i := d.echoIndexByRemote(messageID); i >= 0 {
			existing := d.pendingEchoes[i]
			if reqID == "" || existing.reqID == "" || existing.reqID == reqID {
				bound = i
			}
		}
	}
	// Some steer chunks switch from messageId to requestId alone. Only
	// bridge an unambiguous prefix for this exact request. A different
	// messageId, or a fresh complete echo, can displace the short message.
	if bound < 0 && messageID == "" && reqID != "" && d.requestID == reqID &&
		len(d.pendingEchoes) == 1 && d.pendingEchoes[0].reqID == "" &&
		d.pendingEchoes[0].remoteID != "" && text != d.text {
		bound = 0
	}
	if bound >= 0 {
		e := d.pendingEchoes[bound]
		if e.remoteID == "" {
			e.remoteID = messageID
		}
		if e.reqID == "" && reqID != "" && d.echoIndexByReq(reqID) < 0 {
			e.reqID = reqID
		}
		remaining := d.text[e.matchedBytes:]
		// A complete match is conclusive even at the byte limit. Without
		// an end delimiter, a later suffix still restores that prefix once.
		if !strings.HasPrefix(remaining, text) || (len(text) < len(remaining) && !d.fitsEchoBudget(len(text))) {
			d.pendingEchoes = slices.Delete(d.pendingEchoes, bound, bound+1)
			idx := c.materializeEchoLocked(d, e)
			c.appendStreamText(idx, text)
			return true
		}
		e.matchedBytes += len(text)
		d.pendingEchoes[bound] = e
		// A full match confirms the echo only when no other candidate
		// coexists. With several same-text candidates the attribution is
		// deferred: a suffix from any of them disambiguates, and turn
		// settlement (flush/fail/steer rejection) decides the rest.
		// Confirming here would write the earlier echo out as an
		// independent row the moment a second ID reaches the same full
		// text, duplicating it when the second ID turns out to carry the
		// suffix (C2).
		if e.matchedBytes == len(d.text) && len(d.pendingEchoes) == 1 {
			c.confirmEchoLocked(d, bound)
		}
		return true
	}
	if messageID == "" && reqID == "" && (len(d.pendingEchoes) > 0 || text != d.text) {
		return false
	}
	if !strings.HasPrefix(d.text, text) {
		return false
	}
	c.addPendingEchoLocked(d, messageID, reqID, len(text), 0)
	return true
}

func (c *chatSession) confirmEchoLocked(d *promptDelivery, chosen int) {
	if len(d.pendingEchoes) <= 1 {
		return
	}
	keep := d.pendingEchoes[chosen]
	for i, e := range d.pendingEchoes {
		if i != chosen {
			c.materializeEchoLocked(d, e)
		}
	}
	d.pendingEchoes = []pendingEcho{keep}
}

func (c *chatSession) materializeEchoLocked(d *promptDelivery, e pendingEcho) int {
	return c.appendRemoteUserLocked(e.remoteID, e.reqID, e.rowID, d.text[:e.matchedBytes])
}

// settleDeliveryEchoLocked decides echo attribution for one delivery at
// cleanup time (turn finish, connection failure, or this steer's own
// rejection): among coexisting candidates the confirmed echo is the
// complete candidate named by the delivery's explicit steering requestId
// when present, otherwise the earliest complete candidate. Every other
// candidate is an independent remote message and is materialised exactly
// once — afterwards a single candidate remains, so repeat settlement is
// a no-op. With no complete candidate nothing is materialised: a lone
// (or wholly incomplete) prefix is left swallowed, because with no
// delimiter and no confirmed echo there is no evidence it was a finished
// message rather than a cut-off echo, and materialising it on
// cancellation would duplicate the local row.
func (c *chatSession) settleDeliveryEchoLocked(d *promptDelivery) {
	if d == nil || len(d.pendingEchoes) < 2 {
		return
	}
	chosen := -1
	for i, e := range d.pendingEchoes {
		if len(d.text) == 0 || e.matchedBytes != len(d.text) {
			continue
		}
		if chosen < 0 {
			chosen = i
		}
		if d.requestID != "" && e.reqID == d.requestID {
			chosen = i
			break
		}
	}
	if chosen >= 0 {
		c.confirmEchoLocked(d, chosen)
	}
}

// flushPendingEchoesLocked settles every delivery of the current turn.
// Running it before the deliveries are dropped — in finishTurnLocked,
// fail, or per-steer rejection — makes the result independent of which
// cleanup order the transport happens to take (C1).
func (c *chatSession) flushPendingEchoesLocked() {
	deliveries := make([]*promptDelivery, 0, 1+len(c.activeSteers))
	if c.activeDelivery != nil {
		deliveries = append(deliveries, c.activeDelivery)
	}
	deliveries = append(deliveries, c.activeSteers...)
	for _, d := range deliveries {
		if d == nil || d.turnGen != c.turnGen {
			continue
		}
		c.settleDeliveryEchoLocked(d)
	}
}

func (c *chatSession) beginSteerLocked(text string) *promptDelivery {
	index := c.appendLocked("user", "", text)
	c.messages[index].Done = true
	delivery := &promptDelivery{
		ref:     messageRef{id: c.messages[index].ID, index: index},
		turnGen: c.turnGen,
		text:    text,
	}
	c.activeSteers = append(c.activeSteers, delivery)
	return delivery
}

func (c *chatSession) removeSteerDeliveryLocked(target *promptDelivery) {
	if target == nil || len(c.activeSteers) == 0 {
		return
	}
	for i, d := range c.activeSteers {
		if d == target {
			c.activeSteers = append(c.activeSteers[:i], c.activeSteers[i+1:]...)
			return
		}
	}
}

func (c *chatSession) clearSteersForTurnLocked(turnGen int) {
	if len(c.activeSteers) == 0 {
		return
	}
	kept := c.activeSteers[:0]
	for _, d := range c.activeSteers {
		if d.turnGen != turnGen {
			kept = append(kept, d)
		}
	}
	if len(kept) == 0 {
		c.activeSteers = nil
	} else {
		c.activeSteers = kept
	}
}

// steer delivers a message into a running turn. It is a separate call path
// on purpose: the turn is still owned by its own session/prompt, so this
// call must not clear busy or mark the transcript done (§8 step 7).
func (c *chatSession) steer(text string, mentions []promptMention) bool {
	c.mu.Lock()
	if !c.ready || !c.busy || c.stopping || !c.steering || c.closed || c.client == nil {
		c.mu.Unlock()
		return false
	}
	client, sid := c.client, c.sessionID
	delivery := c.beginSteerLocked(text)
	c.mu.Unlock()
	c.invalidate()
	go c.deliverSteer(client, sid, delivery, text, mentions)
	return true
}

func (c *chatSession) deliverSteer(client *acp.Client, sid string, delivery *promptDelivery, text string, mentions []promptMention) {
	params := map[string]any{
		"sessionId": sid,
		"prompt":    promptBlocks(text, nil, mentions),
		"_meta":     map[string]any{"fx": map[string]bool{"steer": true}},
	}
	var result json.RawMessage
	err := client.CallWithID(c.ctx, "session/prompt", params, &result, func(id string) {
		c.mu.Lock()
		if delivery != nil && c.turnGen == delivery.turnGen {
			delivery.requestID = id
		}
		c.mu.Unlock()
	})
	if err != nil {
		// The turn itself is still running; report the failure without
		// ending it, so the user can decide to stop or retry. The failure
		// belongs to this delivery's turn, though: the main prompt may
		// already have ended and a new turn begun while this call was in
		// flight. Only a delivery that is still registered for the
		// current turnGen of a live session may publish to the shared
		// problem (or, by it, appear to fail the new turn). A late
		// failure is recorded on its own transcript row instead, so the
		// feedback survives without overwriting the current turn's
		// problem, approvals, queue or busy state.
		c.mu.Lock()
		current := false
		if delivery != nil && !c.closed && c.sessionID == sid && delivery.turnGen == c.turnGen {
			for _, d := range c.activeSteers {
				if d == delivery {
					current = true
					break
				}
			}
		}
		// Settle this steer's echo candidates before dropping it, but
		// only while it is still the current turn's registered delivery:
		// a late rejection must not touch a newer turn, and settlement
		// at the steer's own turn finish already ran in that case (C1).
		if current {
			c.settleDeliveryEchoLocked(delivery)
		}
		c.removeSteerDeliveryLocked(delivery)
		if !c.closed && c.sessionID == sid {
			if current {
				c.problem = err.Error()
			}
			if delivery != nil {
				if idx := c.resolveMessageLocked(delivery.ref); idx >= 0 && c.messages[idx].Status == "" {
					c.messages[idx].Status = "failed"
					c.markMessageDirtyLocked(idx)
				}
			}
		}
		c.mu.Unlock()
		c.invalidate()
	}
}

// queue holds a message typed while a turn is running and fx cannot steer.
// It is shown in the transcript immediately and delivered when the turn ends.
func (c *chatSession) queue(text string, mentions []promptMention) bool {
	c.mu.Lock()
	if !c.ready || !c.busy || c.stopping || c.closed {
		c.mu.Unlock()
		return false
	}
	index := c.appendLocked("user", "", text)
	c.messages[index].Done = true
	c.messages[index].Status = "queued"
	c.queued = append(c.queued, queuedPrompt{
		messageID:    c.messages[index].ID,
		messageIndex: index,
		text:         text,
		mentions:     mentions,
	})
	c.mu.Unlock()
	c.invalidate()
	return true
}
func (c *chatSession) stopTurn() {
	c.mu.Lock()
	if !c.busy || c.forking || c.stopping || c.client == nil {
		c.mu.Unlock()
		return
	}
	c.stopping = true
	c.ignoreRecovery = true
	c.recovery = ""
	c.thought = ""
	c.pauseQueuedLocked()
	client, sid := c.client, c.sessionID
	// ACP: after session/cancel the client answers every pending
	// session/request_permission with the cancelled outcome. An agent that
	// waits for those answers before it resolves the prompt would otherwise
	// never end the turn, and Stop is disabled while stopping.
	forms := map[string]bool{}
	if c.permission != nil {
		forms[c.permission.ID] = len(c.permission.Questions) > 0
	}
	for _, r := range c.permissionQueue {
		forms[r.ID] = len(r.Questions) > 0
	}
	pending := c.takePermissionsLocked()
	c.mu.Unlock()
	c.invalidate()
	go func() {
		if err := client.Notify("session/cancel", map[string]string{"sessionId": sid}); err != nil {
			c.fail(err)
			return
		}
		for _, id := range pending {
			response := permissionCancelled()
			if forms[id] {
				response = map[string]any{"action": "cancel"}
			}
			if err := client.Respond(json.RawMessage(id), response); err != nil {
				c.fail(err)
				return
			}
		}
	}()
}

// maxPendingPermissions bounds the approvals held behind the one on screen.
const maxPendingPermissions = 64

// permissionCancelled is the ACP outcome for an approval the user did not
// get to answer because the turn was cancelled.
func permissionCancelled() map[string]any {
	return map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}
}

// enqueuePermissionLocked shows request, or holds it behind the approval that
// is already on screen. A request that repeats a pending id replaces that
// entry: one id is answered once. It reports false when the queue is full
// and the request is a new one, which the caller then has to answer itself.
func (c *chatSession) enqueuePermissionLocked(request *conversation.Permission) bool {
	if c.permission == nil {
		c.permission = request
		return true
	}
	if c.permission.ID == request.ID {
		c.permission = request
		return true
	}
	for i, queued := range c.permissionQueue {
		if queued.ID == request.ID {
			c.permissionQueue[i] = request
			return true
		}
	}
	if len(c.permissionQueue) >= maxPendingPermissions {
		return false
	}
	c.permissionQueue = append(c.permissionQueue, request)
	return true
}

// takePermissionsLocked removes every pending approval and returns their
// request ids, the shown one first.
func (c *chatSession) takePermissionsLocked() []string {
	var ids []string
	if c.permission != nil {
		ids = append(ids, c.permission.ID)
	}
	for _, queued := range c.permissionQueue {
		ids = append(ids, queued.ID)
	}
	c.permission = nil
	c.permissionQueue = nil
	return ids
}
func (c *chatSession) choosePermission(requestID, option string) {
	c.mu.Lock()
	p := c.permission
	if c.closed || c.stopping || p == nil || len(p.Questions) > 0 || p.ID != requestID || c.client == nil {
		c.mu.Unlock()
		return
	}
	valid := false
	for _, o := range p.Options {
		if o.ID == option {
			valid = true
		}
	}
	if !valid {
		c.mu.Unlock()
		return
	}
	client := c.client
	c.popPermissionLocked()
	c.mu.Unlock()
	c.invalidate()
	go func() {
		if err := client.Respond(json.RawMessage(requestID), map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": option}}); err != nil {
			c.fail(err)
		}
	}()
}

// isCancelledRPCError reports whether err is ACP JSON-RPC -32800 (Request
// cancelled) or a local context cancellation of a config option call.
func isCancelledRPCError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var rpcErr *acp.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == -32800
}

// Retire the entire batch before cancelling the in-flight request. Its reply
// must never overwrite the next selection, even if it crossed the cancellation.
func (c *chatSession) cancelConfig() bool {
	c.mu.Lock()
	if !c.configuring || c.closed || c.client == nil {
		c.mu.Unlock()
		return false
	}
	c.configGen++
	cancel := c.configCancel
	c.configuring = false
	c.configCancel = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.invalidate()
	return true
}

// setConfig changes one session option by its fx config id. The mode and the
// model go through here too: fx answers with the refreshed option set, which
// is the only way the model list follows a provider switch, since no
// session/update carries config changes (§12.3).
func (c *chatSession) setConfig(configID, value string) {
	c.mu.Lock()
	mode, hasMode := conversation.ModeConfig(c.configs)
	activeMode := c.busy && hasMode && mode.ID == configID
	if (c.busy && !activeMode) || c.stopping || c.forking || c.configuring || c.closed || !c.ready || c.client == nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, 20*time.Second)
	c.configGen++
	gen := c.configGen
	c.configuring = true
	c.configCancel = cancel
	client, sid := c.client, c.sessionID
	c.mu.Unlock()
	c.invalidate()
	advanced := configID == "effort" || configID == "fast" || configID == "ultrafast"
	go func() {
		defer cancel()
		var result struct {
			ConfigOptions []configOptionWire `json:"configOptions"`
		}
		var err error
		if activeMode {
			err = client.Call(ctx, "session/set_mode", map[string]string{"sessionId": sid, "modeId": value}, nil)
		} else {
			err = client.CallCancelable(ctx, "session/set_config_option", map[string]string{"sessionId": sid, "configId": configID, "value": value}, &result)
		}
		if err != nil {
			c.mu.Lock()
			if c.closed || c.configGen != gen {
				c.mu.Unlock()
				return
			}
			if isCancelledRPCError(err) {
				c.configuring = false
				c.configCancel = nil
				c.mu.Unlock()
				c.invalidate()
				return
			}
			if activeMode {
				c.problem = err.Error()
				c.configuring = false
				c.configCancel = nil
				c.mu.Unlock()
				c.invalidate()
				return
			}
			if advanced {
				// An unsupported reasoning level is a setting problem, not a
				// dead connection. Keep the conversation usable and show the
				// rejection on the advanced settings panel.
				c.advancedProblem = err.Error()
				c.configuring = false
				c.configCancel = nil
				c.mu.Unlock()
				c.invalidate()
				return
			}
			c.configCancel = nil
			c.mu.Unlock()
			c.fail(err)
			return
		}
		c.mu.Lock()
		if c.closed || c.configGen != gen {
			c.mu.Unlock()
			return
		}
		if len(result.ConfigOptions) > 0 {
			c.configs = toConfigOptions(result.ConfigOptions)
		} else if !advanced {
			// fx accepted the change without echoing the list. Record it
			// locally rather than claiming nothing happened.
			c.applyConfig(configID, value)
		}
		if advanced {
			c.applyAdvancedLocked(configID, value)
			c.advancedProblem = ""
		}
		if mode, ok := conversation.ModeConfig(c.configs); ok {
			c.mode = mode.CurrentValue
		}
		if option, ok := findConfigOption(c.configs, "model"); ok {
			c.model = option.CurrentValue
		}
		c.configuring = false
		c.configCancel = nil
		c.mu.Unlock()
		c.invalidate()
	}()
}

// setAdvanced applies the model-dependent settings as one configuration
// change. fx takes one id per call, so the calls are sequential; configuring
// stays true for the whole batch and a rejection is shown without closing the
// conversation.
func (c *chatSession) setAdvanced(effort string, fast, ultra bool) {
	c.mu.Lock()
	if c.busy || c.forking || c.configuring || c.closed || !c.ready || c.client == nil {
		c.mu.Unlock()
		return
	}
	batchCtx, batchCancel := context.WithCancel(c.ctx)
	c.configGen++
	gen := c.configGen
	c.configuring = true
	c.configCancel = batchCancel
	client, sid := c.client, c.sessionID
	c.mu.Unlock()
	c.invalidate()
	go func() {
		defer batchCancel()
		type request struct{ id, value string }
		requests := []request{
			{"effort", effort},
			{"fast", fmt.Sprintf("%t", fast)},
			{"ultrafast", fmt.Sprintf("%t", ultra)},
		}
		var problem string
		for _, request := range requests {
			if request.id == "effort" && strings.TrimSpace(request.value) == "" {
				continue
			}
			c.mu.Lock()
			if c.closed || c.configGen != gen {
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()
			ctx, cancel := context.WithTimeout(batchCtx, 20*time.Second)
			var result struct {
				ConfigOptions []configOptionWire `json:"configOptions"`
			}
			err := client.CallCancelable(ctx, "session/set_config_option", map[string]string{"sessionId": sid, "configId": request.id, "value": request.value}, &result)
			cancel()
			c.mu.Lock()
			if c.closed || c.configGen != gen {
				c.mu.Unlock()
				return
			}
			if err != nil {
				if isCancelledRPCError(err) {
					c.configuring = false
					c.configCancel = nil
					c.mu.Unlock()
					c.invalidate()
					return
				}
				problem = err.Error()
				c.mu.Unlock()
				continue
			}
			if len(result.ConfigOptions) > 0 {
				c.configs = toConfigOptions(result.ConfigOptions)
				if option, ok := findConfigOption(c.configs, "model"); ok {
					c.model = option.CurrentValue
				}
				if mode, ok := conversation.ModeConfig(c.configs); ok {
					c.mode = mode.CurrentValue
				}
			}
			c.applyAdvancedLocked(request.id, request.value)
			c.mu.Unlock()
		}
		c.mu.Lock()
		if c.closed || c.configGen != gen {
			c.mu.Unlock()
			return
		}
		c.advancedProblem = problem
		c.configuring = false
		c.configCancel = nil
		c.mu.Unlock()
		c.invalidate()
	}()
}

// applyAdvancedLocked records a model-dependent setting the user changed.
// The caller holds c.mu.
func (c *chatSession) applyAdvancedLocked(configID, value string) {
	switch configID {
	case "effort":
		c.effort = value
	case "fast":
		c.fast = value == "true" || value == "on"
	case "ultrafast":
		c.ultra = value == "true" || value == "on"
	}
}

// applyConfig records a locally accepted value on the option it belongs to.
// The caller holds c.mu.
func (c *chatSession) applyConfig(configID, value string) {
	var next []conversation.ConfigOption
	for i := range c.configs {
		if c.configs[i].ID == configID && c.configs[i].CurrentValue != value {
			if next == nil {
				next = append([]conversation.ConfigOption(nil), c.configs...)
			}
			next[i].CurrentValue = value
		}
	}
	if next != nil {
		c.configs = next
	}
}
