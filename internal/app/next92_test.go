package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// Formal regressions for the 2026-12-14 (92a52ba) plan, migrated from the
// isolated probes under independent names. Probes remain as对照 in
// .tmp/review-20261214-92a52ba.

// --- C2: chunk partition must not change attribution ------------------------

func TestEchoChunkPartitionSplitsAndSuffixOwners(t *testing.T) {
	sendUser := func(h *pipeHarness, id, text string) {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": id, "content": map[string]string{"type": "text", "text": text}})
	}
	run := func(t *testing.T, second []string, suffixFrom string) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("Hello", nil, nil) {
			t.Fatal("submit")
		}
		p := h.read("session/prompt")
		sendUser(h, "echo", "Hello")
		for _, part := range second {
			sendUser(h, "second", part)
		}
		if suffixFrom == "echo" {
			sendUser(h, "echo", "!")
		}
		h.finish(p, "end_turn")
		rows, _, _ := userRows(h.chat.snapshotForView())
		if !slices.Equal(rows, []string{"Hello", "Hello!"}) {
			t.Fatalf("second=%q suffixFrom=%q: rows %q", second, suffixFrom, rows)
		}
	}
	// Every two-chunk split of the second message, plus multi-chunk splits.
	full := "Hello!"
	for i := 0; i <= len(full); i++ {
		t.Run(fmt.Sprintf("split%d", i), func(t *testing.T) { run(t, []string{full[:i], full[i:]}, "") })
	}
	t.Run("three_chunks", func(t *testing.T) { run(t, []string{"Hel", "lo", "!"}, "") })
	t.Run("byte_chunks", func(t *testing.T) { run(t, []string{"H", "e", "l", "l", "o", "!"}, "") })
	// The suffix may be carried by either identity.
	t.Run("suffix_from_first", func(t *testing.T) { run(t, []string{"Hello"}, "echo") })
	t.Run("suffix_from_second", func(t *testing.T) { run(t, []string{"Hello", "!"}, "") })
}

func TestEchoTwoIdenticalFullMatchesSettleToOneExtraRow(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("Hello", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	for _, id := range []string{"echo", "second"} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": id, "content": map[string]string{"type": "text", "text": "Hello"}})
	}
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshotForView())
	if !slices.Equal(rows, []string{"Hello", "Hello"}) {
		t.Fatalf("two full identical echoes: %q", rows)
	}
}

// --- C1: cleanup order must not lose the short message ----------------------

func TestEchoCleanupOrderBothPreserveShort(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("failFirst=%v", failFirst), func(t *testing.T) {
			c := newChatSession("", "", nil, nil)
			defer c.Close()
			c.sessionID = "s"
			c.mu.Lock()
			_, _, gen := c.beginTurnLocked(messageRef{}, "Hello world", nil, true)
			delivery := c.activeDelivery
			c.mu.Unlock()
			c.applySessionUpdate(historyBenchChunk("user_message_chunk", "echo", "Hello world"), false)
			c.applySessionUpdate(historyBenchChunk("user_message_chunk", "short", "Hello"), false)
			finish := func() { c.mu.Lock(); defer c.mu.Unlock(); c.finishTurnLocked(gen, nil) }
			if failFirst {
				c.fail(errors.New("disconnected"))
				finish()
			} else {
				finish()
				c.fail(errors.New("disconnected"))
			}
			// Settlement is idempotent: a repeat pass writes nothing twice.
			c.mu.Lock()
			c.settleDeliveryEchoLocked(delivery)
			c.mu.Unlock()
			got, _, _ := userRows(c.snapshotForView())
			if !slices.Equal(got, []string{"Hello world", "Hello"}) {
				t.Fatalf("rows %q", got)
			}
		})
	}
}

