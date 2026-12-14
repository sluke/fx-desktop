package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/conversation"
	"fx-desktop/internal/workspace"
)

// Formal regressions for the 2026-12-14 review plan (A-F), migrated from
// the isolated probes with independent names. The probes in
// .tmp/review-20261214-44de0db remain as the before/after对照.

// --- A1: a late steer failure belongs to its own turn -----------------------

func startSteerForFailure(t *testing.T, h *pipeHarness, text string) (done chan struct{}, steerID any) {
	t.Helper()
	c := h.chat
	c.mu.Lock()
	d := c.beginSteerLocked(text)
	c.mu.Unlock()
	done = make(chan struct{})
	go func() { defer close(done); c.deliverSteer(c.client, "s", d, text, nil) }()
	p := h.read("session/prompt")
	return done, p.ID
}

func rejectSteer(t *testing.T, h *pipeHarness, done chan struct{}, id any, msg string) {
	t.Helper()
	h.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32600, "message": msg}})
	select {
	case <-done:
	case <-h.ctx.Done():
		t.Fatal("steer callback missing")
	}
}

func TestSteerFailureInCurrentTurnReportsProblem(t *testing.T) {
	h := newPipeHarness(t, true)
	c := h.chat
	if !c.submit("turn A", nil, nil) {
		t.Fatal("submit A")
	}
	a := h.read("session/prompt")
	done, steerID := startSteerForFailure(t, h, "steer A")
	rejectSteer(t, h, done, steerID, "steer rejected")

	got := c.snapshot()
	if !got.Busy || !strings.Contains(got.Problem, "steer rejected") {
		t.Fatalf("current-turn steer failure: busy=%v problem=%q", got.Busy, got.Problem)
	}
	_, _, statuses := userRows(got)
	if !slices.Contains(statuses, "failed") {
		t.Fatalf("steer row not marked failed: statuses=%q", statuses)
	}
	// h.finish cannot be used here: awaitChat treats any Problem as fatal
	// while waiting, and the problem under test is set on purpose.
	h.reply(a, "end_turn")
	for deadline := time.Now().Add(5 * time.Second); ; {
		if !c.snapshot().Busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("turn A did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLateSteerFailureDoesNotFailNextTurn(t *testing.T) {
	h := newPipeHarness(t, true)
	c := h.chat
	if !c.submit("turn A", nil, nil) {
		t.Fatal("submit A")
	}
	a := h.read("session/prompt")
	done, steerID := startSteerForFailure(t, h, "steer A")
	h.finish(a, "end_turn")

	if !c.submit("turn B", nil, nil) {
		t.Fatal("submit B")
	}
	b := h.read("session/prompt")
	// B already has its own problem; the late A failure must not overwrite it.
	c.mu.Lock()
	c.permission = &conversation.Permission{ID: "b-tool"}
	c.problem = "B problem"
	c.mu.Unlock()

	rejectSteer(t, h, done, steerID, "old A rejected")
	got := c.snapshot()
	if !got.Busy || got.Problem != "B problem" || got.Permission == nil {
		t.Fatalf("late failure leaked into B: busy=%v problem=%q permission=%v", got.Busy, got.Problem, got.Permission)
	}
	// The failure is still recorded on the steer row it belongs to.
	texts, _, statuses := userRows(got)
	steerIdx := slices.Index(texts, "steer A")
	if steerIdx < 0 || statuses[steerIdx] != "failed" {
		t.Fatalf("original steer row lost its failure: texts=%q statuses=%q", texts, statuses)
	}
	h.reply(b, "end_turn")
}

func TestLateSteerFailureBetweenTurnsStaysOffGlobalProblem(t *testing.T) {
	h := newPipeHarness(t, true)
	c := h.chat
	if !c.submit("turn A", nil, nil) {
		t.Fatal("submit A")
	}
	a := h.read("session/prompt")
	done, steerID := startSteerForFailure(t, h, "steer A")
	h.finish(a, "end_turn")

	rejectSteer(t, h, done, steerID, "old A rejected")
	got := c.snapshot()
	if got.Busy || got.Problem != "" {
		t.Fatalf("between-turns late failure published globally: busy=%v problem=%q", got.Busy, got.Problem)
	}
	texts, _, statuses := userRows(got)
	if idx := slices.Index(texts, "steer A"); idx < 0 || statuses[idx] != "failed" {
		t.Fatalf("steer row not marked: texts=%q statuses=%q", texts, statuses)
	}
}

func TestLateSteerFailureAfterCloseIsDropped(t *testing.T) {
	h := newPipeHarness(t, true)
	c := h.chat
	if !c.submit("turn A", nil, nil) {
		t.Fatal("submit A")
	}
	a := h.read("session/prompt")
	done, steerID := startSteerForFailure(t, h, "steer A")
	c.mu.Lock()
	c.closed = true
	c.problem = "before close"
	c.mu.Unlock()

	rejectSteer(t, h, done, steerID, "old A rejected")
	got := c.snapshot()
	if got.Problem != "before close" {
		t.Fatalf("closed session took late failure: problem=%q", got.Problem)
	}
	_, _, statuses := userRows(got)
	if slices.Contains(statuses, "failed") {
		t.Fatalf("closed session marked a row: statuses=%q", statuses)
	}
	h.reply(a, "end_turn")
}

// --- A2: steering bindings are turn-scoped ----------------------------------

func TestSteeringRequestIDEchoReuseAcrossTurns(t *testing.T) {
	h := newPipeHarness(t, true)
	var firstIDs []uint64
	for turn, txt := range []string{"first", "second"} {
		if !h.chat.submit("main-"+txt, nil, nil) {
			t.Fatal("submit")
		}
		p := h.read("session/prompt")
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": txt}, "_meta": map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": 7}}}})
		h.finish(p, "end_turn")
		if turn == 0 {
			_, ids, _ := userRows(h.chat.snapshot())
			firstIDs = ids
		}
	}
	rows, ids, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"main-first", "first", "main-second", "second"}) {
		t.Fatalf("cross-turn overwrite: %q", rows)
	}
	if len(ids) != 4 || ids[0] != firstIDs[0] || ids[1] != firstIDs[1] {
		t.Fatalf("first-turn row IDs changed: before=%v after=%v", firstIDs, ids)
	}
}

