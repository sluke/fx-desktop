package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxbin"
)

func TestAskArgsSelectsStreamEventsForTheNonInteractivePath(t *testing.T) {
	req := chrome.AskRequest{Prompt: "hello", Access: "auto"}
	old, err := askArgsFor(req, false)
	if err != nil || !containsArg(old, "--json") || containsArg(old, "--stream-events") {
		t.Fatalf("old args = %v, %v", old, err)
	}
	next, err := askArgsFor(req, true)
	if err != nil || !containsArg(next, "--stream-events") || containsArg(next, "--json") {
		t.Fatalf("stream args = %v, %v", next, err)
	}
	req.Access = "ask"
	interactive, err := askArgsFor(req, true)
	if err != nil || !containsArg(interactive, "--json") || containsArg(interactive, "--stream-events") {
		t.Fatalf("interactive args = %v, %v", interactive, err)
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestAskStreamEventsKeepConfirmedFacts(t *testing.T) {
	stdout := strings.Join([]string{
		`{"type":"turn_start","session_id":"sess-1","model":"openai/gpt-5"}`,
		`{"type":"future_event","detail":"ignore me"}`,
		`{"type":"tool_start","tool_call_id":"t1","name":"read"}`,
		`not json`,
		`{"type":"tool_end","tool_call_id":"t1","name":"read"}`,
		`{"type":"tool_start","tool_call_id":"t2","name":"search"}`,
		`{"type":"result","output":"the answer","final_output":"the answer","exit_code":2,"model":"openai/gpt-5"}`,
	}, "\n") + "\n"
	out := resolveAskStream(fxStreams{stdout: stdout, stderr: `{"type":"result","output":"from stderr"}`}, false)
	output, meta, problem := out.presentation()
	if output != "the answer" {
		t.Fatalf("output = %q", output)
	}
	if !strings.Contains(meta, "session sess-1") || !strings.Contains(meta, "model openai/gpt-5") {
		t.Fatalf("meta = %q", meta)
	}
	if !strings.Contains(meta, "read done · search running") {
		t.Fatalf("tool progress = %q", meta)
	}
	if output == "from stderr" || strings.Contains(output, "from stderr") {
		t.Fatalf("stderr replaced the result: output=%q", output)
	}
	if !strings.Contains(problem, "malformed") || !strings.Contains(problem, "exit_code 2") {
		t.Fatalf("problem = %q", problem)
	}
	if strings.Contains(problem, "readable --json") {
		t.Fatalf("stream failure was described as a single JSON document: %q", problem)
	}
}

func TestAskStreamMissingResultPartialLineAndNoSave(t *testing.T) {
	early := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"kept\",\"model\":\"m\"}\n"}, true)
	_, meta, problem := early.presentation()
	if !strings.Contains(problem, "without a result") || !strings.Contains(problem, "not saved") || !strings.Contains(meta, "session kept") {
		t.Fatalf("early output meta=%q problem=%q", meta, problem)
	}
	partial := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"s\",\"model\":\"m\"}\n{\"type\":\"tool_start\""}, false)
	_, _, problem = partial.presentation()
	if !strings.Contains(problem, "partial line") || !strings.Contains(problem, "without a result") {
		t.Fatalf("partial problem = %q", problem)
	}
	cancelled := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"still-there\",\"model\":\"m\"}\n", canceled: true}, false)
	_, meta, problem = cancelled.presentation()
	if !strings.Contains(meta, "still-there") || !strings.Contains(problem, "cancelled") {
		t.Fatalf("cancel meta=%q problem=%q", meta, problem)
	}
}

func TestAskStreamMalformedNoteDoesNotGrowPerLine(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "not json")
	}
	lines = append(lines, `{"type":"result","final_output":"ok","exit_code":0}`)
	_, _, problem := resolveAskStream(fxStreams{stdout: strings.Join(lines, "\n") + "\n"}, false).presentation()
	if strings.Count(problem, "malformed") != 1 {
		t.Fatalf("malformed note grew with the bad lines: %q", problem)
	}
}