func TestEchoSteerRejectionPreservesShortWithQueueBehind(t *testing.T) {
	h := newPipeHarness(t, true)
	if !h.chat.submit("main", nil, nil) {
		t.Fatal("submit")
	}
	main := h.read("session/prompt")
	done, req := startSteerForFailure(t, h, "Hello world")
	send := func(id, text string, steering any) {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": id, "content": map[string]string{"type": "text", "text": text}, "_meta": map[string]any{"fx": map[string]any{"steering": steering}}})
	}
	send("echo", "Hello world", map[string]any{"requestId": req})
	send("other", "Hello", true)
	h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a", "content": map[string]string{"type": "text", "text": "barrier"}})
	awaitChat(t, h.chat, func(s chatSnapshot) bool { return hasText(s, "barrier") })
	if !h.chat.queue("next", nil) {
		t.Fatal("queue refused")
	}
	rejectSteer(t, h, done, req, "fixture rejection")

	got, _, status := userRows(h.chat.snapshotForView())
	if !slices.Equal(got, []string{"main", "Hello world", "Hello", "next"}) || status[1] != "failed" {
		t.Fatalf("rows %q status %q", got, status)
	}
	// The queued message still dequeues after the main turn ends.
	h.reply(main, "end_turn")
	next := h.read("session/prompt")
	h.finish(next, "end_turn")
	got, _, _ = userRows(h.chat.snapshotForView())
	if !slices.Equal(got, []string{"main", "Hello world", "Hello", "next"}) {
		t.Fatalf("after dequeue: %q", got)
	}
}

// --- Q1: result exit_code on both paths -------------------------------------

func TestAskPlainJSONExitCodeNoteOnce(t *testing.T) {
	o := resolveAskOutcome(fxStreams{stdout: `{"final_output":"kept","exit_code":7}`})
	answer, _, problem := o.presentation()
	if answer != "kept" || strings.Count(problem, "exit_code 7") != 1 {
		t.Fatalf("answer=%q problem=%q", answer, problem)
	}
}

func TestAskPlainJSONExitCodeZeroAndMissingAreClean(t *testing.T) {
	for name, stdout := range map[string]string{
		"zero":    `{"final_output":"kept","exit_code":0}`,
		"missing": `{"final_output":"kept"}`,
	} {
		t.Run(name, func(t *testing.T) {
			answer, _, problem := resolveAskOutcome(fxStreams{stdout: stdout}).presentation()
			if answer != "kept" || problem != "" {
				t.Fatalf("answer=%q problem=%q", answer, problem)
			}
		})
	}
}

func TestAskPlainJSONExitCodeKeepsOtherDiagnostics(t *testing.T) {
	t.Run("process_failure", func(t *testing.T) {
		o := resolveAskOutcome(fxStreams{stdout: `{"final_output":"kept","exit_code":7}`, exitCode: 3, exited: true})
		answer, _, problem := o.presentation()
		if answer != "kept" || !strings.Contains(problem, "exit status 3") || strings.Count(problem, "exit_code 7") != 1 {
			t.Fatalf("answer=%q problem=%q", answer, problem)
		}
	})
	t.Run("auth_failure", func(t *testing.T) {
		stdout := `{"final_output":"kept","exit_code":7,"auth_failure":{"source":"fx login","reason":"expired","http_status":401}}`
		answer, _, problem := resolveAskOutcome(fxStreams{stdout: stdout}).presentation()
		if answer != "kept" || !strings.Contains(problem, "fx login") || strings.Count(problem, "exit_code 7") != 1 {
			t.Fatalf("answer=%q problem=%q", answer, problem)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		o := resolveAskOutcome(fxStreams{stdout: `{"final_output":"kept","exit_code":7}`, canceled: true})
		answer, _, problem := o.presentation()
		if answer != "kept" || !strings.Contains(problem, "cancelled") || strings.Count(problem, "exit_code 7") != 1 {
			t.Fatalf("answer=%q problem=%q", answer, problem)
		}
	})
	t.Run("timed_out", func(t *testing.T) {
		o := resolveAskOutcome(fxStreams{stdout: `{"final_output":"kept","exit_code":7}`, timedOut: true})
		answer, _, problem := o.presentation()
		if answer != "kept" || !strings.Contains(problem, "timed out") || strings.Count(problem, "exit_code 7") != 1 {
			t.Fatalf("answer=%q problem=%q", answer, problem)
		}
	})
}

// --- Q2: oversized frame classification -------------------------------------

func TestAskOversizedFrameTopLevelClassification(t *testing.T) {
	resultFrame := `{"type":"result","final_output":"kept"}` + "\n"
	cases := []struct {
		name      string
		head      string
		limit     int
		truncated bool
	}{
		{"direct", `{"type":"result","data":"`, 128, true},
		{"nested_type_only", `{"type":"tool_end","payload":{"type":"result"},"data":"`, 128, false},
		{"spaces", `{"type" :	"result","data":"`, 128, true},
		{"escaped_value", `{"type":"resu\u006ct","data":"`, 128, true},
		{"escaped_key", `{"ty\u0070e":"result","data":"`, 128, true},
		{"late_field_in_head", `{"data":"` + strings.Repeat("x", 300) + `","type":"result","data2":"`, 512, true},
		{"other_type", `{"type":"tool_start","data":"`, 128, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := newAskStreamSink(0, tc.limit, nil)
			for _, s := range []string{tc.head, strings.Repeat("x", 600), "\"}\n", resultFrame} {
				sink.Write([]byte(s))
			}
			snap := sink.finish()
			o := resolveAskStream(fxStreams{askStream: snap}, false)
			out, _, problem := o.presentation()
			if out != "kept" || o.truncated != tc.truncated || problem == "" || snap.oversizedResult != tc.truncated {
				t.Fatalf("out=%q truncated=%v problem=%q oversizedResult=%v", out, o.truncated, problem, snap.oversizedResult)
			}
		})
	}
}