func TestSteeringEchoChunksMergeWithinTurn(t *testing.T) {
	h := newPipeHarness(t, true)
	if !h.chat.submit("main", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	for _, chunk := range []string{"sec", "ond"} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": chunk}, "_meta": map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": 9}}}})
	}
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"main", "second"}) {
		t.Fatalf("same-turn steer chunks did not merge: %q", rows)
	}
}

// --- B: remote short messages vs the local echo -----------------------------

func TestShortRemotePrefixPreservedWhenFullEchoArrives(t *testing.T) {
	h := newPipeHarness(t, false)
	img := []promptImage{{Name: "pic.png", MimeType: "image/png", Data: []byte("png")}}
	if !h.chat.submit("Hello world", img, nil) {
		t.Fatal("submit")
	}
	localID := h.chat.snapshot().Messages[0].ID
	p := h.read("session/prompt")
	for _, pair := range [][2]string{{"short", "Hello"}, {"real", "Hello world"}} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
	}
	h.finish(p, "end_turn")
	snap := h.chat.snapshot()
	rows, ids, _ := userRows(snap)
	if !slices.Equal(rows, []string{"Hello world", "Hello"}) {
		t.Fatalf("short remote lost: %q", rows)
	}
	if ids[0] != localID || !slices.Equal(snap.Messages[0].Images, []string{"pic.png"}) {
		t.Fatalf("local row mutated: id=%d want %d images=%v", ids[0], localID, snap.Messages[0].Images)
	}
}

func TestShortRemoteInterleavedChunksPreserved(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("Hello world", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	for _, pair := range [][2]string{{"short", "Hel"}, {"real", "Hello "}, {"short", "lo"}, {"real", "world"}} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
	}
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"Hello world", "Hello"}) {
		t.Fatalf("interleaved remote lost: %q", rows)
	}
}

