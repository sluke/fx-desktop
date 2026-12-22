package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestCommandTurnFailurePausesQueuedPrompts verifies that /compact and /rename
// returning stopReason failed or refusal pause queued messages (with both
// steering enabled and disabled), preserve original row IDs and visible
// reasons, do not create retry entries or user rows for commands, and wait for
// explicit resume or discard.
func TestCommandTurnFailurePausesQueuedPrompts(t *testing.T) {
	for _, steering := range []bool{false, true} {
		for _, cmd := range []string{"/compact", "/rename fixture"} {
			for _, reason := range []string{"failed", "refusal"} {
				name := strings.TrimPrefix(cmd, "/") + "/" + reason
				if steering {
					name += "/steer"
				} else {
					name += "/nosteer"
				}
				t.Run(name, func(t *testing.T) {
					h := newPipeHarness(t, steering)
					h.chat.compactAdvertised = true
					h.chat.renameAdvertised = true
					s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
					s.sendDraft(cmd, nil)
					p := h.read("session/prompt")
					if !strings.Contains(string(p.Params), cmd) {
						t.Fatal("missing command")
					}
					if !s.sendDraft("hold until explicit resume", nil) || h.chat.snapshot().Queued != 1 {
						t.Fatal("failed to enqueue follow-up")
					}
					if !s.sendDraft("second queued", nil) || h.chat.snapshot().Queued != 2 {
						t.Fatal("failed to enqueue second follow-up")
					}
					before := h.chat.snapshot()
					if len(before.Messages) != 2 {
						t.Fatalf("command created unexpected transcript row: %+v", before.Messages)
					}
					firstID, secondID := before.Messages[0].ID, before.Messages[1].ID

					h.reply(p, reason)
					st := awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy })
					if st.PausedQueued != 2 || st.Queued != 0 {
						t.Fatalf("paused=%d queued=%d, want 2/0", st.PausedQueued, st.Queued)
					}
					if !strings.Contains(st.Problem, reason) {
						t.Fatalf("problem=%q does not preserve %q", st.Problem, reason)
					}
					if st.failed != nil {
						t.Fatalf("command failure must not create failedPrompt retry entry: %+v", st.failed)
					}
					if len(st.Messages) != 2 || st.Messages[0].ID != firstID || st.Messages[1].ID != secondID ||
						st.Messages[0].Status != "paused" || st.Messages[1].Status != "paused" {
						t.Fatalf("paused rows lost IDs or status: %+v", st.Messages)
					}

					// Explicit resume sends both in FIFO order, each once.
					if !h.chat.resumeQueued() {
						t.Fatal("resumeQueued refused")
					}
					if h.chat.resumeQueued() {
						t.Fatal("duplicate resumeQueued accepted while busy")
					}
					m1 := h.read("session/prompt")
					if !strings.Contains(string(m1.Params), "hold until explicit resume") {
						t.Fatalf("first resumed prompt = %s", m1.Params)
					}
					h.reply(m1, "end_turn")
					m2 := h.read("session/prompt")
					if !strings.Contains(string(m2.Params), "second queued") {
						t.Fatalf("second resumed prompt = %s", m2.Params)
					}
					h.finish(m2, "end_turn")

					final := h.chat.snapshot()
					if final.PausedQueued != 0 || final.Queued != 0 {
						t.Fatalf("queue not drained after resume: %+v", final)
					}
					waitClosed(t, h.chat.producers.stop(), "leaked stats producer after resume")
				})
			}
		}
	}
}