func TestAskOversizedFrameSplitAcrossWritesAndCRLF(t *testing.T) {
	t.Run("byte_by_byte_type", func(t *testing.T) {
		sink := newAskStreamSink(0, 128, nil)
		head := `{"type":"result","data":"`
		for i := 0; i < len(head); i++ {
			sink.Write([]byte(head[i : i+1]))
		}
		for _, s := range []string{strings.Repeat("x", 200), "\"}\n", `{"type":"result","final_output":"kept"}` + "\n"} {
			sink.Write([]byte(s))
		}
		snap := sink.finish()
		if !snap.oversizedResult || snap.oversizedUnknown {
			t.Fatalf("snap result=%v unknown=%v", snap.oversizedResult, snap.oversizedUnknown)
		}
	})
	t.Run("late_type_completed_while_draining", func(t *testing.T) {
		// The frame goes oversized before the type field arrives; the
		// value is even split across two drained writes. Classification
		// at frame end must still recognize the result frame.
		sink := newAskStreamSink(0, 128, nil)
		sink.Write([]byte(`{"data":"` + strings.Repeat("x", 120)))
		sink.Write([]byte(`y","type":"resu`))
		sink.Write([]byte(`lt","more":"` + strings.Repeat("z", 200) + "\"}\n"))
		sink.Write([]byte(`{"type":"result","final_output":"kept"}` + "\n"))
		snap := sink.finish()
		o := resolveAskStream(fxStreams{askStream: snap}, false)
		out, _, _ := o.presentation()
		if out != "kept" || !snap.oversizedResult || snap.oversizedUnknown || !o.truncated {
			t.Fatalf("out=%q oversizedResult=%v unknown=%v truncated=%v", out, snap.oversizedResult, snap.oversizedUnknown, o.truncated)
		}
	})
	t.Run("crlf_tool_frame", func(t *testing.T) {
		sink := newAskStreamSink(0, 128, nil)
		for _, s := range []string{`{"type":"tool_end","payload":{"type":"result"},"data":"`, strings.Repeat("x", 200), "\"}\r\n", `{"type":"result","final_output":"kept"}` + "\n"} {
			sink.Write([]byte(s))
		}
		snap := sink.finish()
		o := resolveAskStream(fxStreams{askStream: snap}, false)
		if o.truncated || snap.oversizedResult {
			t.Fatalf("crlf nested tool frame misclassified: truncated=%v snap=%+v", o.truncated, snap)
		}
	})
}