func TestShortRemotePrefixChinesePreserved(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("你好世界", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	for _, pair := range [][2]string{{"short", "你好"}, {"real", "你好世界"}} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
	}
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"你好世界", "你好"}) {
		t.Fatalf("chinese short remote lost: %q", rows)
	}
}

func TestLoneIncompletePrefixIsSwallowedAtTurnEnd(t *testing.T) {
	for _, reason := range []string{"end_turn", "cancelled"} {
		t.Run(reason, func(t *testing.T) {
			h := newPipeHarness(t, false)
			if !h.chat.submit("Hello world", nil, nil) {
				t.Fatal("submit")
			}
			p := h.read("session/prompt")
			h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "short", "content": map[string]string{"type": "text", "text": "Hello"}})
			h.finish(p, reason)
			rows, _, _ := userRows(h.chat.snapshot())
			if !slices.Equal(rows, []string{"Hello world"}) {
				t.Fatalf("lone incomplete prefix duplicated the local row: %q", rows)
			}
		})
	}
}

func TestPendingPrefixAfterConfirmedEchoFlushesAtFinish(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("Hello world", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	// The echo confirms first; a distinct short message afterwards is
	// independent even though it never completes against the local text.
	h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "real", "content": map[string]string{"type": "text", "text": "Hello world"}})
	h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "short", "content": map[string]string{"type": "text", "text": "Hello"}})
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"Hello world", "Hello"}) {
		t.Fatalf("post-echo short remote lost: %q", rows)
	}
}

func TestPendingEchoCapsKeepOverflowVerbatim(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("Hello world", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	prefixes := []string{"H", "He", "Hel", "Hell", "Hello", "Hello ", "Hello w", "Hello wo"}
	for i, txt := range prefixes {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": fmt.Sprintf("p%d", i), "content": map[string]string{"type": "text", "text": txt}})
	}
	// Candidate cap reached: the next distinct prefix is kept verbatim.
	h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "overflow", "content": map[string]string{"type": "text", "text": "Hello wor"}})
	// A full match is exempt from the cap and confirms the echo.
	h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "real", "content": map[string]string{"type": "text", "text": "Hello world"}})
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	// The overflow row arrived after the pending prefixes.
	want := append([]string{"Hello world"}, prefixes...)
	want = append(want, "Hello wor")
	if !slices.Equal(rows, want) {
		t.Fatalf("cap overflow handling: got %q want %q", rows, want)
	}
}

func TestShortRemotePreservedAcrossIdenticalSubmissions(t *testing.T) {
	h := newPipeHarness(t, false)
	for i := range 2 {
		if !h.chat.submit("same", nil, nil) {
			t.Fatal("submit")
		}
		p := h.read("session/prompt")
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": fmt.Sprintf("short-%d", i), "content": map[string]string{"type": "text", "text": "sa"}})
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": fmt.Sprintf("real-%d", i), "content": map[string]string{"type": "text", "text": "same"}})
		h.finish(p, "end_turn")
	}
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"same", "sa", "same", "sa"}) {
		t.Fatalf("identical submissions lost a short remote: %q", rows)
	}
}

// --- C: empty replayed row continuation -------------------------------------

func TestEmptyReplayedAssistantRowContinuationCompletes(t *testing.T) {
	for _, chunks := range [][]string{{"ok"}, {"o", "k"}} {
		h := newPipeHarness(t, false)
		update := func(text string) {
			h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a", "content": map[string]string{"type": "text", "text": text}})
		}
		update("")
		before := awaitChat(t, h.chat, func(s chatSnapshot) bool { return len(s.Messages) == 1 })
		h.chat.mu.Lock()
		h.chat.finishMessagesLocked()
		h.chat.mu.Unlock()
		go h.chat.continueLoadedTurn(h.chat.client, "s")
		req := h.read("session/prompt")
		for _, chunk := range chunks {
			update(chunk)
		}
		during := awaitChat(t, h.chat, func(s chatSnapshot) bool { return len(s.Messages) == 1 && s.Messages[0].Text == "ok" })
		h.finish(req, "end_turn")
		final := h.chat.snapshotForView()
		if during.Messages[0].Done || len(final.Messages) != 1 || final.Messages[0].ID != before.Messages[0].ID || !final.Messages[0].Done || final.Messages[0].Text != "ok" {
			t.Fatalf("chunks=%v during.Done=%v after end_turn: %+v", chunks, during.Messages[0].Done, final.Messages)
		}
		h.chat.mu.Lock()
		residual := len(h.chat.reopenedRows) + len(h.chat.streams)
		h.chat.mu.Unlock()
		if residual != 0 {
			t.Fatalf("chunks=%v left %d reopened/stream entries", chunks, residual)
		}
	}
}

