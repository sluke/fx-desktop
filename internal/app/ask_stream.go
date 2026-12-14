package app

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// maxAskResultFrame bounds a single JSONL frame from `fx ask --stream-events`.
	// Frames larger than this are drained to the next newline and recorded as
	// oversized so memory stays bounded without losing subsequent frames.
	maxAskResultFrame = 1 << 20

	// maxAskVisibleTools caps the number of individual tools formatted in a
	// progress summary. Runs within this bound keep every tool in arrival order.
	maxAskVisibleTools = 4

	// maxAskTrackedTools bounds the map of currently active tool calls so even
	// thousands of unclosed tool_start events stay O(1) in live memory.
	maxAskTrackedTools = 256

	// maxAskTerminalTools bounds the FIFO index of completed tool call IDs so
	// repeated or late frames stay idempotent even after a call leaves the
	// 4-entry display window, while keeping memory O(1).
	maxAskTerminalTools = 256

	// maxAskSeenToolIDs bounds the separate hash summary of every tool ID
	// ever started (or seen end-only). It is deliberately much larger
	// than the terminal detail index: a replayed start for a call whose
	// terminal detail was evicted is still recognized as a duplicate
	// instead of inflating the exact count. Past this many distinct IDs
	// the summary itself evicts, and new starts fall back to the
	// untracked uncertainty notice.
	maxAskSeenToolIDs = 8192

	maxAskToolNameBytes   = 64
	maxAskToolStatusBytes = 32
	maxAskToolIDBytes     = 256

	// askFrameHeadBytes bounds the prefix retained to classify an
	// oversized frame. The rest of an oversized frame is drained, never
	// buffered, so classification memory stays fixed regardless of frame
	// size or how the writes are split.
	askFrameHeadBytes = 4096
)