func TestAskOversizedFrameUnknownPastHead(t *testing.T) {
	// The type field sits past the retained head: classification must say
	// "unknown", not guess. A later real result keeps the answer and the
	// frame is only reported as skipped.
	sink := newAskStreamSink(0, 8192, nil)
	frame := `{"data":"` + strings.Repeat("x", 5000) + `","type":"result","more":"` + strings.Repeat("y", 4000) + `"}`
	sink.Write([]byte(frame + "\n"))
	sink.Write([]byte(`{"type":"result","final_output":"kept"}` + "\n"))
	snap := sink.finish()
	if !snap.oversizedUnknown || snap.oversizedResult {
		t.Fatalf("snap unknown=%v result=%v frames=%d", snap.oversizedUnknown, snap.oversizedResult, snap.oversizedFrames)
	}
	o := resolveAskStream(fxStreams{askStream: snap}, false)
	out, _, problem := o.presentation()
	if out != "kept" || o.truncated || !strings.Contains(problem, "skipped an oversized frame") {
		t.Fatalf("out=%q truncated=%v problem=%q", out, o.truncated, problem)
	}
}

func TestAskOversizedFrameAtExactLimit(t *testing.T) {
	const limit = 128
	base := `{"type":"result","final_output":"kept"}`
	exact := base + strings.Repeat(" ", limit-len(base))
	sink := newAskStreamSink(0, limit, nil)
	sink.Write([]byte(exact + "\n"))
	snap := sink.finish()
	if snap.oversizedFrames != 0 || !snap.sawResult {
		t.Fatalf("exact-limit frame: oversized=%d saw=%v", snap.oversizedFrames, snap.sawResult)
	}
	// One byte past the limit (with CRLF accounted for) is oversized.
	sink2 := newAskStreamSink(0, limit, nil)
	sink2.Write([]byte(exact + " \r\n"))
	sink2.Write([]byte(`{"type":"result","final_output":"kept"}` + "\n"))
	snap2 := sink2.finish()
	if snap2.oversizedFrames != 1 || !snap2.oversizedResult {
		t.Fatalf("limit+1 frame: oversized=%d result=%v", snap2.oversizedFrames, snap2.oversizedResult)
	}
}

func TestAskOversizedResultWithoutLaterResult(t *testing.T) {
	sink := newAskStreamSink(0, 128, nil)
	sink.Write([]byte(`{"type":"result","data":"` + strings.Repeat("x", 200) + "\"}\n"))
	o := resolveAskStream(fxStreams{askStream: sink.finish()}, false)
	out, _, problem := o.presentation()
	if out != "" || !o.truncated || !strings.Contains(problem, "result frame exceeded") {
		t.Fatalf("out=%q truncated=%v problem=%q", out, o.truncated, problem)
	}
}

// --- Q3: replayed start after terminal eviction ------------------------------