// TestCommandTurnDiscardAndTerminalStates covers discard (never sends), RPC
// error, stop/cancelled, close, FIFO success with two queued messages, and
// stale turnGen without leaking producers.
func TestCommandTurnDiscardAndTerminalStates(t *testing.T) {
	t.Run("discard after failed command never sends", func(t *testing.T) {
		h := newPipeHarness(t, true)
		h.chat.compactAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/compact", nil)
		p := h.read("session/prompt")
		if !s.sendDraft("do not send", nil) {
			t.Fatal("failed to queue")
		}
		h.reply(p, "failed")
		awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy && s.PausedQueued == 1 })
		if dropped := h.chat.discardQueued(); dropped != 1 {
			t.Fatalf("discardQueued = %d, want 1", dropped)
		}
		if st := h.chat.snapshot(); st.PausedQueued != 0 || st.Queued != 0 {
			t.Fatalf("queue remained after discard: %+v", st)
		}
		waitClosed(t, h.chat.producers.stop(), "leaked producer after discard")
	})

	t.Run("rpc error pauses queue without retry entry", func(t *testing.T) {
		h := newPipeHarness(t, true)
		h.chat.renameAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/rename title", nil)
		p := h.read("session/prompt")
		if !s.sendDraft("queued behind rpc error", nil) {
			t.Fatal("failed to queue")
		}
		h.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      p.ID,
			"error":   map[string]any{"code": -32000, "message": "rename rpc boom"},
		})
		st := awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy })
		if st.PausedQueued != 1 || st.Queued != 0 || !strings.Contains(st.Problem, "rename rpc boom") || st.failed != nil {
			t.Fatalf("unexpected state after rpc error: %+v", st)
		}
		waitClosed(t, h.chat.producers.stop(), "leaked producer after rpc error")
	})

	t.Run("stop pauses queue", func(t *testing.T) {
		h := newPipeHarness(t, true)
		h.chat.compactAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/compact", nil)
		p := h.read("session/prompt")
		if !s.sendDraft("queued behind stop", nil) {
			t.Fatal("failed to queue")
		}
		h.chat.stopTurn()
		_ = h.read("session/cancel")
		h.reply(p, "end_turn")
		st := awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy })
		if st.PausedQueued != 1 || st.Queued != 0 || !strings.Contains(st.Problem, "cancelled") {
			t.Fatalf("unexpected state after stop: %+v", st)
		}
		waitClosed(t, h.chat.producers.stop(), "leaked producer after stop")
	})

	t.Run("close clears queue", func(t *testing.T) {
		h := newPipeHarness(t, true)
		ctx, cancel := context.WithCancel(h.ctx)
		h.chat.ctx = ctx
		h.chat.cancel = cancel
		h.chat.closedDone = make(chan struct{})
		h.chat.processDone = make(chan struct{})
		h.chat.compactAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/compact", nil)
		p := h.read("session/prompt")
		if !s.sendDraft("queued behind close", nil) {
			t.Fatal("failed to queue")
		}
		h.chat.Close()
		_ = h.toClient.Encode(map[string]any{"jsonrpc": "2.0", "id": p.ID, "result": map[string]any{"stopReason": "end_turn"}})
		waitClosed(t, h.chat.producers.stop(), "leaked producer after close")
		st := h.chat.snapshot()
		if st.Queued != 0 || st.PausedQueued != 0 {
			t.Fatalf("closed session kept queued messages: %+v", st)
		}
	})

	t.Run("two queued messages drain FIFO on success", func(t *testing.T) {
		h := newPipeHarness(t, true)
		h.chat.compactAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/compact", nil)
		p := h.read("session/prompt")
		if !s.sendDraft("first-fifo", nil) || !s.sendDraft("second-fifo", nil) {
			t.Fatal("failed to enqueue two prompts")
		}
		h.reply(p, "end_turn")
		m1 := h.read("session/prompt")
		if !strings.Contains(string(m1.Params), "first-fifo") {
			t.Fatalf("got %s, want first-fifo", m1.Params)
		}
		h.reply(m1, "end_turn")
		m2 := h.read("session/prompt")
		if !strings.Contains(string(m2.Params), "second-fifo") {
			t.Fatalf("got %s, want second-fifo", m2.Params)
		}
		h.finish(m2, "end_turn")
		waitClosed(t, h.chat.producers.stop(), "leaked producer after FIFO drain")
	})

	t.Run("stale turnGen does not clobber newer turn or leak producer", func(t *testing.T) {
		h := newPipeHarness(t, true)
		h.chat.compactAdvertised = true
		s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
		s.sendDraft("/compact", nil)
		p := h.read("session/prompt")
		// Advance turnGen to simulate a superseded turn before the reply lands.
		h.chat.mu.Lock()
		h.chat.turnGen++
		h.chat.mu.Unlock()
		h.reply(p, "failed")
		// Producer for the stale command turn must still exit cleanly.
		done := h.chat.producers.stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("stale turnGen leaked stats producer")
		}
		if st := h.chat.snapshot(); st.Problem != "" || !st.Busy {
			t.Fatalf("stale completion modified newer turn state: %+v", st)
		}
	})
}