// askStreamEvent is one JSONL record from `fx ask --stream-events`.
// Unknown types are ignored. stderr is never parsed as an event.
type askStreamEvent struct {
	fxAskResult
	Type       string `json:"type"`
	ToolCallID string `json:"tool_call_id"`
	CallID     string `json:"call_id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
}

type askToolEntry struct {
	id     string
	name   string
	state  string
	failed bool
}

type askTerminalTool struct {
	name   string
	state  string
	failed bool
}

type askStreamDecoder struct {
	session   string
	model     string
	result    fxAskResult
	sawResult bool

	totalTools           int
	completedCount       int
	failedCount          int
	toolCountsIncomplete bool

	active          map[string]*list.Element
	activeOrder     list.List
	terminal        map[string]askTerminalTool
	terminalRing    []string
	terminalHead    int
	terminalEvicted bool
	// seen/seenRing summarize tool IDs ever started, independent of the
	// bounded terminal detail above (see maxAskSeenToolIDs).
	seen        map[uint64]struct{}
	seenRing    []uint64
	seenHead    int
	seenEvicted bool
	recent      []askToolEntry

	progressDirty  bool
	cachedProgress string
}

func newAskStreamDecoder() *askStreamDecoder {
	return &askStreamDecoder{active: make(map[string]*list.Element, 8)}
}

// detachedBounded returns the bounded form of value, cloned when the
// value arrived inside a far larger string (e.g. a short name padded
// with 128 KiB of spaces in the JSON frame). TrimSpace and boundUTF8
// both return substrings that share the original backing; retaining
// one in active/terminal/recent state would pin the whole frame-sized
// allocation for the life of the decoder. Normal short inputs keep the
// zero-copy path, and the already-cloning truncation path is untouched.
func detachedBounded(original, trimmed string, maxBytes int) string {
	bounded := boundUTF8(trimmed, maxBytes)
	if len(trimmed) <= maxBytes && len(original) > 8*len(trimmed) && len(original) > 256 {
		return strings.Clone(bounded)
	}
	return bounded
}

// askToolTerminal is the status fx put on tool_end. An empty status stays
// the older "done" word. The word is bounded so a huge status cannot grow
// the progress line.
func askToolTerminal(status string) string {
	trimmed := strings.TrimSpace(status)
	if trimmed == "" {
		return "done"
	}
	return detachedBounded(status, trimmed, maxAskToolStatusBytes)
}

func askToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	return detachedBounded(name, trimmed, maxAskToolNameBytes)
}

func askToolIsFailure(state, errText string) bool {
	if strings.TrimSpace(errText) != "" {
		return true
	}
	low := strings.ToLower(state)
	return strings.Contains(low, "fail") || strings.Contains(low, "error") || strings.Contains(low, "cancel") || strings.Contains(low, "timeout") || strings.Contains(low, "timed_out")
}

func boundUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		return ""
	}
	return strings.Clone(s[:cut])
}

func (d *askStreamDecoder) feedBytes(line []byte) bool {
	var ev askStreamEvent
	if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
		return false
	}
	switch ev.Type {
	case "turn_start":
		if ev.SessionID != "" {
			d.session = ev.SessionID
		}
		if ev.Model != "" {
			d.model = ev.Model
		}
	case "tool_start":
		d.noteToolStart(ev)
	case "tool_end":
		d.noteToolEnd(ev)
	case "result":
		d.sawResult = true
		d.result = ev.fxAskResult
	default:
		// A newer fx may add event types. They are not a protocol failure.
	}
	return true
}

func askToolID(ev askStreamEvent) string {
	id := ev.CallID
	if id == "" {
		id = ev.ToolCallID
	}
	if id == "" {
		id = ev.Name
	}
	if len(id) > maxAskToolIDBytes {
		return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(id)))
	}
	return id
}

func seenToolHash(id string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return h.Sum64()
}

func (d *askStreamDecoder) hasSeenTool(id string) bool {
	if d.seen == nil {
		return false
	}
	_, ok := d.seen[seenToolHash(id)]
	return ok
}

func (d *askStreamDecoder) recordSeenTool(id string) {
	h := seenToolHash(id)
	if d.seen == nil {
		d.seen = make(map[uint64]struct{}, 16)
	}
	if _, ok := d.seen[h]; ok {
		return
	}
	if len(d.seenRing) < maxAskSeenToolIDs {
		d.seenRing = append(d.seenRing, h)
	} else {
		delete(d.seen, d.seenRing[d.seenHead])
		d.seenRing[d.seenHead] = h
		d.seenHead = (d.seenHead + 1) % maxAskSeenToolIDs
		d.seenEvicted = true
	}
	d.seen[h] = struct{}{}
}

func (d *askStreamDecoder) noteToolStart(ev askStreamEvent) {
	id := askToolID(ev)
	if id == "" {
		return
	}
	name := askToolName(ev.Name)
	if active := d.active[id]; active != nil {
		entry := active.Value.(askToolEntry)
		if name != "" && name != entry.name {
			entry.name = name
			active.Value = entry
			d.upsertRecent(entry)
			d.progressDirty = true
		}
		return
	}
	// If this call already reached a terminal state in our bounded terminal
	// index, do not revert it back to running on a duplicate or late tool_start.
	if prev, ok := d.terminal[id]; ok {
		if name != "" && name != prev.name {
			prev.name = name
			d.terminal[id] = prev
			if idx := d.findRecent(id); idx >= 0 {
				d.recent[idx].name = name
				d.progressDirty = true
			}
		}
		return
	}
	// A start replayed after its terminal detail was evicted is still a
	// duplicate while the bounded ID summary remembers it: do not count
	// it again or resurrect it as running. Beyond the summary's range a
	// new ID cannot be distinguished from such a replay, so keep the
	// count but surface the uncertainty instead of an exact total.
	if d.hasSeenTool(id) {
		return
	}
	if d.seenEvicted {
		d.toolCountsIncomplete = true
	}
	if name == "" {
		name = askToolName(id)
	}
	entry := askToolEntry{id: id, name: name, state: "running"}
	d.recordSeenTool(id)
	d.totalTools++
	d.active[id] = d.activeOrder.PushBack(entry)
	if len(d.active) > maxAskTrackedTools {
		oldest := d.activeOrder.Remove(d.activeOrder.Front()).(askToolEntry)
		delete(d.active, oldest.id)
		d.toolCountsIncomplete = true
	}
	d.upsertRecent(entry)
	d.progressDirty = true
}

func (d *askStreamDecoder) recordTerminal(id string, entry askTerminalTool) {
	if d.terminal == nil {
		d.terminal = make(map[string]askTerminalTool, 16)
	}
	if _, exists := d.terminal[id]; exists {
		d.terminal[id] = entry
		return
	}
	if len(d.terminalRing) < maxAskTerminalTools {
		d.terminalRing = append(d.terminalRing, id)
	} else {
		evicted := d.terminalRing[d.terminalHead]
		delete(d.terminal, evicted)
		d.terminalRing[d.terminalHead] = id
		d.terminalHead = (d.terminalHead + 1) % maxAskTerminalTools
		d.terminalEvicted = true
	}
	d.terminal[id] = entry
}

func (d *askStreamDecoder) noteToolEnd(ev askStreamEvent) {
	id := askToolID(ev)
	if id == "" {
		return
	}
	name := askToolName(ev.Name)
	state := askToolTerminal(ev.Status)
	failed := askToolIsFailure(state, ev.Error)

	if active := d.active[id]; active != nil {
		entry := d.activeOrder.Remove(active).(askToolEntry)
		delete(d.active, id)
		if name == "" {
			name = entry.name
		}
		if name == "" {
			name = askToolName(id)
		}
		if failed {
			d.failedCount++
		} else {
			d.completedCount++
		}
		d.recordTerminal(id, askTerminalTool{name: name, state: state, failed: failed})
		d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
		d.progressDirty = true
		return
	}

	if prev, ok := d.terminal[id]; ok {
		if name == "" {
			name = prev.name
		}
		if prev.failed != failed {
			if failed {
				if d.completedCount > 0 {
					d.completedCount--
				}
				d.failedCount++
			} else {
				if d.failedCount > 0 {
					d.failedCount--
				}
				d.completedCount++
			}
		}
		changed := prev.name != name || prev.state != state || prev.failed != failed
		if changed {
			d.terminal[id] = askTerminalTool{name: name, state: state, failed: failed}
			d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
			d.progressDirty = true
		}
		return
	}

	if idx := d.findRecent(id); idx >= 0 && d.recent[idx].state == "running" {
		// The recent display row still identifies this call after active eviction.
		prev := d.recent[idx]
		if name == "" {
			name = prev.name
		}
		if failed {
			d.failedCount++
		} else {
			d.completedCount++
		}
		d.recordTerminal(id, askTerminalTool{name: name, state: state, failed: failed})
		d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
		d.progressDirty = true
		return
	}

	if name == "" {
		name = askToolName(id)
	}
	// An unmatched end after terminal eviction could be either a genuine
	// end-only call or a duplicate for an evicted ID; surface uncertainty
	// instead of reporting an inflated exact count.
	if d.terminalEvicted {
		d.toolCountsIncomplete = true
	} else {
		d.totalTools++
		if failed {
			d.failedCount++
		} else {
			d.completedCount++
		}
	}
	d.recordSeenTool(id)
	d.recordTerminal(id, askTerminalTool{name: name, state: state, failed: failed})
	d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
	d.progressDirty = true
}

func (d *askStreamDecoder) findRecent(id string) int {
	for i := range d.recent {
		if d.recent[i].id == id {
			return i
		}
	}
	return -1
}

func (d *askStreamDecoder) upsertRecent(entry askToolEntry) {
	if idx := d.findRecent(entry.id); idx >= 0 {
		if d.totalTools <= maxAskVisibleTools {
			d.recent[idx] = entry
			return
		}
		copy(d.recent[idx:], d.recent[idx+1:])
		d.recent[len(d.recent)-1] = entry
		return
	}
	if len(d.recent) < maxAskVisibleTools {
		d.recent = append(d.recent, entry)
		return
	}
	copy(d.recent, d.recent[1:])
	d.recent[len(d.recent)-1] = entry
}

func (d *askStreamDecoder) progressSummary() string {
	if d.totalTools == 0 {
		return ""
	}
	if !d.progressDirty {
		return d.cachedProgress
	}
	d.progressDirty = false

	var b strings.Builder
	if d.totalTools <= maxAskVisibleTools {
		for i, entry := range d.recent {
			if i > 0 {
				b.WriteString(" · ")
			}
			b.WriteString(entry.name)
			b.WriteByte(' ')
			b.WriteString(entry.state)
		}
		d.cachedProgress = b.String()
		return d.cachedProgress
	}

	if d.toolCountsIncomplete {
		b.WriteString("Some tool activity is untracked")
	} else {
		fmt.Fprintf(&b, "%d tools (", d.totalTools)
		wroteCount := false
		writeCount := func(n int, label string) {
			if n <= 0 {
				return
			}
			if wroteCount {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%d %s", n, label)
			wroteCount = true
		}
		writeCount(len(d.active), "running")
		writeCount(d.completedCount, "done")
		writeCount(d.failedCount, "failed")
		b.WriteByte(')')
	}

	// Build a bounded list of up to maxAskVisibleTools entries: always include
	// the newest active tool (if any) so a long-running call is never hidden by
	// later completions, plus the newest updates from recent (so the very last
	// update is always visible).
	var shown [maxAskVisibleTools]askToolEntry
	shownLen := 0
	addShown := func(entry askToolEntry) {
		if shownLen >= maxAskVisibleTools {
			return
		}
		for i := 0; i < shownLen; i++ {
			if shown[i].id == entry.id {
				return
			}
		}
		shown[shownLen] = entry
		shownLen++
	}
	if len(d.recent) > 0 {
		// Reserve a slot for the latest active tool if it is not already in recent.
		if latest := d.activeOrder.Back(); latest != nil {
			entry := latest.Value.(askToolEntry)
			if d.findRecent(entry.id) < 0 {
				addShown(entry)
			}
		}
		// Fill remaining slots with the newest recent entries in chronological order.
		slots := maxAskVisibleTools - shownLen
		start := len(d.recent) - slots
		if start < 0 {
			start = 0
		}
		for i := start; i < len(d.recent); i++ {
			addShown(d.recent[i])
		}
	}
	for i := 0; i < shownLen; i++ {
		b.WriteString(" · ")
		b.WriteString(shown[i].name)
		b.WriteByte(' ')
		b.WriteString(shown[i].state)
	}
	d.cachedProgress = b.String()
	return d.cachedProgress
}

func (d *askStreamDecoder) finish() (fxAskResult, bool, string) {
	if d.result.SessionID == "" {
		d.result.SessionID = d.session
	}
	if d.result.Model == "" {
		d.result.Model = d.model
	}
	return d.result, d.sawResult, d.progressSummary()
}

// askStreamSnapshot is the single-pass decoded state produced while reading
// `fx ask --stream-events` stdout. Keeping it on fxStreams avoids re-decoding
// stdout after the process exits and preserves results that arrive after the
// bounded raw capture prefix is full.
type askStreamSnapshot struct {
	result          fxAskResult
	sawResult       bool
	toolProgress    string
	malformed       int
	partialTail     bool
	oversizedFrames int
	oversizedResult bool
	// oversizedUnknown records an oversized frame whose top-level type
	// could not be determined within the retained prefix. It is distinct
	// from a frame known to be a result or known not to be one.
	oversizedUnknown bool
	stdoutTruncated  bool
}

// askStreamSink reads `fx ask --stream-events` stdout as complete JSONL frames.
// The stdout byte count, protocol frame size, and throttled UI progress each
// have their own budget: exceeding the byte budget never hides a result, and a
// frame larger than frameLimit is drained cleanly instead of growing memory.
type askStreamSink struct {
	mu sync.Mutex

	stdoutRemaining int
	stdoutTruncated bool

	frameLimit     int
	frameBuf       []byte
	frameHead      []byte
	frameOversized bool
	frameWasResult bool
	frameUnknown   bool

	dec              *askStreamDecoder
	malformed        int
	partialTail      bool
	oversizedFrames  int
	oversizedResult  bool
	oversizedUnknown bool

	onProgress    func(string)
	lastEmit      time.Time
	progressNote  string
	progressTimer *time.Timer
	// Serializes delivery from stdout, the timer, and finish. Callbacks run
	// outside mu and always pick up the latest staged note.
	progressDeliveryMu sync.Mutex
	deliveredProgress  string
}

func newAskStreamSink(stdoutLimit, frameLimit int, onProgress func(string)) *askStreamSink {
	if frameLimit <= 0 {
		frameLimit = maxAskResultFrame
	}
	if stdoutLimit <= 0 {
		stdoutLimit = -1
	}
	return &askStreamSink{
		stdoutRemaining: stdoutLimit,
		frameLimit:      frameLimit,
		dec:             newAskStreamDecoder(),
		onProgress:      onProgress,
	}
}

func (s *askStreamSink) Write(p []byte) (int, error) {
	n := len(p)
	s.mu.Lock()
	if s.stdoutRemaining >= 0 {
		if n > s.stdoutRemaining {
			s.stdoutRemaining = 0
			s.stdoutTruncated = true
		} else {
			s.stdoutRemaining -= n
		}
	}

	previousNote := s.progressNote
	data := p
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			s.appendFrameBytes(data)
			break
		}
		segment := data[:idx]
		// Zero-copy fast path: a whole frame contained in this write and
		// within the frame limit is decoded straight from the caller's
		// buffer instead of being copied into frameBuf first. The JSON
		// decoder copies every string it retains, so nothing in the
		// decoder aliases p after Write returns. Frames spanning writes
		// keep the buffered path below.
		if len(s.frameBuf) == 0 && !s.frameOversized && len(segment) <= s.frameLimit+1 {
			s.completeFrameBytesLocked(segment, true)
		} else {
			s.appendFrameBytes(segment)
			s.completeFrameLocked(true)
		}
		data = data[idx+1:]
	}
	progressChanged := previousNote != s.progressNote
	s.mu.Unlock()

	if progressChanged {
		s.deliverProgress()
	}
	return n, nil
}

func (s *askStreamSink) appendFrameBytes(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if s.frameOversized {
		// Drain to the newline without buffering, but keep capturing
		// the bounded head so a type field that starts past the frame
		// limit in a later write is still classified correctly.
		if len(s.frameHead) < askFrameHeadBytes {
			n := min(len(chunk), askFrameHeadBytes-len(s.frameHead))
			s.frameHead = append(s.frameHead, chunk[:n]...)
		}
		return
	}
	// Allow one extra byte before newline for a trailing '\r' in CRLF so a
	// frame whose exact JSON payload is frameLimit bytes is not rejected.
	if len(s.frameBuf)+len(chunk) > s.frameLimit+1 {
		s.markFrameOversizedLocked(chunk)
		return
	}
	s.frameBuf = append(s.frameBuf, chunk...)
}

// markFrameOversizedLocked switches the current frame to draining. The
// classification head starts from the bytes already buffered (the frame
// prefix up to the limit) plus the overflowing chunk, then keeps
// capturing while draining until the bound — so the prefix is contiguous
// no matter how the writes were split, and frames that never oversize
// pay no head allocation at all.
func (s *askStreamSink) markFrameOversizedLocked(extra []byte) {
	if s.frameOversized {
		return
	}
	s.frameOversized = true
	s.frameHead = append(s.frameHead[:0], s.frameBuf...)
	if len(s.frameHead) < askFrameHeadBytes && len(extra) > 0 {
		n := min(len(extra), askFrameHeadBytes-len(s.frameHead))
		s.frameHead = append(s.frameHead, extra[:n]...)
	}
	switch classifyFrameHead(s.frameHead) {
	case frameKindResult:
		s.frameWasResult = true
	case frameKindOther:
		// A top-level type other than "result": known not a result.
	default:
		s.frameUnknown = true
	}
	s.frameBuf = nil
}

// reclassifyFrameLocked retries an undecided classification from the full
// captured head at frame end: drained chunks may have completed a type
// field that was cut off when the frame went oversized.
func (s *askStreamSink) reclassifyFrameLocked() {
	if !s.frameUnknown {
		return
	}
	switch classifyFrameHead(s.frameHead) {
	case frameKindResult:
		s.frameWasResult = true
		s.frameUnknown = false
	case frameKindOther:
		s.frameUnknown = false
	}
}

type frameKind int

const (
	frameKindUnknown frameKind = iota
	frameKindResult
	frameKindOther
)

// classifyFrameHead recognizes the top-level "type" field within a bounded
// prefix using a JSON token stream, so spacing, escapes, field order and
// nested objects named "type" cannot confuse it the way a substring search
// over the head could. Anything not decidable from the prefix — the field
// sits past it, a string is cut off, the head is not an object — is
// frameKindUnknown rather than a guess.
func classifyFrameHead(prefix []byte) frameKind {
	dec := json.NewDecoder(bytes.NewReader(prefix))
	tok, err := dec.Token()
	if err != nil {
		return frameKindUnknown
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return frameKindUnknown
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return frameKindUnknown
		}
		key, ok := kt.(string)
		if !ok {
			return frameKindUnknown
		}
		if key == "type" {
			vt, err := dec.Token()
			if err != nil {
				return frameKindUnknown
			}
			if s, ok := vt.(string); ok && s == "result" {
				return frameKindResult
			}
			return frameKindOther
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return frameKindUnknown
		}
	}
	if _, err := dec.Token(); err != nil {
		return frameKindUnknown
	}
	return frameKindOther
}

// completeFrameLocked processes the accumulated frame. endedWithNewline is true
// for newline-delimited frames and false at EOF.
func (s *askStreamSink) completeFrameLocked(endedWithNewline bool) {
	if s.frameOversized {
		s.reclassifyFrameLocked()
		s.oversizedFrames++
		if s.frameWasResult {
			s.oversizedResult = true
		}
		if s.frameUnknown {
			s.oversizedUnknown = true
		}
		s.frameOversized = false
		s.frameWasResult = false
		s.frameUnknown = false
		s.frameBuf = s.frameBuf[:0]
		s.frameHead = s.frameHead[:0]
		return
	}
	frame := bytes.TrimSuffix(s.frameBuf, []byte{'\r'})
	if len(frame) > s.frameLimit {
		s.markFrameOversizedLocked(nil)
		s.reclassifyFrameLocked()
		s.oversizedFrames++
		if s.frameWasResult {
			s.oversizedResult = true
		}
		if s.frameUnknown {
			s.oversizedUnknown = true
		}
		s.frameOversized = false
		s.frameWasResult = false
		s.frameUnknown = false
		s.frameHead = s.frameHead[:0]
		return
	}
	trimmed := bytes.TrimSpace(frame)
	defer func() {
		// Release unusually large backing buffers once the frame is decoded.
		if cap(s.frameBuf) > 64<<10 {
			s.frameBuf = nil
		} else {
			s.frameBuf = s.frameBuf[:0]
		}
		s.frameHead = s.frameHead[:0]
	}()
	s.feedFrameLocked(trimmed, endedWithNewline)
}

// completeFrameBytesLocked processes a complete frame that arrived in a
// single write without copying it into frameBuf. endedWithNewline mirrors
// completeFrameLocked.
func (s *askStreamSink) completeFrameBytesLocked(frame []byte, endedWithNewline bool) {
	frame = bytes.TrimSuffix(frame, []byte{'\r'})
	if len(frame) > s.frameLimit {
		s.oversizedFrames++
		switch classifyFrameHead(frame[:min(len(frame), askFrameHeadBytes)]) {
		case frameKindResult:
			s.oversizedResult = true
		case frameKindOther:
		default:
			s.oversizedUnknown = true
		}
		return
	}
	s.feedFrameLocked(bytes.TrimSpace(frame), endedWithNewline)
}

// feedFrameLocked decodes one complete, limit-sized frame and stages any
// progress note. Shared by the buffered and zero-copy completion paths.
func (s *askStreamSink) feedFrameLocked(trimmed []byte, endedWithNewline bool) {
	if len(trimmed) == 0 {
		return
	}
	sawBefore := s.dec.sawResult
	if !s.dec.feedBytes(trimmed) {
		if endedWithNewline {
			s.malformed++
		} else {
			s.partialTail = true
		}
		return
	}
	if s.onProgress == nil {
		return
	}
	resultArrived := s.dec.sawResult && !sawBefore
	if !resultArrived && !s.dec.progressDirty {
		return
	}
	remaining := time.Until(s.lastEmit.Add(progressInterval))
	if resultArrived || remaining <= 0 {
		s.stopProgressTimerLocked()
		s.stageProgressLocked(s.dec.progressSummary())
	} else if s.progressTimer == nil {
		s.scheduleProgressLocked(remaining)
	}
}

func (s *askStreamSink) scheduleProgressLocked(delay time.Duration) {
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		if s.progressTimer != timer {
			s.mu.Unlock()
			return
		}
		s.progressTimer = nil
		s.stageProgressLocked(s.dec.progressSummary())
		s.mu.Unlock()
		s.deliverProgress()
	})
	s.progressTimer = timer
}

func (s *askStreamSink) stopProgressTimerLocked() {
	if s.progressTimer != nil {
		s.progressTimer.Stop()
		s.progressTimer = nil
	}
}

func (s *askStreamSink) stageProgressLocked(note string) {
	if note != "" && note != s.progressNote {
		s.progressNote = note
		s.lastEmit = time.Now()
	}
}

func (s *askStreamSink) deliverProgress() {
	s.progressDeliveryMu.Lock()
	defer s.progressDeliveryMu.Unlock()
	s.mu.Lock()
	note := s.progressNote
	s.mu.Unlock()
	if note != "" && note != s.deliveredProgress {
		s.deliveredProgress = note
		s.onProgress(note)
	}
}

// finish flushes any trailing bytes at EOF, publishes the final tool summary
// once if anything was held back by throttling, and returns the decoded state.
func (s *askStreamSink) finish() *askStreamSnapshot {
	s.mu.Lock()
	if s.frameOversized || len(s.frameBuf) > 0 {
		s.completeFrameLocked(false)
	}
	s.stopProgressTimerLocked()
	result, saw, progress := s.dec.finish()
	s.stageProgressLocked(progress)
	snap := &askStreamSnapshot{
		result:           result,
		sawResult:        saw,
		toolProgress:     progress,
		malformed:        s.malformed,
		partialTail:      s.partialTail,
		oversizedFrames:  s.oversizedFrames,
		oversizedResult:  s.oversizedResult,
		oversizedUnknown: s.oversizedUnknown,
		stdoutTruncated:  s.stdoutTruncated,
	}
	s.mu.Unlock()

	if s.onProgress != nil {
		s.deliverProgress()
	}
	return snap
}

// resolveAskStream decodes a finished --stream-events capture. When streams
// carries a live single-pass snapshot from askStreamSink, it is used directly
// without re-decoding stdout. Confirmed events are kept when the run is
// cancelled, times out, or ends without a result. A partial last line is not a
// result. SIGTERM recovery belongs to a run fx actually checkpointed; this
// decoder does not invent one.
func resolveAskStream(streams fxStreams, noSave bool) askOutcome {
	o := askOutcomeFromStreams(streams, true)
	snap := streams.askStream
	if snap == nil {
		sink := newAskStreamSink(0, maxAskResultFrame, nil)
		_, _ = sink.Write([]byte(streams.stdout))
		snap = sink.finish()
	}
	if snap.malformed > 0 {
		o.notes = append(o.notes, "fx ask stream skipped a malformed line.")
	}
	if snap.partialTail {
		o.notes = append(o.notes, "fx ask stream ended on a partial line.")
	}
	if snap.oversizedFrames > 0 {
		if snap.oversizedResult || !snap.sawResult {
			o.truncated = true
			o.notes = append(o.notes, "fx ask result frame exceeded the size limit; the answer is incomplete.")
		} else {
			o.notes = append(o.notes, "fx ask stream skipped an oversized frame.")
		}
	}
	o.result = snap.result
	o.parsed = snap.sawResult
	o.missingResult = !snap.sawResult
	o.toolProgress = snap.toolProgress
	appendResultExitCodeNote(&o)
	if noSave {
		o.notes = append(o.notes, "This run was not saved.")
	}
	if streams.stdoutTruncated && !snap.sawResult && !o.truncated {
		o.truncated = true
		o.notes = append(o.notes, "fx ask output exceeded the capture limit; the answer is incomplete.")
	}
	if streams.stderrTruncated {
		o.notes = append(o.notes, "fx ask diagnostics were truncated.")
	}
	if streams.incomplete {
		o.notes = append(o.notes, incompleteOutput{}.Error())
	}
	if streams.canceled {
		o.notes = append(o.notes, "fx ask was cancelled before it finished.")
	}
	if streams.timedOut {
		o.notes = append(o.notes, "fx ask timed out before it finished.")
	}
	return o
}
