package app

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

	maxAskToolNameBytes   = 64
	maxAskToolStatusBytes = 32
	maxAskToolIDBytes     = 256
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

type askStreamDecoder struct {
	session   string
	model     string
	result    fxAskResult
	sawResult bool

	totalTools     int
	activeCount    int
	completedCount int
	failedCount    int
	evictedActive  int

	active      map[string]*list.Element
	activeOrder list.List
	recent      []askToolEntry

	progressDirty  bool
	cachedProgress string
}

func newAskStreamDecoder() *askStreamDecoder {
	return &askStreamDecoder{active: make(map[string]*list.Element, 8)}
}

// askToolTerminal is the status fx put on tool_end. An empty status stays
// the older "done" word. The word is bounded so a huge status cannot grow
// the progress line.
func askToolTerminal(status string) string {
	status = strings.TrimSpace(status)
	if status == "" {
		return "done"
	}
	return boundUTF8(status, maxAskToolStatusBytes)
}

func askToolName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	return boundUTF8(name, maxAskToolNameBytes)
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
	// If this call already reached a terminal state in our recent window, do
	// not revert it back to running on a duplicate or out-of-order tool_start.
	if idx := d.findRecent(id); idx >= 0 && d.recent[idx].state != "running" {
		if name != "" && name != d.recent[idx].name {
			d.recent[idx].name = name
			d.progressDirty = true
		}
		return
	}
	if name == "" {
		name = askToolName(id)
	}
	entry := askToolEntry{id: id, name: name, state: "running"}
	d.totalTools++
	d.activeCount++
	d.active[id] = d.activeOrder.PushBack(entry)
	if len(d.active) > maxAskTrackedTools {
		oldest := d.activeOrder.Remove(d.activeOrder.Front()).(askToolEntry)
		delete(d.active, oldest.id)
		d.evictedActive++
	}
	d.upsertRecent(entry)
	d.progressDirty = true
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
		d.activeCount--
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
		d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
		d.progressDirty = true
		return
	}

	if idx := d.findRecent(id); idx >= 0 {
		prev := d.recent[idx]
		if name == "" {
			name = prev.name
		}
		if prev.state == "running" {
			// Running entry was evicted from d.active under high cardinality.
			if d.evictedActive > 0 {
				d.evictedActive--
			}
			if d.activeCount > 0 {
				d.activeCount--
			}
			if failed {
				d.failedCount++
			} else {
				d.completedCount++
			}
		} else if prev.failed != failed {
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
		d.upsertRecent(askToolEntry{id: id, name: name, state: state, failed: failed})
		d.progressDirty = true
		return
	}

	if name == "" {
		name = askToolName(id)
	}
	if d.evictedActive > 0 {
		d.evictedActive--
		if d.activeCount > 0 {
			d.activeCount--
		}
	} else {
		d.totalTools++
	}
	if failed {
		d.failedCount++
	} else {
		d.completedCount++
	}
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
	writeCount(d.activeCount, "running")
	writeCount(d.completedCount, "done")
	writeCount(d.failedCount, "failed")
	b.WriteByte(')')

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
}

// askStreamSink reads `fx ask --stream-events` stdout as complete JSONL frames.
// Raw capture, protocol frame size, and throttled UI progress each have their
// own budget: filling the raw capture never hides a later result frame, and a
// frame larger than frameLimit is drained cleanly instead of growing memory.
type askStreamSink struct {
	mu sync.Mutex

	capture      bytes.Buffer
	captureLimit int
	truncated    bool

	frameLimit     int
	frameBuf       []byte
	frameOversized bool
	frameWasResult bool

	dec             *askStreamDecoder
	malformed       int
	partialTail     bool
	oversizedFrames int
	oversizedResult bool

	onProgress  func(string)
	lastEmit    time.Time
	published   string
	pendingEmit bool
}

func newAskStreamSink(captureLimit, frameLimit int, onProgress func(string)) *askStreamSink {
	if frameLimit <= 0 {
		frameLimit = maxAskResultFrame
	}
	return &askStreamSink{
		captureLimit: captureLimit,
		frameLimit:   frameLimit,
		dec:          newAskStreamDecoder(),
		onProgress:   onProgress,
	}
}

func (s *askStreamSink) Write(p []byte) (int, error) {
	n := len(p)
	s.mu.Lock()
	if s.captureLimit > 0 {
		room := s.captureLimit - s.capture.Len()
		captured := p
		if room < len(p) {
			s.truncated = true
			captured = p[:max(0, room)]
		}
		_, _ = s.capture.Write(captured)
	}

	var fireProgress string
	data := p
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			s.appendFrameBytes(data)
			break
		}
		s.appendFrameBytes(data[:idx])
		if note := s.completeFrameLocked(true); note != "" {
			fireProgress = note
		}
		data = data[idx+1:]
	}
	onProgress := s.onProgress
	s.mu.Unlock()

	if fireProgress != "" && onProgress != nil {
		onProgress(fireProgress)
	}
	return n, nil
}