func TestEmptyReplayedRowContinuationSettlesOnCancelAndFailure(t *testing.T) {
	run := func(t *testing.T, fail bool) {
		h := newPipeHarness(t, false)
		h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a", "content": map[string]string{"type": "text", "text": ""}})
		awaitChat(t, h.chat, func(s chatSnapshot) bool { return len(s.Messages) == 1 })
		h.chat.mu.Lock()
		h.chat.finishMessagesLocked()
		h.chat.mu.Unlock()
		go h.chat.continueLoadedTurn(h.chat.client, "s")
		req := h.read("session/prompt")
		h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a", "content": map[string]string{"type": "text", "text": "ok"}})
		if fail {
			h.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "boom"}})
			awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy })
		} else {
			h.finish(req, "cancelled")
		}
		final := h.chat.snapshotForView()
		if len(final.Messages) != 1 || !final.Messages[0].Done || final.Messages[0].Text != "ok" {
			t.Fatalf("fail=%v final: %+v", fail, final.Messages)
		}
	}
	t.Run("cancelled", func(t *testing.T) { run(t, false) })
	t.Run("failed", func(t *testing.T) { run(t, true) })
}

func TestReopenedEmptyRowShiftsWithOlderHistoryPrepend(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	c.sessionID = "s"
	c.historyCursor = json.RawMessage(`{"n":2}`)
	idx := c.appendLocked("assistant", "assistant:a", "")
	c.finishMessagesLocked()
	if c.finishedThrough != 1 || !c.messages[idx].Done {
		t.Fatalf("setup: finishedThrough=%d done=%v", c.finishedThrough, c.messages[idx].Done)
	}
	c.appendStreamText(idx, "ok")
	if c.messages[idx].Done || len(c.reopenedRows) != 1 {
		t.Fatalf("empty continuation did not reopen: done=%v reopened=%v", c.messages[idx].Done, c.reopenedRows)
	}
	page := builtHistoryPage{messages: []conversation.Message{
		{Role: "assistant", Text: "p1"},
		{Role: "assistant", Text: "p2"},
	}}
	if !c.publishOlderHistoryLocked("s", 0, json.RawMessage(`{"n":2}`), page, json.RawMessage(`{"n":1}`), false, false) {
		t.Fatal("publish refused")
	}
	if len(c.reopenedRows) != 1 {
		t.Fatalf("reopened index did not shift: %v", c.reopenedRows)
	}
	if _, ok := c.reopenedRows[2]; !ok {
		t.Fatalf("reopened row at %v, want index 2", c.reopenedRows)
	}
	view := c.snapshotForView()
	if len(view.Messages) != 3 || view.Messages[2].Text != "ok" || view.Messages[2].Done {
		t.Fatalf("view after prepend: %+v", view.Messages)
	}
	c.finishMessagesLocked()
	view = c.snapshotForView()
	if !view.Messages[2].Done || view.Messages[2].Text != "ok" || len(c.reopenedRows) != 0 || len(c.streams) != 0 {
		t.Fatalf("finish after prepend: %+v reopened=%v streams=%v", view.Messages[2], c.reopenedRows, c.streams)
	}
	c.Close()
}

// --- D: diff attribution ------------------------------------------------------