func TestAskToolStartReplayAfterTerminalEviction(t *testing.T) {
	dec := newAskStreamDecoder()
	pair := func(id int) {
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"id-%d","name":"read"}`, id))
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"id-%d","name":"read","status":"done"}`, id))
	}
	for i := range maxAskTerminalTools + 1 {
		pair(i)
	}
	if dec.totalTools != maxAskTerminalTools+1 || dec.toolCountsIncomplete {
		t.Fatalf("setup: total=%d incomplete=%v", dec.totalTools, dec.toolCountsIncomplete)
	}
	// Replayed start alone: recognized by the ID summary, counts exact.
	dec.feedBytes([]byte(`{"type":"tool_start","call_id":"id-0","name":"read"}`))
	if dec.totalTools != maxAskTerminalTools+1 || len(dec.active) != 0 || dec.toolCountsIncomplete {
		t.Fatalf("replayed start: total=%d active=%d incomplete=%v", dec.totalTools, len(dec.active), dec.toolCountsIncomplete)
	}
	// Its replayed end is an unmatched end for an evicted ID: counts stay
	// put and the summary falls back to the untracked notice.
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"id-0","name":"read","status":"done"}`))
	if dec.totalTools != maxAskTerminalTools+1 || dec.completedCount != maxAskTerminalTools+1 || !dec.toolCountsIncomplete {
		t.Fatalf("replayed pair: total=%d done=%d incomplete=%v", dec.totalTools, dec.completedCount, dec.toolCountsIncomplete)
	}
	if got := dec.progressSummary(); !strings.HasPrefix(got, "Some tool activity is untracked") {
		t.Fatalf("summary=%q", got)
	}
}

func TestAskSeenSummaryEvictionFallsBackToUntracked(t *testing.T) {
	dec := newAskStreamDecoder()
	pair := func(id int) {
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_start","call_id":"pair-%d","name":"read"}`, id))
		dec.feedBytes(fmt.Appendf(nil, `{"type":"tool_end","call_id":"pair-%d","name":"read","status":"done"}`, id))
	}
	for i := range maxAskSeenToolIDs + 16 {
		pair(i)
	}
	if len(dec.seen) != maxAskSeenToolIDs || len(dec.seenRing) != maxAskSeenToolIDs || !dec.seenEvicted {
		t.Fatalf("seen summary unbounded or not evicted: seen=%d ring=%d evicted=%v", len(dec.seen), len(dec.seenRing), dec.seenEvicted)
	}
	// Past the summary's range a new start can no longer be distinguished
	// from a replay: count it, but surface uncertainty.
	dec.feedBytes([]byte(`{"type":"tool_start","call_id":"pair-new","name":"read"}`))
	if !dec.toolCountsIncomplete {
		t.Fatalf("post-summary start kept exact claim: summary=%q", dec.progressSummary())
	}
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"pair-new","name":"read","status":"done"}`))
	if dec.totalTools != maxAskSeenToolIDs+17 {
		t.Fatalf("total=%d", dec.totalTools)
	}
}

// --- M1: short fields must not pin padded frames ------------------------------

func sharesBacking(s, orig string) bool {
	sp, op := unsafe.StringData(s), unsafe.StringData(orig)
	if sp == nil || op == nil {
		return false
	}
	base := uintptr(unsafe.Pointer(op))
	return uintptr(unsafe.Pointer(sp)) >= base && uintptr(unsafe.Pointer(sp)) < base+uintptr(len(orig))
}

func TestAskToolNameDetachesFromPaddedFrame(t *testing.T) {
	paddedName := strings.Repeat(" ", 128<<10) + "read"
	got := askToolName(paddedName)
	if got != "read" || sharesBacking(got, paddedName) {
		t.Fatalf("padded name retained frame backing: %q shares=%v", got, sharesBacking(got, paddedName))
	}
	paddedStatus := "done" + strings.Repeat(" ", 128<<10)
	gotStatus := askToolTerminal(paddedStatus)
	if gotStatus != "done" || sharesBacking(gotStatus, paddedStatus) {
		t.Fatalf("padded status retained frame backing: %q shares=%v", gotStatus, sharesBacking(gotStatus, paddedStatus))
	}
	// Ordinary short inputs stay zero-copy.
	small := "read"
	if got := askToolName(small); unsafe.StringData(got) != unsafe.StringData(small) {
		t.Fatal("short name was cloned unnecessarily")
	}
	// A genuinely long name still truncates on a rune boundary.
	long := strings.Repeat("界", 100)
	if got := askToolName(long); len(got) > maxAskToolNameBytes || !strings.HasPrefix(long, got) {
		t.Fatalf("long name bound wrong: %q", got)
	}
	// End-to-end through the decoder: padded fields show bounded text.
	dec := newAskStreamDecoder()
	dec.feedBytes([]byte(`{"type":"tool_end","call_id":"id-0","name":"` + paddedName + `","status":"done` + strings.Repeat(" ", 1024) + `"}`))
	if got := dec.terminal["id-0"].name; got != "read" || sharesBacking(got, paddedName) {
		t.Fatalf("terminal name: %q shares=%v", got, sharesBacking(got, paddedName))
	}
}

// --- Zero-copy sink: retained fields must not alias the caller's buffer -----

func TestAskSinkZeroCopyDoesNotRetainCallerBuffer(t *testing.T) {
	sink := newAskStreamSink(0, maxAskResultFrame, nil)
	buf := []byte(`{"type":"tool_start","call_id":"id-0","name":"read"}` + "\n")
	sink.Write(buf)
	// io.Copy reuses its buffer; corrupting it must not corrupt the
	// already-decoded tool state.
	for i := range buf {
		buf[i] = 'x'
	}
	sink.Write([]byte(`{"type":"result","final_output":"kept","session_id":"sess-1"}` + "\n"))
	snap := sink.finish()
	if snap.result.SessionID != "sess-1" || snap.result.FinalOutput != "kept" {
		t.Fatalf("result mutated via caller buffer: %+v", snap.result)
	}
	if !strings.Contains(snap.toolProgress, "read running") {
		t.Fatalf("tool state mutated via caller buffer: %q", snap.toolProgress)
	}
	// A multi-frame single write mixes zero-copy frames with a buffered
	// frame split across writes; all must decode.
	sink2 := newAskStreamSink(0, maxAskResultFrame, nil)
	sink2.Write([]byte(`{"type":"tool_start","call_id":"a","name":"read"}` + "\n{\"type\":\"tool_end\",\"call_id\":\"a\",\"sta"))
	sink2.Write([]byte(`tus":"done"}` + "\n" + `{"type":"result","final_output":"kept"}` + "\n"))
	snap2 := sink2.finish()
	if !snap2.sawResult || snap2.result.FinalOutput != "kept" || !strings.Contains(snap2.toolProgress, "read done") {
		t.Fatalf("mixed paths: %+v progress=%q", snap2.result, snap2.toolProgress)
	}
}