func TestAskStreamResultAcrossCaptureAndFrameBoundaries(t *testing.T) {
	const prefix, suffix = `{"type":"result","final_output":"`, `","exit_code":0}`
	for _, size := range []int{4095, 4096, 4097, 6144, maxAskResultFrame} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			sink := newAskStreamSink(1024, maxAskResultFrame, nil)
			_, _ = sink.Write([]byte(strings.Repeat(`{"type":"tool_start","call_id":"read"}`+"\n", 32)))
			answer := "凤" + strings.Repeat("x", size-len(prefix)-len(suffix)-len("凤"))
			frame := prefix + answer + suffix
			for _, part := range []string{frame[:len(prefix)+1], frame[len(prefix)+1 : size-2], frame[size-2:] + "\r", "\n"} {
				_, _ = sink.Write([]byte(part))
			}
			snapshot := sink.finish()
			truncated := snapshot.stdoutTruncated
			output, _, problem := resolveAskStream(fxStreams{stdoutTruncated: truncated, askStream: snapshot}, false).presentation()
			if !truncated || output != answer || problem != "" {
				t.Fatalf("capture truncated=%v, answer length=%d (want %d), problem=%q", truncated, len(output), len(answer), problem)
			}
		})
	}
}

func TestAskStreamDrainsOversizedFramesAndKeepsFinalResult(t *testing.T) {
	const frameLimit = 128
	for _, event := range []string{"result", "future_event"} {
		t.Run(event, func(t *testing.T) {
			sink := newAskStreamSink(64, frameLimit, nil)
			for _, part := range []string{`{"type":"` + event + `","data":"`, strings.Repeat("x", frameLimit), `"}` + "\n", `{"type":"result","final_output":"kept"}` + "\n"} {
				_, _ = sink.Write([]byte(part))
			}
			outcome := resolveAskStream(fxStreams{askStream: sink.finish()}, false)
			output, _, problem := outcome.presentation()
			if output != "kept" || problem == "" || outcome.truncated != (event == "result") {
				t.Fatalf("answer=%q, problem=%q, result limited=%v", output, problem, outcome.truncated)
			}
		})
	}
}

func TestAskStreamProgressKeepsOnlyBoundedToolState(t *testing.T) {
	var published []string
	sink := newAskStreamSink(1024, maxAskResultFrame, func(note string) { published = append(published, note) })
	_, _ = sink.Write([]byte(`{"type":"tool_start","call_id":"open","name":"search"}` + "\n"))
	// Keep all subsequent updates in the same throttle window without timing
	// the fixture. Result delivery must still publish the newest state.
	sink.lastEmit = time.Now().Add(time.Hour)
	for i := range 1000 {
		_, _ = fmt.Fprintf(sink, `{"type":"tool_start","call_id":"call-%d","name":"read"}`+"\n", i)
		status := "done"
		if i == 999 {
			status = "failed"
		}
		_, _ = fmt.Fprintf(sink, `{"type":"tool_end","call_id":"call-%d","status":"%s"}`+"\n", i, status)
	}
	if len(published) != 1 || sink.dec.activeOrder.Len() != 1 || len(sink.dec.recent) != maxAskVisibleTools {
		t.Fatalf("published=%d, active order=%d, recent=%d", len(published), sink.dec.activeOrder.Len(), len(sink.dec.recent))
	}
	_, _ = sink.Write([]byte(`{"type":"result","final_output":"kept"}` + "\n"))
	final := sink.finish().toolProgress
	if len(published) != 2 || final != published[1] || !strings.Contains(final, "1001 tools (1 running, 999 done, 1 failed)") || !strings.Contains(final, "search running") || !strings.HasSuffix(final, "read failed") {
		t.Fatalf("progress=%q, publications=%d", final, len(published))
	}
}

func TestAskCancelPublishesFinalProgressWithoutChangingNewRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			dir := t.TempDir()
			fx := filepath.Join(dir, "fx")
			script := `#!/bin/sh
case "$*" in
  *second*) printf '%s\n' '{"type":"result","final_output":"new answer"}'; exit ;;
esac
printf '%s\n' '{"type":"turn_start","session_id":"cancelled-session"}'
printf '%s\n' '{"type":"tool_start","call_id":"read","name":"read"}'
printf '%s\n' '{"type":"tool_end","call_id":"read","status":"done"}'
printf '%s\n' 'fixture diagnostic' >&2
: > "$0.ready"
exec sleep 30
`
			if err := os.WriteFile(fx, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c := &Coordinator{fxPath: fx, fxIdentity: fxbin.ParseIdentity("0.0.19")}
			loop := &manualLoop{}
			s := &ProjectWindow{coord: c, project: dir, shell: chrome.DefaultShell(), loop: loop.dispatch}
			t.Cleanup(func() { s.cancelFeature("ask") })
			c.runAsk(s, chrome.AskRequest{Prompt: "first"})
			waitForFx(t, func() bool {
				loop.drain()
				return strings.Contains(s.shell.AskMeta, "read ") && strings.Contains(s.shell.AskMeta, "fixture diagnostic")
			})
			c.cancelAsk(s)
			if restart {
				c.runAsk(s, chrome.AskRequest{Prompt: "second"})
			}
			waitForFx(t, func() bool {
				loop.drain()
				if restart {
					return !s.shell.AskBusy && s.shell.AskOutput == "new answer"
				}
				return strings.Contains(s.shell.AskMeta, "session cancelled-session")
			})
			if restart {
				if s.shell.AskMeta != "" || s.shell.AskProblem != "" {
					t.Fatalf("cancelled run affected the new output: meta=%q problem=%q", s.shell.AskMeta, s.shell.AskProblem)
				}
			} else if !strings.Contains(s.shell.AskMeta, "read done") || s.shell.AskProblem != "Cancelled" {
				t.Fatalf("cancelled run lost its last progress: meta=%q problem=%q", s.shell.AskMeta, s.shell.AskProblem)
			}
		})
	}
}