func TestToolContentEmptyFirstDiffAttribution(t *testing.T) {
	t.Run("empty_then_real", func(t *testing.T) {
		_, d := toolContent([]byte(`[{"type":"diff","path":"empty.go","oldText":"","newText":""},{"type":"diff","path":"real.go","newText":"added"}]`))
		if d == nil || d.Path != "real.go" || len(d.Lines) != 1 || d.Lines[0] != (workspace.DiffLine{Kind: workspace.DiffAdd, Text: "added"}) {
			t.Fatalf("diff = %+v", d)
		}
	})
	t.Run("all_empty_keeps_first_fallback_path", func(t *testing.T) {
		_, d := toolContent([]byte(`[{"type":"diff","path":"empty.go","oldText":"","newText":""},{"type":"diff","path":"also.go","oldText":"","newText":""}]`))
		if d == nil || d.Path != "empty.go" || len(d.Lines) != 0 {
			t.Fatalf("diff = %+v", d)
		}
	})
	t.Run("pathless_lines_do_not_borrow_empty_path", func(t *testing.T) {
		_, d := toolContent([]byte(`[{"type":"diff","path":"empty.go","oldText":"","newText":""},{"type":"diff","path":"","newText":"U1"}]`))
		if d == nil || d.Path != "" || len(d.Lines) != 1 || d.Lines[0].Text != "U1" {
			t.Fatalf("diff = %+v", d)
		}
	})
	t.Run("empty_between_same_file_adds_no_marker", func(t *testing.T) {
		_, d := toolContent([]byte(`[{"type":"diff","path":"z.go","oldText":"","newText":""},{"type":"diff","path":"a.go","newText":"A1"},{"type":"diff","path":"b.go","oldText":"","newText":""},{"type":"diff","path":"a.go","newText":"A2"}]`))
		want := []workspace.DiffLine{{Kind: workspace.DiffAdd, Text: "A1"}, {Kind: workspace.DiffAdd, Text: "A2"}}
		if d == nil || d.Path != "a.go" || !slices.Equal(d.Lines, want) {
			t.Fatalf("diff = %+v", d)
		}
	})
	t.Run("empty_then_A_B_A_markers", func(t *testing.T) {
		_, d := toolContent([]byte(`[{"type":"diff","path":"z.go","oldText":"","newText":""},{"type":"diff","path":"a.go","newText":"A1"},{"type":"diff","path":"b.go","newText":"B1"},{"type":"diff","path":"a.go","newText":"A2"}]`))
		want := []workspace.DiffLine{
			{Kind: workspace.DiffAdd, Text: "A1"},
			{Kind: workspace.DiffContext, Text: "b.go"},
			{Kind: workspace.DiffAdd, Text: "B1"},
			{Kind: workspace.DiffContext, Text: "a.go"},
			{Kind: workspace.DiffAdd, Text: "A2"},
		}
		if d == nil || d.Path != "a.go" || !slices.Equal(d.Lines, want) {
			t.Fatalf("diff = %+v", d)
		}
	})
	t.Run("empty_counts_toward_eight_block_budget", func(t *testing.T) {
		raw := `[{"type":"diff","path":"z.go","oldText":"","newText":""}`
		for range 7 {
			raw += `,{"type":"diff","path":"a.go","newText":"L"}`
		}
		raw += `]`
		_, d8 := toolContent([]byte(raw))
		if d8 == nil || d8.Truncated || d8.Path != "a.go" || len(d8.Lines) != 7 {
			t.Fatalf("8 blocks incl empty: %+v", d8)
		}
		raw9 := raw[:len(raw)-1] + `,{"type":"diff","path":"b.go","newText":"L9"}]`
		_, d9 := toolContent([]byte(raw9))
		if d9 == nil || !d9.Truncated || d9.Path != "a.go" || len(d9.Lines) != 7 {
			t.Fatalf("9th block: %+v", d9)
		}
	})
	t.Run("empty_then_4000_budget_boundary", func(t *testing.T) {
		text3998 := strings.ReplaceAll(strings.Repeat("a\n", maxDiffLines-2), "\n", `\n`)
		rawExact := `[{"type":"diff","path":"z.go","oldText":"","newText":""},{"type":"diff","path":"a.go","newText":"` + text3998 + `"},{"type":"diff","path":"b.go","newText":"B"}]`
		_, dExact := toolContent([]byte(rawExact))
		if dExact == nil || dExact.Truncated || dExact.Path != "a.go" || len(dExact.Lines) != maxDiffLines {
			t.Fatalf("exact budget: path=%q truncated=%v lines=%d", dExact.Path, dExact.Truncated, len(dExact.Lines))
		}
		text3999 := strings.ReplaceAll(strings.Repeat("a\n", maxDiffLines-1), "\n", `\n`)
		rawOneSlot := `[{"type":"diff","path":"z.go","oldText":"","newText":""},{"type":"diff","path":"a.go","newText":"` + text3999 + `"},{"type":"diff","path":"b.go","newText":"B"}]`
		_, dOne := toolContent([]byte(rawOneSlot))
		if dOne == nil || !dOne.Truncated || dOne.Path != "a.go" || len(dOne.Lines) != maxDiffLines-1 || dOne.Lines[len(dOne.Lines)-1].Text == "b.go" {
			t.Fatalf("one slot left: %+v", dOne)
		}
	})
}