// --- M2: tool_calls counted without copying elements --------------------------

func TestAskToolCallsCountOnlyDecoding(t *testing.T) {
	t.Run("nested_items_counted", func(t *testing.T) {
		stdout := `{"final_output":"kept","tool_calls":[{"text":"` + strings.Repeat("x", 4096) + `"},{"nested":{"a":[1,2,3]}},42]}`
		answer, meta, problem := resolveAskOutcome(fxStreams{stdout: stdout}).presentation()
		if answer != "kept" || !strings.Contains(meta, "3 tool call(s)") || problem != "" {
			t.Fatalf("answer=%q meta=%q problem=%q", answer, meta, problem)
		}
	})
	t.Run("stream_result_counted", func(t *testing.T) {
		sink := newAskStreamSink(0, maxAskResultFrame, nil)
		sink.Write([]byte(`{"type":"result","final_output":"kept","tool_calls":[{"a":1},{"b":2}]}` + "\n"))
		answer, meta, problem := resolveAskStream(fxStreams{askStream: sink.finish()}, false).presentation()
		if answer != "kept" || !strings.Contains(meta, "2 tool call(s)") || problem != "" {
			t.Fatalf("answer=%q meta=%q problem=%q", answer, meta, problem)
		}
	})
	for name, stdout := range map[string]string{
		"empty_array": `{"final_output":"kept","tool_calls":[]}`,
		"null":        `{"final_output":"kept","tool_calls":null}`,
		"missing":     `{"final_output":"kept"}`,
	} {
		t.Run(name, func(t *testing.T) {
			answer, meta, problem := resolveAskOutcome(fxStreams{stdout: stdout}).presentation()
			if answer != "kept" || strings.Contains(meta, "tool call") || problem != "" {
				t.Fatalf("answer=%q meta=%q problem=%q", answer, meta, problem)
			}
		})
	}
	for name, stdout := range map[string]string{
		"non_array":       `{"final_output":"kept","tool_calls":{"a":1}}`,
		"damaged_element": `{"final_output":"kept","tool_calls":[{"a":}]}`,
		"string_value":    `{"final_output":"kept","tool_calls":"nope"}`,
	} {
		t.Run(name, func(t *testing.T) {
			o := resolveAskOutcome(fxStreams{stdout: stdout})
			if o.parsed {
				t.Fatalf("malformed tool_calls parsed as valid: %+v", o.result)
			}
			if _, _, problem := o.presentation(); problem == "" {
				t.Fatal("malformed tool_calls produced no problem")
			}
		})
	}
}