func BenchmarkAskStreamProgress(b *testing.B) {
	for _, count := range []int{100, 1000, 2000} {
		var frames strings.Builder
		for i := range count {
			fmt.Fprintf(&frames, `{"type":"tool_start","call_id":"call-%d","name":"read_file"}`+"\n", i)
		}
		body := []byte(frames.String())
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				sink := newAskStreamSink(2<<20, maxAskResultFrame, func(string) {})
				_, _ = sink.Write(body)
				if sink.finish().toolProgress == "" {
					b.Fatal("tool progress was lost")
				}
			}
		})
	}
}

func TestAskStreamPublishesPendingProgressWhileQuiet(t *testing.T) {
	notes := make(chan string, 8)
	sink := newAskStreamSink(1024, maxAskResultFrame, func(note string) { notes <- note })
	defer sink.finish()
	_, _ = sink.Write([]byte("{\"type\":\"tool_start\",\"call_id\":\"1\",\"name\":\"first\"}\n"))
	select {
	case got := <-notes:
		if !strings.Contains(got, "first running") {
			t.Fatalf("unexpected initial progress: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("first tool was never published")
	}
	sink.mu.Lock()
	sink.lastEmit = time.Now()
	sink.mu.Unlock()
	_, _ = sink.Write([]byte("{\"type\":\"tool_end\",\"call_id\":\"1\",\"status\":\"completed\"}\n{\"type\":\"tool_start\",\"call_id\":\"2\",\"name\":\"slow\"}\n"))
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-notes:
			if strings.Contains(got, "first completed") && strings.Contains(got, "slow running") {
				return
			}
		case <-timer.C:
			t.Fatal("first completed / slow running was not published while stdout was quiet")
		}
	}
}

func BenchmarkAskStreamLargeAnswer(b *testing.B) {
	for _, fixture := range []struct {
		name string
		n    int
	}{{"64KiB", 64 << 10}, {"2MiB", 2 << 20}} {
		frame := []byte("{\"type\":\"unknown\",\"value\":\"" + strings.Repeat("p", (16<<10)-32) + "\"}\n")
		payload := bytes.Repeat(frame, fixture.n/len(frame)+1)
		payload = append(payload, []byte("{\"type\":\"result\",\"final_output\":\""+strings.Repeat("a", 192<<10)+"\"}\n")...)
		b.Run(fixture.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			for b.Loop() {
				sink := newAskStreamSink(2<<20, maxAskResultFrame, nil)
				for start := 0; start < len(payload); start += 32 << 10 {
					_, _ = sink.Write(payload[start:min(start+(32<<10), len(payload))])
				}
				snapshot := sink.finish()
				if !snapshot.sawResult || len(snapshot.result.FinalOutput) != 192<<10 {
					b.Fatal("result changed")
				}
				if snapshot.stdoutTruncated != (len(payload) > 2<<20) {
					b.Fatal("stdout truncation state changed")
				}
			}
		})
	}
}

func TestAskStreamUnknownEndsKeepEvictedActivityUncertain(t *testing.T) {
	dec := newAskStreamDecoder()
	for i := range maxAskTrackedTools {
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"started-%d","name":"read"}`, i))
	}
	want := fmt.Sprintf("%d tools (%d running)", maxAskTrackedTools, maxAskTrackedTools)
	if got := dec.progressSummary(); !strings.Contains(got, want) {
		t.Fatalf("expected exact counts at capacity, got %q", got)
	}

	dec.feedBytes([]byte(`{"type":"tool_start","call_id":"overflow","name":"search"}`))
	for _, frame := range []string{
		`{"type":"tool_end","call_id":"end-only","name":"write","status":"completed"}`,
		`{"type":"tool_end","call_id":"end-only","name":"write","status":"completed"}`,
		`{"type":"tool_end","call_id":"started-0","name":"read","status":"failed"}`,
	} {
		dec.feedBytes([]byte(frame))
	}
	got := dec.progressSummary()
	if dec.activeOrder.Len() != maxAskTrackedTools || len(dec.active) != maxAskTrackedTools ||
		!strings.HasPrefix(got, "Some tool activity is untracked") || strings.Contains(got, " tools (") ||
		!strings.Contains(got, "search running") || !strings.Contains(got, "read failed") ||
		strings.Count(got, "write completed") != 1 {
		t.Fatalf("unmatched ends changed tracked activity: active=%d, progress=%q", len(dec.active), got)
	}
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"overflow","status":"completed"}`))
	if len(dec.active) != maxAskTrackedTools-1 || !strings.Contains(dec.progressSummary(), "search completed") {
		t.Fatalf("a tracked completion was not applied: %q", dec.progressSummary())
	}
}