// --- E: benchmark fixture -------------------------------------------------------

func TestHistoryBenchFixtureKeepsToolText(t *testing.T) {
	raw := historyBenchUpdates(102, 0)
	if len(raw) != 230 {
		t.Fatalf("updates=%d, want 230", len(raw))
	}
	page := buildHistoryPage("s", raw)
	tools, withText := 0, 0
	for _, m := range page.messages {
		if m.Role == "tool" {
			tools++
			if strings.Contains(m.Text, "tool output line") {
				withText++
			}
		}
	}
	if tools == 0 || withText != tools {
		t.Fatalf("fixture dropped tool payload: %d/%d tool rows have text", withText, tools)
	}

	// The claimed 256-update page, taken in full.
	raw256 := historyBenchUpdates(114, 0)[:256]
	if len(raw256) != 256 {
		t.Fatalf("updates=%d, want 256", len(raw256))
	}
	page256 := buildHistoryPage("s", raw256)
	if len(page256.messages) != 256 {
		t.Fatalf("decoded rows=%d, want 256", len(page256.messages))
	}
	tools, withText = 0, 0
	for _, m := range page256.messages {
		if m.Role == "tool" {
			tools++
			if strings.Contains(m.Text, "tool output line") {
				withText++
			}
		}
	}
	if tools == 0 || withText != tools {
		t.Fatalf("256 fixture dropped tool payload: %d/%d", withText, tools)
	}
}

// --- F: continuous prepends ---------------------------------------------------

func TestContinuousOlderPrependsKeepOrderAndTailWritable(t *testing.T) {
	const pages, size = 20, 32
	cursors := make([]json.RawMessage, pages+1)
	for i := range pages {
		cursors[i] = json.RawMessage(fmt.Sprint(i + 1))
	}
	c := &chatSession{sessionID: "s", historyCursor: cursors[0], byID: map[string]int{}}
	for p := range pages {
		msgs := make([]conversation.Message, size)
		for j := range msgs {
			msgs[j] = conversation.Message{Role: "assistant", Version: 1, Done: true, Text: fmt.Sprintf("page%d-row%d", p, j)}
		}
		if !c.publishOlderHistoryLocked("s", uint64(p), cursors[p], builtHistoryPage{messages: msgs}, cursors[p+1], false, false) {
			t.Fatalf("publish %d refused", p)
		}
		view := c.snapshotForView()
		if len(view.Messages) != (p+1)*size || view.Messages[0].Text != fmt.Sprintf("page%d-row0", p) {
			t.Fatalf("after page %d: len=%d first=%q", p, len(view.Messages), view.Messages[0].Text)
		}
	}
	view := c.snapshotForView()
	want := make([]string, 0, pages*size)
	for p := pages - 1; p >= 0; p-- {
		for j := range size {
			want = append(want, fmt.Sprintf("page%d-row%d", p, j))
		}
	}
	got := make([]string, len(view.Messages))
	for i, m := range view.Messages {
		got[i] = m.Text
	}
	if !slices.Equal(got, want) {
		t.Fatalf("prepend order wrong:\ngot  %q\nwant %q", got[:4], want[:4])
	}
	if cap(c.messages) > 2*len(c.messages) {
		t.Fatalf("transcript backing kept %d rows for %d rows", cap(c.msgBuf), len(c.messages))
	}
	// Sending right after paging still appends at the tail, and a stream
	// chunk addressed by index lands on the shifted row it names.
	tail := c.appendLocked("user", "", "after paging")
	view = c.snapshotForView()
	if view.Messages[tail].Text != "after paging" || view.Messages[len(view.Messages)-1].Text != "after paging" {
		t.Fatalf("tail append after prepends: %+v", view.Messages[tail])
	}
	c.appendStreamText(0, "!")
	c.finishMessagesLocked()
	if !c.messages[0].Done || !strings.HasSuffix(c.messages[0].Text, "!") {
		t.Fatalf("shifted head row: %+v", c.messages[0])
	}
}

