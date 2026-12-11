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