func TestAskStreamFinalProgressDrainsAnInFlightTimer(t *testing.T) {
	callbacks := make(chan string, 4)
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	sink := newAskStreamSink(1024, maxAskResultFrame, func(note string) {
		if strings.Contains(note, "second running") {
			close(entered)
			<-release
		}
		callbacks <- note
	})
	_, _ = sink.Write([]byte(`{"type":"tool_start","call_id":"1","name":"first"}` + "\n"))
	sink.mu.Lock()
	sink.lastEmit = time.Now()
	sink.mu.Unlock()
	_, _ = sink.Write([]byte(`{"type":"tool_start","call_id":"2","name":"second"}` + "\n"))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timer never delivered the second event")
	}
	finished := make(chan *askStreamSnapshot, 1)
	go func() {
		_, _ = sink.Write([]byte(`{"type":"tool_end","call_id":"2","status":"completed"}` + "\n" +
			`{"type":"result","final_output":"finished"}` + "\n"))
		finished <- sink.finish()
	}()
	close(release)
	select {
	case snapshot := <-finished:
		if !snapshot.sawResult || !strings.Contains(snapshot.toolProgress, "second completed") {
			t.Fatalf("missing final state: %+v", snapshot)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("finish did not drain progress")
	}
	if len(callbacks) != 3 {
		t.Fatalf("expected first, timer and final publications, got %d", len(callbacks))
	}
	first, timed, final := <-callbacks, <-callbacks, <-callbacks
	if !strings.Contains(first, "first running") || !strings.Contains(timed, "second running") ||
		!strings.Contains(final, "second completed") {
		t.Fatalf("unexpected publication order: %q, %q, %q", first, timed, final)
	}
}

func TestAskStreamRepeatedTerminalFramesRemainIdempotentPastDisplayWindow(t *testing.T) {
	// 4 calls (exact display window) and 5 calls (pushes call 0 out of recent):
	// repeated terminal frames must never inflate tool counts.
	for _, total := range []int{maxAskVisibleTools, maxAskVisibleTools + 1} {
		t.Run(fmt.Sprintf("%d_calls", total), func(t *testing.T) {
			dec := newAskStreamDecoder()
			for i := range total {
				dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"call-%d","name":"read"}`, i))
				dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"call-%d","name":"read","status":"done"}`, i))
			}
			// Repeat terminal frame for the oldest call (outside recent when total > 4).
			dec.feedBytes([]byte(`{"type":"tool_end","call_id":"call-0","name":"read","status":"done"}`))
			got := dec.progressSummary()
			if total <= maxAskVisibleTools {
				if strings.Count(got, "read done") != total {
					t.Fatalf("expected %d read done entries, got %q", total, got)
				}
			} else {
				want := fmt.Sprintf("%d tools (%d done)", total, total)
				if !strings.Contains(got, want) {
					t.Fatalf("expected exact count %q after repeated end, got %q", want, got)
				}
			}
			if dec.totalTools != total || dec.completedCount != total || dec.failedCount != 0 {
				t.Fatalf("counts inflated: total=%d done=%d failed=%d", dec.totalTools, dec.completedCount, dec.failedCount)
			}

			// Late tool_start for already-finished call-0 must not revert it or inflate totals.
			dec.feedBytes([]byte(`{"type":"tool_start","call_id":"call-0","name":"read"}`))
			if dec.totalTools != total || len(dec.active) != 0 {
				t.Fatalf("late start mutated state: total=%d active=%d", dec.totalTools, len(dec.active))
			}

			// Status correction (done -> failed -> done) shifts counts without changing totalTools.
			dec.feedBytes([]byte(`{"type":"tool_end","call_id":"call-0","name":"read","status":"failed","error":"boom"}`))
			if dec.totalTools != total || dec.completedCount != total-1 || dec.failedCount != 1 {
				t.Fatalf("done->failed correction wrong: total=%d done=%d failed=%d", dec.totalTools, dec.completedCount, dec.failedCount)
			}
			if !strings.Contains(dec.progressSummary(), "read failed") {
				t.Fatalf("expected corrected failure in summary, got %q", dec.progressSummary())
			}
			dec.feedBytes([]byte(`{"type":"tool_end","call_id":"call-0","name":"read","status":"done"}`))
			if dec.totalTools != total || dec.completedCount != total || dec.failedCount != 0 {
				t.Fatalf("failed->done correction wrong: total=%d done=%d failed=%d", dec.totalTools, dec.completedCount, dec.failedCount)
			}
		})
	}
}