func (s *askStreamSink) appendFrameBytes(chunk []byte) {
	if len(chunk) == 0 || s.frameOversized {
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

func (s *askStreamSink) markFrameOversizedLocked(extra []byte) {
	s.frameOversized = true
	if !s.frameWasResult {
		// Inspect only a small head of the frame to recognize oversized result
		// frames without allocating or retaining the rest of the payload.
		var head [256]byte
		copied := copy(head[:], s.frameBuf)
		if copied < len(head) {
			copied += copy(head[copied:], extra)
		}
		s.frameWasResult = looksLikeResultFrame(head[:copied])
	}
	s.frameBuf = nil
}

func looksLikeResultFrame(prefix []byte) bool {
	return bytes.Contains(prefix, []byte(`"type":"result"`)) || bytes.Contains(prefix, []byte(`"type": "result"`))
}

// completeFrameLocked processes the accumulated frame. endedWithNewline is true
// for newline-delimited frames and false at EOF.
func (s *askStreamSink) completeFrameLocked(endedWithNewline bool) string {
	if s.frameOversized {
		s.oversizedFrames++
		if s.frameWasResult {
			s.oversizedResult = true
		}
		s.frameOversized = false
		s.frameWasResult = false
		s.frameBuf = s.frameBuf[:0]
		return ""
	}
	frame := bytes.TrimSuffix(s.frameBuf, []byte{'\r'})
	if len(frame) > s.frameLimit {
		s.markFrameOversizedLocked(nil)
		s.oversizedFrames++
		if s.frameWasResult {
			s.oversizedResult = true
		}
		s.frameOversized = false
		s.frameWasResult = false
		return ""
	}
	trimmed := bytes.TrimSpace(frame)
	defer func() {
		// Release unusually large backing buffers once the frame is decoded.
		if cap(s.frameBuf) > 64<<10 {
			s.frameBuf = nil
		} else {
			s.frameBuf = s.frameBuf[:0]
		}
	}()
	if len(trimmed) == 0 {
		return ""
	}
	prevDirty := s.dec.progressDirty
	sawBefore := s.dec.sawResult
	if !s.dec.feedBytes(trimmed) {
		if endedWithNewline {
			s.malformed++
		} else {
			s.partialTail = true
		}
		return ""
	}
	if s.onProgress == nil {
		return ""
	}
	// Publish immediately on a result frame (so the final tool status reaches
	// the UI without waiting for process teardown), or on tool state changes
	// once the throttle interval has elapsed. Never format progress before the
	// throttle check passes.
	resultArrived := s.dec.sawResult && !sawBefore
	toolChanged := s.dec.progressDirty && !prevDirty
	if toolChanged {
		s.pendingEmit = true
	}
	if !s.pendingEmit && !resultArrived {
		return ""
	}
	if !resultArrived && !s.lastEmit.IsZero() && time.Since(s.lastEmit) < progressInterval {
		return ""
	}
	note := s.dec.progressSummary()
	s.pendingEmit = false
	if note == "" || note == s.published {
		return ""
	}
	s.published = note
	s.lastEmit = time.Now()
	return note
}

// finish flushes any trailing bytes at EOF, publishes the final tool summary
// once if anything was held back by throttling, and returns the decoded state.
func (s *askStreamSink) finish() *askStreamSnapshot {
	s.mu.Lock()
	var fireProgress string
	if s.frameOversized || len(s.frameBuf) > 0 {
		fireProgress = s.completeFrameLocked(false)
	}
	result, saw, progress := s.dec.finish()
	if s.onProgress != nil && progress != "" && progress != s.published {
		s.published = progress
		s.pendingEmit = false
		s.lastEmit = time.Now()
		fireProgress = progress
	}
	onProgress := s.onProgress
	snap := &askStreamSnapshot{
		result:          result,
		sawResult:       saw,
		toolProgress:    progress,
		malformed:       s.malformed,
		partialTail:     s.partialTail,
		oversizedFrames: s.oversizedFrames,
		oversizedResult: s.oversizedResult,
	}
	s.mu.Unlock()

	if fireProgress != "" && onProgress != nil {
		onProgress(fireProgress)
	}
	return snap
}

func (s *askStreamSink) captured() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.capture.String()), s.truncated
}

// resolveAskStream decodes a finished --stream-events capture. When streams
// carries a live single-pass snapshot from askStreamSink, it is used directly
// without re-decoding stdout. Confirmed events are kept when the run is
// cancelled, times out, or ends without a result. A partial last line is not a
// result. SIGTERM recovery belongs to a run fx actually checkpointed; this
// decoder does not invent one.
func resolveAskStream(streams fxStreams, noSave bool) askOutcome {
	o := askOutcome{text: streams.stdout, stderr: streams.stderr, runErr: streams.err, stream: true}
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
	if snap.sawResult && snap.result.ExitCode != 0 {
		o.notes = append(o.notes, fmt.Sprintf("fx ask result exit_code %d.", snap.result.ExitCode))
	}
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
	if streams.canceled {
		o.notes = append(o.notes, "fx ask was cancelled before it finished.")
	}
	if streams.timedOut {
		o.notes = append(o.notes, "fx ask timed out before it finished.")
	}
	return o
}
