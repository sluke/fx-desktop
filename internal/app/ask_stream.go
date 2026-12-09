package app

import (
	"encoding/json"
	"fmt"
	"strings"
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

type askToolProgress struct {
	name  string
	state string
}

type askStreamDecoder struct {
	session   string
	model     string
	result    fxAskResult
	sawResult bool
	tools     map[string]*askToolProgress
	order     []string
}

func newAskStreamDecoder() *askStreamDecoder {
	return &askStreamDecoder{tools: map[string]*askToolProgress{}}
}

// askToolTerminal is the status fx put on tool_end. An empty status stays
// the older "done" word. The word is bounded so a huge status cannot grow
// the progress line.
func askToolTerminal(status string) string {
	status = strings.TrimSpace(status)
	if status == "" {
		return "done"
	}
	if len(status) > 32 {
		return status[:32]
	}
	return status
}

func (d *askStreamDecoder) feed(line string) bool {
	var ev askStreamEvent
	if json.Unmarshal([]byte(line), &ev) != nil || ev.Type == "" {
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
	case "tool_start", "tool_end":
		id := ev.CallID
		if id == "" {
			id = ev.ToolCallID
		}
		if id == "" {
			id = ev.Name
		}
		if id == "" {
			return true
		}
		tool := d.tools[id]
		if tool == nil {
			tool = &askToolProgress{}
			d.tools[id] = tool
			d.order = append(d.order, id)
		}
		if ev.Name != "" {
			tool.name = ev.Name
		}
		if tool.name == "" {
			tool.name = id
		}
		if ev.Type == "tool_end" {
			tool.state = askToolTerminal(ev.Status)
		} else if tool.state == "" {
			tool.state = "running"
		}
	case "result":
		d.sawResult = true
		d.result = ev.fxAskResult
	default:
		// A newer fx may add event types. They are not a protocol failure.
	}
	return true
}

func (d *askStreamDecoder) finish() (fxAskResult, bool, string) {
	if d.result.SessionID == "" {
		d.result.SessionID = d.session
	}
	if d.result.Model == "" {
		d.result.Model = d.model
	}
	parts := make([]string, 0, len(d.order))
	for _, id := range d.order {
		tool := d.tools[id]
		parts = append(parts, tool.name+" "+tool.state)
	}
	return d.result, d.sawResult, strings.Join(parts, " · ")
}

// resolveAskStream decodes a finished --stream-events capture. Confirmed
// events are kept when the run is cancelled, times out, or ends without a
// result. A partial last line is not a result. SIGTERM recovery belongs to
// a run fx actually checkpointed; this decoder does not invent one.
func resolveAskStream(streams fxStreams, noSave bool) askOutcome {
	o := askOutcome{text: streams.stdout, stderr: streams.stderr, runErr: streams.err, stream: true}
	dec := newAskStreamDecoder()
	rest := streams.stdout
	malformed := 0
	for {
		line, next, more := cutStreamLine(rest)
		rest = next
		if strings.TrimSpace(line) == "" && !more {
			break
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !dec.feed(line) {
			if more {
				malformed++
			} else {
				o.notes = append(o.notes, "fx ask stream ended on a partial line.")
			}
		}
		if !more {
			break
		}
	}
	if malformed > 0 {
		o.notes = append(o.notes, "fx ask stream skipped a malformed line.")
	}
	result, saw, progress := dec.finish()
	o.result = result
	o.parsed = saw
	o.missingResult = !saw
	o.toolProgress = progress
	if saw && result.ExitCode != 0 {
		o.notes = append(o.notes, fmt.Sprintf("fx ask result exit_code %d.", result.ExitCode))
	}
	if noSave {
		o.notes = append(o.notes, "This run was not saved.")
	}
	if streams.stdoutTruncated && !saw {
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

func cutStreamLine(text string) (line, rest string, more bool) {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return strings.TrimRight(text[:i], "\r"), text[i+1:], true
	}
	return text, "", false
}

// askStreamLineProgress is the one-line status published while events are
// still arriving. Only a tool event updates it, so a result line does not
// wipe the newest tool state. Publishes are already merged by the stream sink.
func askStreamLineProgress(line string) string {
	dec := newAskStreamDecoder()
	if !dec.feed(strings.TrimSpace(line)) {
		return ""
	}
	_, _, progress := dec.finish()
	return progress
}