func TestAskStreamTerminalIndexCapacityAndEvictionUncertainty(t *testing.T) {
	dec := newAskStreamDecoder()
	// Fill terminal index to exact capacity (maxAskTerminalTools).
	for i := range maxAskTerminalTools {
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"id-%d","name":"read"}`, i))
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"id-%d","name":"read","status":"done"}`, i))
	}
	if len(dec.terminal) != maxAskTerminalTools || dec.terminalEvicted || dec.toolCountsIncomplete {
		t.Fatalf("unexpected state at capacity: len=%d evicted=%v incomplete=%v", len(dec.terminal), dec.terminalEvicted, dec.toolCountsIncomplete)
	}
	// Duplicate end and late start for oldest entry (id-0) at exact capacity stay exact.
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"id-0","name":"read","status":"done"}`))
	dec.feedBytes([]byte(`{"type":"tool_start","call_id":"id-0","name":"read"}`))
	wantAtCap := fmt.Sprintf("%d tools (%d done)", maxAskTerminalTools, maxAskTerminalTools)
	if got := dec.progressSummary(); !strings.Contains(got, wantAtCap) {
		t.Fatalf("expected exact summary at capacity %q, got %q", wantAtCap, got)
	}

	// Capacity + 1 evicts id-0 from the terminal index while keeping id-1 indexed.
	dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"id-%d","name":"read"}`, maxAskTerminalTools))
	dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"id-%d","name":"read","status":"done"}`, maxAskTerminalTools))
	if len(dec.terminal) != maxAskTerminalTools || !dec.terminalEvicted || dec.toolCountsIncomplete {
		t.Fatalf("normal paired call past capacity should stay exact with bounded index: len=%d evicted=%v incomplete=%v", len(dec.terminal), dec.terminalEvicted, dec.toolCountsIncomplete)
	}
	// id-1 is still in the terminal index: duplicate end remains idempotent and exact.
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"id-1","name":"read","status":"done"}`))
	wantAfterOne := fmt.Sprintf("%d tools (%d done)", maxAskTerminalTools+1, maxAskTerminalTools+1)
	if got := dec.progressSummary(); !strings.Contains(got, wantAfterOne) || dec.toolCountsIncomplete {
		t.Fatalf("expected id-1 duplicate to stay exact %q, got %q", wantAfterOne, got)
	}

	// Orphan/duplicate end for evicted id-0 cannot be distinguished from a new end-only call:
	// surface the existing uncertainty notice rather than inflating exact counts.
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"id-0","name":"read","status":"done"}`))
	got := dec.progressSummary()
	if !dec.toolCountsIncomplete || !strings.HasPrefix(got, "Some tool activity is untracked") || strings.Contains(got, " tools (") {
		t.Fatalf("expected uncertainty notice for orphan end after eviction, got %q", got)
	}
}

func TestAskStreamToolIdentitySameNameEndOnlyAndPaired1000Bounded(t *testing.T) {
	t.Run("same name distinct IDs and end-only dedupe", func(t *testing.T) {
		dec := newAskStreamDecoder()
		// Two distinct IDs sharing the same tool name.
		dec.feedBytes([]byte(`{"type":"tool_start","call_id":"a","name":"read"}`))
		dec.feedBytes([]byte(`{"type":"tool_end","call_id":"a","name":"read","status":"done"}`))
		dec.feedBytes([]byte(`{"type":"tool_start","call_id":"b","name":"read"}`))
		dec.feedBytes([]byte(`{"type":"tool_end","call_id":"b","name":"read","status":"done"}`))
		// End-only call (no prior start).
		dec.feedBytes([]byte(`{"type":"tool_end","call_id":"end-only","name":"write","status":"completed"}`))
		// Push end-only out of the 4-entry display window.
		for i := range maxAskVisibleTools {
			dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"pad-%d","name":"search"}`, i))
			dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"pad-%d","name":"search","status":"done"}`, i))
		}
		// Duplicate end for the end-only call must remain idempotent.
		dec.feedBytes([]byte(`{"type":"tool_end","call_id":"end-only","name":"write","status":"completed"}`))
		wantTotal := 3 + maxAskVisibleTools
		if dec.totalTools != wantTotal || dec.completedCount != wantTotal || dec.toolCountsIncomplete {
			t.Fatalf("unexpected counts for same-name + end-only: total=%d done=%d incomplete=%v", dec.totalTools, dec.completedCount, dec.toolCountsIncomplete)
		}
	})

	t.Run("1000 normal paired calls keep exact counts and bounded memory", func(t *testing.T) {
		dec := newAskStreamDecoder()
		for i := range 1000 {
			dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"pair-%d","name":"read"}`, i))
			dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"pair-%d","name":"read","status":"done"}`, i))
		}
		got := dec.progressSummary()
		if !strings.Contains(got, "1000 tools (1000 done)") || dec.toolCountsIncomplete {
			t.Fatalf("expected exact 1000 paired count, got %q (incomplete=%v)", got, dec.toolCountsIncomplete)
		}
		if len(dec.active) != 0 || len(dec.terminal) > maxAskTerminalTools || len(dec.terminalRing) > maxAskTerminalTools || len(dec.recent) > maxAskVisibleTools {
			t.Fatalf("state exceeded bounds: active=%d terminal=%d ring=%d recent=%d", len(dec.active), len(dec.terminal), len(dec.terminalRing), len(dec.recent))
		}
	})
}

// A failure word past the 32-byte display bound must still count: failure is
// judged on the full status, while only the bounded prefix is retained.
func TestAskToolLongStatusFailureCounts(t *testing.T) {
	feedEnd := func(dec *askStreamDecoder, id, status string) {
		t.Helper()
		if !dec.feedBytes([]byte(fmt.Sprintf(`{"type":"tool_end","call_id":%q,"name":"read","status":%q}`, id, status))) {
			t.Fatal("invalid frame")
		}
	}

	t.Run("end only long failed", func(t *testing.T) {
		dec := newAskStreamDecoder()
		for i := range 5 {
			status := "done"
			if i == 4 {
				status = "remote tool execution on worker 42 failed"
			}
			feedEnd(dec, fmt.Sprint(i), status)
		}
		if dec.failedCount != 1 || dec.completedCount != 4 || dec.totalTools != 5 {
			t.Fatalf("counts done=%d failed=%d total=%d", dec.completedCount, dec.failedCount, dec.totalTools)
		}
		if got := dec.progressSummary(); !strings.Contains(got, "1 failed") || !strings.Contains(got, "4 done") {
			t.Fatalf("summary = %q", got)
		}
		if state := dec.terminal["4"].state; len(state) > maxAskToolStatusBytes {
			t.Fatalf("retained status escaped its bound: %d bytes", len(state))
		}
	})

	t.Run("with start and uppercase", func(t *testing.T) {
		dec := newAskStreamDecoder()
		dec.feedBytes([]byte(`{"type":"tool_start","call_id":"a","name":"read"}`))
		feedEnd(dec, "a", "REMOTE TOOL EXECUTION ON WORKER 42 FAILED")
		if dec.failedCount != 1 || dec.completedCount != 0 {
			t.Fatalf("counts done=%d failed=%d", dec.completedCount, dec.failedCount)
		}
	})

	t.Run("error field fails a short done status", func(t *testing.T) {
		dec := newAskStreamDecoder()
		dec.feedBytes([]byte(`{"type":"tool_end","call_id":"a","name":"read","status":"done","error":"boom"}`))
		if dec.failedCount != 1 || dec.completedCount != 0 {
			t.Fatalf("counts done=%d failed=%d", dec.completedCount, dec.failedCount)
		}
	})

	t.Run("empty status keeps the done default", func(t *testing.T) {
		dec := newAskStreamDecoder()
		feedEnd(dec, "a", "")
		feedEnd(dec, "b", "   ")
		if dec.completedCount != 2 || dec.failedCount != 0 || dec.terminal["a"].state != "done" {
			t.Fatalf("counts done=%d failed=%d state=%q", dec.completedCount, dec.failedCount, dec.terminal["a"].state)
		}
	})

	t.Run("multibyte prefix crossing the bound", func(t *testing.T) {
		dec := newAskStreamDecoder()
		status := strings.Repeat("界", 11) + " failed"
		feedEnd(dec, "a", status)
		state := dec.terminal["a"].state
		if dec.failedCount != 1 || len(state) > maxAskToolStatusBytes {
			t.Fatalf("counts failed=%d retained %d bytes %q", dec.failedCount, len(state), state)
		}
		if got := askToolTerminal(status); got != state || !strings.HasPrefix(status, got) {
			t.Fatalf("display prefix = %q, want a prefix of the status", got)
		}
	})
}

// A correction whose bounded display prefix is unchanged must migrate the
// count exactly once, in either direction, and a repeated end must not move
// it again.
func TestAskToolLongStatusCorrectionMigratesOnce(t *testing.T) {
	dec := newAskStreamDecoder()
	prefix := strings.Repeat("x", 40)
	end := func(status string) {
		t.Helper()
		if !dec.feedBytes([]byte(fmt.Sprintf(`{"type":"tool_end","call_id":"a","name":"read","status":%q}`, status))) {
			t.Fatal("invalid frame")
		}
	}
	end(prefix + " ok")
	if dec.completedCount != 1 || dec.failedCount != 0 {
		t.Fatalf("initial counts done=%d failed=%d", dec.completedCount, dec.failedCount)
	}
	end(prefix + " failed")
	if dec.completedCount != 0 || dec.failedCount != 1 || dec.totalTools != 1 {
		t.Fatalf("corrected counts done=%d failed=%d total=%d", dec.completedCount, dec.failedCount, dec.totalTools)
	}
	end(prefix + " failed")
	if dec.completedCount != 0 || dec.failedCount != 1 {
		t.Fatalf("duplicate correction moved counts: done=%d failed=%d", dec.completedCount, dec.failedCount)
	}
	end(prefix + " ok")
	if dec.completedCount != 1 || dec.failedCount != 0 {
		t.Fatalf("corrected back counts done=%d failed=%d", dec.completedCount, dec.failedCount)
	}
	if dec.terminal["a"].failed || len(dec.terminal["a"].state) > maxAskToolStatusBytes {
		t.Fatalf("terminal = %+v", dec.terminal["a"])
	}
}

func TestAskToolIsFailureOnFullStatus(t *testing.T) {
	for _, tc := range []struct {
		status, err string
		want        bool
	}{
		{"done", "", false},
		{"failed", "", true},
		{"Error: exit 1", "", true},
		{"cancelled by user", "", true},
		{"timed_out waiting", "", true},
		{"timeout after retries", "", true},
		{"", "boom", true},
		{"done", "   ", false},
		{strings.Repeat("worker ", 20) + "FAILED", "", true},
		{strings.Repeat("worker ", 20) + "completed", "", false},
	} {
		if got := askToolIsFailure(tc.status, tc.err); got != tc.want {
			t.Errorf("askToolIsFailure(%q, %q) = %v, want %v", tc.status, tc.err, got, tc.want)
		}
	}
	// The retained display prefix is detached from a long status.
	long := strings.Repeat("x", 4096) + " failed"
	if got := askToolTerminal(long); len(got) > maxAskToolStatusBytes || sharesBacking(got, long) {
		t.Fatalf("display prefix retained frame backing: %d bytes", len(got))
	}
}

// askToolIsFailure must agree with a plain lowercased substring search over
// ordinary and UTF-8 inputs: keywords at either end, mixed case, partial
// keywords, and multibyte text before or inside a would-be keyword.
func TestAskToolIsFailureEquivalentToSubstringSearch(t *testing.T) {
	keywords := []string{"fail", "error", "cancel", "timeout", "timed_out"}
	reference := func(s string) bool {
		low := strings.ToLower(s)
		for _, kw := range keywords {
			if strings.Contains(low, kw) {
				return true
			}
		}
		return false
	}
	corpus := []string{
		"", "done", "failed", "FAILED", "xFailedx", "fail", "fai", "failure",
		"error", "ERROR: exit 1", "an error occurred", "cancelled", "Cancel",
		"cancellation", "timeout", "timed_out", "timedout", "timetout",
		"TIMEOUT after retries", "worker Timed_Out waiting",
		"界failed界", "fa界il", "界界TIMEOUT", "ｅｒｒｏｒ", "FＡIL",
		strings.Repeat("x", 100) + "error", "error" + strings.Repeat("x", 100),
		strings.Repeat("界", 20) + "cancelled", "no failure here",
		"ffail", "faiil", "errerror", "cancancel", "ti timeout",
	}
	for _, s := range corpus {
		if got, want := askToolIsFailure(s, ""), reference(s); got != want {
			t.Errorf("askToolIsFailure(%q) = %v, reference = %v", s, got, want)
		}
	}
}

// A tool_end correction from done to failed (same status text, error field
// now set) must replace the presented summary through both the live
// callback and the finished snapshot, at one, four, and five tools. A
// repeated correction frame publishes nothing new.
func TestAskToolFailureCorrectionUpdatesSummary(t *testing.T) {
	for _, n := range []int{1, 4, 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var notes []string
			s := newAskStreamSink(0, 0, func(x string) { notes = append(notes, x) })
			for i := 1; i < n; i++ {
				fmt.Fprintf(s, "{\"type\":\"tool_end\",\"call_id\":\"%d\",\"status\":\"done\"}\n", i)
			}
			fmt.Fprintln(s, `{"type":"tool_end","call_id":"a","name":"read","status":"done"}`)
			fmt.Fprintln(s, `{"type":"tool_end","call_id":"a","name":"read","status":"done","error":"boom"}`)
			snap := s.finish()
			if s.dec.failedCount != 1 || strings.Contains(snap.toolProgress, "read done") ||
				!strings.Contains(snap.toolProgress, "read failed") {
				t.Fatalf("failed tool still presented as done: %q notes=%q", snap.toolProgress, notes)
			}
			if len(notes) == 0 || notes[len(notes)-1] != snap.toolProgress {
				t.Fatalf("last callback %q != final summary %q (notes=%q)", notes[len(notes)-1], snap.toolProgress, notes)
			}
			// Repeating the correction frame changes nothing and must not
			// publish the failed summary a second time.
			before := len(notes)
			fmt.Fprintln(s, `{"type":"tool_end","call_id":"a","name":"read","status":"done","error":"boom"}`)
			_ = s.finish()
			failedNotes := 0
			for _, note := range notes {
				if strings.Contains(note, "read failed") {
					failedNotes++
				}
			}
			if failedNotes != 1 || len(notes) != before {
				t.Fatalf("duplicate correction republished: notes=%q", notes)
			}
		})
	}
}

// Display-state selection: a failed entry adopts the short "failed" only
// when its bounded prefix names no failure; an explicit error/cancel/
// timeout prefix is preserved verbatim, and the raw error is never shown.
func TestAskToolDisplayStateSelection(t *testing.T) {
	summaryFor := func(status, errText string) string {
		t.Helper()
		dec := newAskStreamDecoder()
		frame := fmt.Sprintf(`{"type":"tool_end","call_id":"a","name":"read","status":%q,"error":%q}`, status, errText)
		if !dec.feedBytes([]byte(frame)) {
			t.Fatal("invalid frame")
		}
		return dec.progressSummary()
	}
	if got := summaryFor("", "boom"); got != "read failed" {
		t.Fatalf("empty status + error = %q", got)
	}
	longNoKeyword := strings.Repeat("x", 40) + " failed"
	if got := summaryFor(longNoKeyword, ""); got != "read failed" {
		t.Fatalf("long failed status = %q", got)
	}
	prefixed := "failed: remote worker 42 " + strings.Repeat("y", 40)
	if got, want := summaryFor(prefixed, ""), "read "+askToolTerminal(prefixed); got != want {
		t.Fatalf("explicit failed prefix = %q, want %q", got, want)
	}
	if got := summaryFor("cancelled by user", ""); got != "read cancelled by user" {
		t.Fatalf("cancelled prefix replaced: %q", got)
	}
	if got := summaryFor("done", ""); got != "read done" {
		t.Fatalf("success changed: %q", got)
	}
	// Same bounded prefix, success → failure → success: each step's summary
	// text differs, so deliveries are not deduplicated away.
	dec := newAskStreamDecoder()
	prefix := strings.Repeat("x", 40)
	steps := []string{prefix + " ok", prefix + " failed", prefix + " ok"}
	want := []string{"read " + prefix[:maxAskToolStatusBytes], "read failed", "read " + prefix[:maxAskToolStatusBytes]}
	for i, status := range steps {
		if !dec.feedBytes([]byte(fmt.Sprintf(`{"type":"tool_end","call_id":"a","name":"read","status":%q}`, status))) {
			t.Fatal("invalid frame")
		}
		if got := dec.progressSummary(); got != want[i] {
			t.Fatalf("step %d summary = %q, want %q", i, got, want[i])
		}
	}
}

// BenchmarkAskToolIsFailureLong guards the single-pass status scan: the
// no-match cost must stay flat per byte with zero allocations at every
// length, short statuses included.
func BenchmarkAskToolIsFailureLong(b *testing.B) {
	for _, n := range []int{32, 32768, 524288} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := strings.Repeat("X", n)
			b.SetBytes(int64(n))
			b.ReportAllocs()
			for b.Loop() {
				if askToolIsFailure(s, "") {
					b.Fatal("failure")
				}
			}
		})
	}
}