func TestViewDirtyShiftsAcrossPrepend(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	c.sessionID = "s"
	c.historyCursor = json.RawMessage(`{"n":2}`)
	idx := c.appendLocked("assistant", "assistant:a", "before")
	_ = c.snapshotForView()
	c.messages[idx].Text = "after"
	c.markMessageDirtyLocked(idx)
	page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: "old"}}}
	if !c.publishOlderHistoryLocked("s", 0, json.RawMessage(`{"n":2}`), page, json.RawMessage(`{"n":1}`), false, false) {
		t.Fatal("publish refused")
	}
	view := c.snapshotForView()
	if len(view.Messages) != 2 || view.Messages[0].Text != "old" || view.Messages[1].Text != "after" {
		t.Fatalf("dirty edit lost across prepend: %+v", view.Messages)
	}
	c.Close()
}

func TestViewContinuesMergeAcrossPrepend(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	c.sessionID = "s"
	c.historyCursor = json.RawMessage(`{"n":2}`)
	c.appendLocked("assistant", "assistant:a", "hello")
	_ = c.snapshotForView()
	page := builtHistoryPage{messages: []conversation.Message{
		{Role: "assistant", Text: "old "},
		{Role: "assistant", Text: "say "},
	}}
	if !c.publishOlderHistoryLocked("s", 0, json.RawMessage(`{"n":2}`), page, json.RawMessage(`{"n":1}`), false, true) {
		t.Fatal("publish refused")
	}
	view := c.snapshotForView()
	if len(view.Messages) != 2 || view.Messages[0].Text != "old " || view.Messages[1].Text != "say hello" {
		t.Fatalf("continues merge in view: %+v", view.Messages)
	}
	c.Close()
}

func TestCloseReleasesTranscriptSpareCapacity(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	c.sessionID = "s"
	c.historyCursor = json.RawMessage(`{"n":2}`)
	for range 5000 {
		c.appendLocked("assistant", "", "row")
	}
	// One large prepend forces a geometric grow whose spare far exceeds
	// the retention threshold releaseRowSpare keeps.
	page := builtHistoryPage{messages: make([]conversation.Message, 4000)}
	for i := range page.messages {
		page.messages[i] = conversation.Message{Role: "assistant", Text: "old"}
	}
	if !c.publishOlderHistoryLocked("s", 0, json.RawMessage(`{"n":2}`), page, json.RawMessage(`{"n":1}`), false, false) {
		t.Fatal("publish refused")
	}
	rows := len(c.messages)
	if spare := len(c.msgBuf) - rows; spare <= max(rows/2, 1024) {
		t.Fatalf("setup: spare=%d rows=%d buf=%d, want spare above the release threshold", spare, rows, len(c.msgBuf))
	}
	c.Close()
	if len(c.msgBuf) != rows {
		t.Fatalf("close kept spare capacity: buf=%d rows=%d", len(c.msgBuf), rows)
	}
	if got := c.snapshot(); len(got.Messages) != rows {
		t.Fatalf("rows lost on close: %d", len(got.Messages))
	}
}
