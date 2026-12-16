package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
)

type pipeHarness struct {
	t          *testing.T
	ctx        context.Context
	chat       *chatSession
	fromClient *json.Decoder
	toClient   *json.Encoder
	packets    chan acp.Packet
	stop       func()
}

func newPipeHarness(t *testing.T, steering bool) *pipeHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	chat := &chatSession{
		ctx:       ctx,
		ready:     true,
		steering:  steering,
		sessionID: "s",
		byID:      map[string]int{},
	}
	client, fromClient, toClient, stop := acp.NewPipe(chat.event)
	t.Cleanup(stop)
	chat.client = client

	h := &pipeHarness{
		t:          t,
		ctx:        ctx,
		chat:       chat,
		fromClient: fromClient,
		toClient:   toClient,
		packets:    make(chan acp.Packet, 32),
		stop:       stop,
	}
	go func() {
		for {
			var p acp.Packet
			if err := fromClient.Decode(&p); err != nil {
				return
			}
			h.packets <- p
		}
	}()
	return h
}

func (h *pipeHarness) read(method string) acp.Packet {
	h.t.Helper()
	select {
	case p := <-h.packets:
		if p.Method != method {
			h.t.Fatalf("got %s, expected %s", p.Method, method)
		}
		return p
	case <-h.ctx.Done():
		h.t.Fatalf("timed out reading %s", method)
		return acp.Packet{}
	}
}

func (h *pipeHarness) write(v any) {
	h.t.Helper()
	if err := h.toClient.Encode(v); err != nil {
		h.t.Fatal(err)
	}
}

func (h *pipeHarness) update(u map[string]any) {
	h.t.Helper()
	h.write(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "s",
			"update":    u,
		},
	})
}

func (h *pipeHarness) reply(p acp.Packet, reason string) {
	h.t.Helper()
	h.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      p.ID,
		"result":  map[string]string{"stopReason": reason},
	})
}

func (h *pipeHarness) finish(p acp.Packet, reason string) {
	h.t.Helper()
	h.reply(p, reason)
	awaitChat(h.t, h.chat, func(s chatSnapshot) bool { return !s.Busy })
}

func userRows(s chatSnapshot) (texts []string, ids []uint64, statuses []string) {
	for _, m := range s.Messages {
		if m.Role == "user" {
			texts = append(texts, m.Text)
			ids = append(ids, m.ID)
			statuses = append(statuses, m.Status)
		}
	}
	return texts, ids, statuses
}

func TestChatResumedPromptEchoBindsExistingRow(t *testing.T) {
	for _, withAssistantAfterC := range []bool{false, true} {
		name := "after_user_C"
		if withAssistantAfterC {
			name = "after_assistant_row"
		}
		t.Run(name, func(t *testing.T) {
			h := newPipeHarness(t, false)
			wireCounts := map[string]int{}

			if !h.chat.submit("A", nil, nil) {
				t.Fatal("A refused")
			}
			a := h.read("session/prompt")
			if text, _ := promptTextsFromPacket(t, a); text != "A" {
				t.Fatalf("first prompt = %q, want A", text)
			}
			wireCounts["A"]++

			if !h.chat.submit("B", nil, nil) {
				t.Fatal("B refused")
			}
			h.chat.stopTurn()
			h.read("session/cancel")
			h.finish(a, "cancelled")

			if !h.chat.submit("C", nil, nil) {
				t.Fatal("C refused")
			}
			c := h.read("session/prompt")
			if text, _ := promptTextsFromPacket(t, c); text != "C" {
				t.Fatalf("C prompt = %q, want C", text)
			}
			wireCounts["C"]++
			if withAssistantAfterC {
				h.update(map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"messageId":     "fx-asst-C",
					"content":       map[string]string{"type": "text", "text": "Reply to C"},
				})
			}
			h.finish(c, "end_turn")

			beforeTexts, beforeIDs, beforeStatuses := userRows(h.chat.snapshot())
			if !slices.Equal(beforeTexts, []string{"A", "B", "C"}) || !slices.Equal(beforeStatuses, []string{"", "paused", ""}) {
				t.Fatalf("before resume: texts=%q statuses=%q", beforeTexts, beforeStatuses)
			}

			if !h.chat.resumeQueued() {
				t.Fatal("resume refused")
			}
			b := h.read("session/prompt")
			if text, _ := promptTextsFromPacket(t, b); text != "B" {
				t.Fatalf("resumed prompt = %q, want B", text)
			}
			wireCounts["B"]++
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     "fx-echo-B",
				"content":       map[string]string{"type": "text", "text": "B"},
			})
			h.update(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"messageId":     "fx-asst-B",
				"content":       map[string]string{"type": "text", "text": "Reply to B"},
			})
			h.finish(b, "end_turn")

			after := h.chat.snapshot()
			afterTexts, afterIDs, afterStatuses := userRows(after)
			if !slices.Equal(afterTexts, []string{"A", "B", "C"}) {
				t.Fatalf("user transcript = %q, want [A B C]", afterTexts)
			}
			if !slices.Equal(afterIDs, beforeIDs) {
				t.Fatalf("user row IDs changed: got %v, want %v", afterIDs, beforeIDs)
			}
			if !slices.Equal(afterStatuses, []string{"", "", ""}) {
				t.Fatalf("user statuses = %q, want all empty", afterStatuses)
			}
			if wireCounts["A"] != 1 || wireCounts["B"] != 1 || wireCounts["C"] != 1 {
				t.Fatalf("wire send counts = %v, want 1 each", wireCounts)
			}
		})
	}
}

func TestChatFIFODequeuedEchoWhileLaterItemQueued(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("A", nil, nil) {
		t.Fatal("A refused")
	}
	a := h.read("session/prompt")
	if !h.chat.submit("B1", nil, nil) || !h.chat.submit("B2", nil, nil) {
		t.Fatal("queued submit refused")
	}
	_, origIDs, _ := userRows(h.chat.snapshot())

	// Complete A: nextQueuedLocked immediately starts B1 while B2 sits at the tail.
	h.reply(a, "end_turn")
	b1 := h.read("session/prompt")
	if text, _ := promptTextsFromPacket(t, b1); text != "B1" {
		t.Fatalf("second prompt = %q, want B1", text)
	}
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"messageId":     "echo-B1",
		"content":       map[string]string{"type": "text", "text": "B1"},
	})
	h.reply(b1, "end_turn")

	b2 := h.read("session/prompt")
	if text, _ := promptTextsFromPacket(t, b2); text != "B2" {
		t.Fatalf("third prompt = %q, want B2", text)
	}
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"messageId":     "echo-B2",
		"content":       map[string]string{"type": "text", "text": "B2"},
	})
	h.finish(b2, "end_turn")

	texts, ids, statuses := userRows(h.chat.snapshot())
	if !slices.Equal(texts, []string{"A", "B1", "B2"}) {
		t.Fatalf("user rows = %q, want [A B1 B2]", texts)
	}
	if !slices.Equal(ids, origIDs) {
		t.Fatalf("IDs = %v, want %v", ids, origIDs)
	}
	if !slices.Equal(statuses, []string{"", "", ""}) {
		t.Fatalf("statuses = %q, want all empty", statuses)
	}
}

func TestChatIdenticalSubmissionsAndNoEcho(t *testing.T) {
	t.Run("two_identical_echoed", func(t *testing.T) {
		h := newPipeHarness(t, false)
		sends := 0
		for i := range 2 {
			if !h.chat.submit("same", nil, nil) {
				t.Fatalf("submit %d refused", i)
			}
			p := h.read("session/prompt")
			sends++
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     fmt.Sprintf("echo-%d", i),
				"content":       map[string]string{"type": "text", "text": "same"},
			})
			h.update(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"messageId":     fmt.Sprintf("asst-%d", i),
				"content":       map[string]string{"type": "text", "text": "ok"},
			})
			h.finish(p, "end_turn")
		}
		texts, ids, _ := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"same", "same"}) {
			t.Fatalf("user rows = %q, want two identical rows", texts)
		}
		if ids[0] == ids[1] {
			t.Fatalf("expected distinct local row IDs, got %v", ids)
		}
		if sends != 2 {
			t.Fatalf("wire sends = %d, want 2", sends)
		}
	})

	t.Run("no_echo_then_echo_same_text", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("same", nil, nil) {
			t.Fatal("first submit refused")
		}
		p1 := h.read("session/prompt")
		h.finish(p1, "end_turn")

		if !h.chat.submit("same", nil, nil) {
			t.Fatal("second submit refused")
		}
		p2 := h.read("session/prompt")
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "echo-2",
			"content":       map[string]string{"type": "text", "text": "same"},
		})
		h.finish(p2, "end_turn")

		texts, _, _ := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"same", "same"}) {
			t.Fatalf("user rows = %q, want [same same]", texts)
		}
	})

	t.Run("no_echo_at_all", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("A", nil, nil) {
			t.Fatal("A refused")
		}
		a := h.read("session/prompt")
		if !h.chat.submit("B", nil, nil) {
			t.Fatal("B refused")
		}
		h.chat.stopTurn()
		h.read("session/cancel")
		h.finish(a, "cancelled")

		if !h.chat.resumeQueued() {
			t.Fatal("resume refused")
		}
		b := h.read("session/prompt")
		h.finish(b, "end_turn")

		texts, _, statuses := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"A", "B"}) || !slices.Equal(statuses, []string{"", ""}) {
			t.Fatalf("no-echo result: texts=%q statuses=%q", texts, statuses)
		}
	})
}

func TestChatChunkedAndMissingIDEcho(t *testing.T) {
	t.Run("chunked_echo_with_message_id", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("Hello world", nil, nil) {
			t.Fatal("submit refused")
		}
		p := h.read("session/prompt")
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "chunk-1",
			"content":       map[string]string{"type": "text", "text": "Hello "},
		})
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "chunk-1",
			"content":       map[string]string{"type": "text", "text": "world"},
		})
		h.finish(p, "end_turn")

		texts, _, _ := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"Hello world"}) {
			t.Fatalf("chunked echo corrupted transcript: %q", texts)
		}
	})

	t.Run("missing_message_id_exact_match_once", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("B", nil, nil) {
			t.Fatal("submit refused")
		}
		p := h.read("session/prompt")
		// First missing-ID echo matches active delivery.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"content":       map[string]string{"type": "text", "text": "B"},
		})
		// A second identical missing-ID event after echo completion is not swallowed.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"content":       map[string]string{"type": "text", "text": "B"},
		})
		h.finish(p, "end_turn")

		texts, _, _ := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"B", "B"}) {
			t.Fatalf("missing-ID second event handling = %q, want [B B]", texts)
		}
	})

	t.Run("divergent_chunked_remote_id_preserves_prefix", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("Hello world", nil, nil) {
			t.Fatal("submit refused")
		}
		p := h.read("session/prompt")
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "other-msg",
			"content":       map[string]string{"type": "text", "text": "Hello "},
		})
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "other-msg",
			"content":       map[string]string{"type": "text", "text": "there"},
		})
		h.finish(p, "end_turn")

		texts, _, _ := userRows(h.chat.snapshot())
		if !slices.Equal(texts, []string{"Hello world", "Hello there"}) {
			t.Fatalf("divergent remote message = %q, want [Hello world, Hello there]", texts)
		}
	})
}

func TestChatSteeringEchoMatchesFXWireShape(t *testing.T) {
	h := newPipeHarness(t, true)
	if !h.chat.submit("Write 5 sentences", nil, nil) {
		t.Fatal("first prompt refused")
	}
	mainPkt := h.read("session/prompt")
	// Assistant streams before steer.
	h.update(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"messageId":     "asst-1",
		"content":       map[string]string{"type": "text", "text": "Sentence one."},
	})

	// Send two steers (including identical text) while the turn is active.
	if !h.chat.submit("Actually just say DONE.", nil, nil) {
		t.Fatal("first steer refused")
	}
	steer1 := h.read("session/prompt")
	if !h.chat.submit("Actually just say DONE.", nil, nil) {
		t.Fatal("second steer refused")
	}
	steer2 := h.read("session/prompt")

	// More assistant chunks arrive so the transcript tail is an assistant row.
	h.update(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"messageId":     "asst-1",
		"content":       map[string]string{"type": "text", "text": " Sentence two."},
	})

	// Real fx 0.0.18 steering echo shape: _meta.fx.steering.requestId + messageId.
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"messageId":     "102a5309eada883e3e35bc7dc6f02640",
		"content":       map[string]string{"type": "text", "text": "Actually just say DONE."},
		"_meta": map[string]any{
			"fx": map[string]any{
				"steering": map[string]any{"requestId": steer1.ID},
			},
		},
	})
	// Second steer echoed in chunks with its own requestId.
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"messageId":     "203b6410fbeb994f4f46cd8ed7013751",
		"content":       map[string]string{"type": "text", "text": "Actually "},
		"_meta": map[string]any{
			"fx": map[string]any{
				"steering": map[string]any{"requestId": steer2.ID},
			},
		},
	})
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"messageId":     "203b6410fbeb994f4f46cd8ed7013751",
		"content":       map[string]string{"type": "text", "text": "just say DONE."},
		"_meta": map[string]any{
			"fx": map[string]any{
				"steering": map[string]any{"requestId": steer2.ID},
			},
		},
	})
	h.update(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"messageId":     "asst-2",
		"content":       map[string]string{"type": "text", "text": "DONE"},
	})
	h.reply(steer1, "end_turn")
	h.reply(steer2, "end_turn")
	h.finish(mainPkt, "end_turn")

	texts, _, _ := userRows(h.chat.snapshot())
	want := []string{"Write 5 sentences", "Actually just say DONE.", "Actually just say DONE."}
	if !slices.Equal(texts, want) {
		t.Fatalf("steered user rows = %q, want %q", texts, want)
	}
}

func TestChatHistoryReplayPreservesRepeatedAndChunkedUserMessages(t *testing.T) {
	chat := &chatSession{sessionID: "s", byID: map[string]int{}}
	sendUpdate := func(u map[string]any) {
		raw, err := json.Marshal(map[string]any{"sessionId": "s", "update": u})
		if err != nil {
			t.Fatal(err)
		}
		chat.event(acp.Packet{Method: "session/update", Params: raw})
	}

	// Simulate session/load replay (no active prompt delivery).
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "h1", "content": map[string]string{"type": "text", "text": "repeat"}})
	sendUpdate(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a1", "content": map[string]string{"type": "text", "text": "first answer"}})
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "h2", "content": map[string]string{"type": "text", "text": "repeat"}})
	sendUpdate(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "a2", "content": map[string]string{"type": "text", "text": "second answer"}})
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "h3", "content": map[string]string{"type": "text", "text": "chunked "}})
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "h3", "content": map[string]string{"type": "text", "text": "history"}})
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": "no-id-1"}})
	sendUpdate(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": "no-id-2"}})

	texts, _, _ := userRows(chat.snapshot())
	want := []string{"repeat", "repeat", "chunked history", "no-id-1", "no-id-2"}
	if !slices.Equal(texts, want) {
		t.Fatalf("replayed user rows = %q, want %q", texts, want)
	}
}

func TestChatQueueStatusTransitionsDuringStreamingKeepOriginalRows(t *testing.T) {
	h := newPipeHarness(t, false)
	if !h.chat.submit("A", nil, nil) {
		t.Fatal("A refused")
	}
	a := h.read("session/prompt")

	// Queue two messages before streaming grows the transcript.
	if !h.chat.submit("Q1", nil, nil) || !h.chat.submit("Q2", nil, nil) {
		t.Fatal("queued submit refused")
	}
	initial := h.chat.snapshotForView()
	var q1ID, q2ID uint64
	var q1Idx, q2Idx int
	for i, m := range initial.Messages {
		if m.Text == "Q1" {
			q1ID, q1Idx = m.ID, i
		}
		if m.Text == "Q2" {
			q2ID, q2Idx = m.ID, i
		}
	}
	if q1ID == 0 || q2ID == 0 {
		t.Fatalf("missing queued rows in initial snapshot: %+v", initial.Messages)
	}

	// Stream tool calls and assistant text while Q1/Q2 sit earlier in transcript.
	for i := range 20 {
		h.update(map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    fmt.Sprintf("t-%d", i),
			"title":         "Read file",
			"status":        "completed",
		})
		h.update(map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"messageId":     fmt.Sprintf("asst-%d", i),
			"content":       map[string]string{"type": "text", "text": "streaming chunk"},
		})
	}
	awaitChat(t, h.chat, func(s chatSnapshot) bool { return len(s.Messages) > 25 })

	// Stop pauses Q1 and Q2 in place on their original rows.
	h.chat.stopTurn()
	h.read("session/cancel")
	h.finish(a, "cancelled")

	pausedView := h.chat.snapshotForView()
	if pausedView.Messages[q1Idx].ID != q1ID || pausedView.Messages[q1Idx].Status != "paused" {
		t.Fatalf("Q1 after pause = %+v, want ID=%d status=paused", pausedView.Messages[q1Idx], q1ID)
	}
	if pausedView.Messages[q2Idx].ID != q2ID || pausedView.Messages[q2Idx].Status != "paused" {
		t.Fatalf("Q2 after pause = %+v, want ID=%d status=paused", pausedView.Messages[q2Idx], q2ID)
	}
	if pausedView.Messages[q1Idx].Version <= initial.Messages[q1Idx].Version {
		t.Fatalf("Q1 Version did not bump on pause: %d -> %d", initial.Messages[q1Idx].Version, pausedView.Messages[q1Idx].Version)
	}

	// Discard updates Q1 and Q2 in place to discarded.
	if dropped := h.chat.discardQueued(); dropped != 2 {
		t.Fatalf("discardQueued = %d, want 2", dropped)
	}
	discardedView := h.chat.snapshotForView()
	if discardedView.Messages[q1Idx].ID != q1ID || discardedView.Messages[q1Idx].Status != "discarded" {
		t.Fatalf("Q1 after discard = %+v, want ID=%d status=discarded", discardedView.Messages[q1Idx], q1ID)
	}
	if discardedView.Messages[q2Idx].ID != q2ID || discardedView.Messages[q2Idx].Status != "discarded" {
		t.Fatalf("Q2 after discard = %+v, want ID=%d status=discarded", discardedView.Messages[q2Idx], q2ID)
	}
}

func TestChatRemoteSuffixConsistentAcrossUTF8Boundaries(t *testing.T) {
	const local = "你好, Hello"
	const remote = "你好, Hello 世界!"
	runes := []rune(remote)

	splits := [][]string{{remote}}
	for i := 1; i < len(runes); i++ {
		splits = append(splits, []string{string(runes[:i]), string(runes[i:])})
	}
	// Multi-chunk suffix, empty chunks at every position, and suffix repeating local text.
	splits = append(splits,
		[]string{"", local, "", " 世", "界!", ""},
		[]string{"你好", ", Hello", " 世", "界", "!"},
		[]string{"你好, ", "Hello", "", " 世界!"},
	)

	for _, chunks := range splits {
		t.Run(strings.Join(chunks, "|"), func(t *testing.T) {
			h := newPipeHarness(t, false)
			img := []promptImage{{Name: "pic.png", MimeType: "image/png", Data: []byte("png")}}
			if !h.chat.submit(local, img, nil) {
				t.Fatal("submit refused")
			}
			p := h.read("session/prompt")
			before := h.chat.snapshot()
			if len(before.Messages) != 1 {
				t.Fatalf("initial messages = %d, want 1", len(before.Messages))
			}
			localID := before.Messages[0].ID
			localStatus := before.Messages[0].Status

			for _, chunk := range chunks {
				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk",
					"messageId":     "remote-suffix",
					"content":       map[string]string{"type": "text", "text": chunk},
				})
			}
			h.finish(p, "end_turn")

			snap := h.chat.snapshot()
			rows, ids, statuses := userRows(snap)
			if !slices.Equal(rows, []string{local, remote}) {
				t.Fatalf("chunks=%q rows=%q, want [%q %q]", chunks, rows, local, remote)
			}
			if ids[0] != localID || statuses[0] != localStatus {
				t.Fatalf("local row mutated: id=%d (want %d) status=%q (want %q)", ids[0], localID, statuses[0], localStatus)
			}
			if !slices.Equal(snap.Messages[0].Images, []string{"pic.png"}) {
				t.Fatalf("local attachment lost: %v", snap.Messages[0].Images)
			}
		})
	}
}

func TestChatEchoSuffixAndSteeringEdgeCases(t *testing.T) {
	t.Run("exact_echo_with_empty_chunks_keeps_local_row", func(t *testing.T) {
		h := newPipeHarness(t, false)
		img := []promptImage{{Name: "a.png", MimeType: "image/png", Data: []byte("x")}}
		if !h.chat.submit("Hello", img, nil) {
			t.Fatal("submit refused")
		}
		p := h.read("session/prompt")
		localID := h.chat.snapshot().Messages[0].ID
		for _, chunk := range []string{"", "Hel", "", "lo", ""} {
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     "echo-1",
				"content":       map[string]string{"type": "text", "text": chunk},
			})
		}
		h.finish(p, "end_turn")
		snap := h.chat.snapshot()
		rows, ids, _ := userRows(snap)
		if !slices.Equal(rows, []string{"Hello"}) || ids[0] != localID || !slices.Equal(snap.Messages[0].Images, []string{"a.png"}) {
			t.Fatalf("exact echo mutated transcript: rows=%q ids=%v images=%v", rows, ids, snap.Messages[0].Images)
		}
	})

	t.Run("repeated_text_suffix_and_later_real_echo", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("Hello", nil, nil) {
			t.Fatal("submit refused")
		}
		p := h.read("session/prompt")
		// Remote message extends local text with repeated text, then the real echo arrives.
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "other", "content": map[string]string{"type": "text", "text": "Hello"}})
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "other", "content": map[string]string{"type": "text", "text": "Hello"}})
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "real-echo", "content": map[string]string{"type": "text", "text": "Hello"}})
		h.finish(p, "end_turn")
		rows, _, _ := userRows(h.chat.snapshot())
		if !slices.Equal(rows, []string{"Hello", "HelloHello"}) {
			t.Fatalf("rows = %q, want [Hello HelloHello]", rows)
		}
	})

	t.Run("fifo_identical_deliveries_and_steer_request_id_suffix", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("Hello", nil, nil) {
			t.Fatal("main submit refused")
		}
		mainPkt := h.read("session/prompt")
		if !h.chat.submit("Hello", nil, nil) {
			t.Fatal("steer 1 refused")
		}
		steer1 := h.read("session/prompt")
		if !h.chat.submit("Hello", nil, nil) {
			t.Fatal("steer 2 refused")
		}
		steer2 := h.read("session/prompt")

		// Unrelated remote message starts with "Hello", then extends with suffix chunks.
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "ext", "content": map[string]string{"type": "text", "text": "Hello"}})
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "ext", "content": map[string]string{"type": "text", "text": " extra"}})
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "ext", "content": map[string]string{"type": "text", "text": " Hello"}})
		// Main echo arrives afterwards and still matches the unbound active delivery.
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "m-main", "content": map[string]string{"type": "text", "text": "Hello"}})
		// Steer 1 matches cleanly by requestId.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "m-s1",
			"content":       map[string]string{"type": "text", "text": "Hello"},
			"_meta":         map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": steer1.ID}}},
		})
		// Steer 2 diverges right at the local boundary with multi-chunk suffix including "Hello".
		for _, chunk := range []string{"Hello", " more", " Hello"} {
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     "m-s2",
				"content":       map[string]string{"type": "text", "text": chunk},
				"_meta":         map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": steer2.ID}}},
			})
		}
		h.reply(steer1, "end_turn")
		h.reply(steer2, "end_turn")
		h.finish(mainPkt, "end_turn")

		rows, _, _ := userRows(h.chat.snapshot())
		want := []string{"Hello", "Hello", "Hello", "Hello extra Hello", "Hello more Hello"}
		if !slices.Equal(rows, want) {
			t.Fatalf("rows = %q, want %q", rows, want)
		}
	})
}

func TestChatEchoRestoresFirstArrivalOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks [][2]string
		want   []string
	}{
		{"displaced", [][2]string{{"a", "Hello"}, {"b", "Other"}, {"real", "Hello world"}}, []string{"Hello", "Other"}},
		{"diverged", [][2]string{{"a", "Hel"}, {"b", "Other"}, {"a", "p"}, {"real", "Hello world"}, {"a", "!"}}, []string{"Help!", "Other"}},
		{"confirmed_then_extended", [][2]string{{"a", "Hello world"}, {"b", "Other"}, {"a", "!"}, {"real", "Hello world"}}, []string{"Hello world!", "Other"}},
		{"reverse_completion", [][2]string{{"a", "He"}, {"b", "Hel"}, {"c", "Other"}, {"b", "p"}, {"a", "y"}, {"real", "Hello world"}}, []string{"Hey", "Help", "Other"}},
		{"after_echo", [][2]string{{"real", "Hello world"}, {"a", "He"}, {"b", "Other"}}, []string{"He", "Other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeHarness(t, false)
			if !h.chat.submit("Hello world", nil, nil) {
				t.Fatal("submit")
			}
			p := h.read("session/prompt")
			for _, pair := range tc.chunks {
				h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
			}
			h.finish(p, "end_turn")
			rows, _, _ := userRows(h.chat.snapshotForView())
			if !slices.Equal(rows, append([]string{"Hello world"}, tc.want...)) {
				t.Fatalf("order: %q", rows)
			}
		})
	}
}

func TestChatEchoPrefixByteBudget(t *testing.T) {
	const limit = 64 << 10
	local := strings.Repeat("x", limit+4)
	for _, tc := range []struct {
		name  string
		sizes []int
		keep  bool
	}{
		{"exact_limit", []int{limit}, false},
		{"first_over", []int{limit + 1}, true},
		{"later_over", []int{limit / 2, limit/2 + 1}, true},
		{"limit_then_over", []int{limit, 1, 1}, true},
		{"full_echo", []int{len(local)}, false},
		{"complete_at_last_chunk", []int{limit, 4}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeHarness(t, false)
			if !h.chat.submit(local, nil, nil) {
				t.Fatal("submit")
			}
			p := h.read("session/prompt")
			total := 0
			for _, size := range tc.sizes {
				total += size
				h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "other", "content": map[string]string{"type": "text", "text": local[:size]}})
			}
			h.finish(p, "cancelled")
			rows, _, _ := userRows(h.chat.snapshot())
			want := []string{local}
			if tc.keep {
				want = append(want, local[:total])
			}
			if !slices.Equal(rows, want) {
				t.Fatalf("sent %v, got %d rows, want %d with original text", tc.sizes, len(rows), len(want))
			}
		})
	}
}

func TestChatEchoSharedBudgetPreservesUTF8AndSuffix(t *testing.T) {
	h := newPipeHarness(t, false)
	prefix := strings.Repeat("中", 10922) // 32,766 bytes
	local := prefix + "文中文"
	if !h.chat.submit(local, nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	for _, pair := range [][2]string{{"a", prefix}, {"b", prefix}, {"c", "Other"}, {"b", "文中"}} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
	}
	// The two candidates now total 65,538 bytes. B must be visible before
	// either a divergent suffix or the real echo can force it out.
	awaitChat(t, h.chat, func(s chatSnapshot) bool {
		return len(s.Messages) == 3 && s.Messages[1].Text == prefix+"文中" && s.Messages[2].Text == "Other"
	})
	for _, pair := range [][2]string{{"b", "!"}, {"echo", local}} {
		h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": pair[0], "content": map[string]string{"type": "text", "text": pair[1]}})
	}
	h.finish(p, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{local, prefix, prefix + "文中!", "Other"}) {
		t.Fatalf("shared budget lost text or order: %d rows", len(rows))
	}
}

func TestChatEchoSteerCompletesWithRequestIDOnly(t *testing.T) {
	h := newPipeHarness(t, true)
	if !h.chat.submit("main", nil, nil) {
		t.Fatal("submit")
	}
	main := h.read("session/prompt")
	if !h.chat.submit("Hello world", nil, nil) {
		t.Fatal("steer")
	}
	steer := h.read("session/prompt")
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk", "messageId": "first",
		"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
		"content": map[string]string{"type": "text", "text": "Hello "},
	})
	h.update(map[string]any{
		"sessionUpdate": "user_message_chunk",
		"_meta":         map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": steer.ID}}},
		"content":       map[string]string{"type": "text", "text": "there"},
	})
	h.reply(steer, "end_turn")
	h.finish(main, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"main", "Hello world", "Hello there"}) {
		t.Fatalf("lost steer prefix: %q", rows)
	}
}

func TestChatEchoSteerOverflowKeepsBothIdentities(t *testing.T) {
	h := newPipeHarness(t, true)
	if !h.chat.submit("main", nil, nil) {
		t.Fatal("submit")
	}
	main := h.read("session/prompt")
	prefix := strings.Repeat("x", 64<<10)
	local := prefix + "yz"
	if !h.chat.submit(local, nil, nil) {
		t.Fatal("steer")
	}
	steer := h.read("session/prompt")
	for i, text := range []string{prefix, "y", "!"} {
		update := map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": text}}
		if i < 2 {
			update["_meta"] = map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": steer.ID}}}
		}
		if i > 0 {
			update["messageId"] = "later-id"
		}
		h.update(update)
	}
	h.reply(steer, "end_turn")
	h.finish(main, "end_turn")
	rows, _, _ := userRows(h.chat.snapshot())
	if !slices.Equal(rows, []string{"main", local, prefix + "y!"}) {
		t.Fatalf("steer overflow split or duplicated the remote text: %d rows", len(rows))
	}
}

func TestChatEchoReinsertionAcrossHistoryAndLiveRows(t *testing.T) {
	h := newPipeHarness(t, false)
	c := h.chat
	c.historyLoaded = true
	c.historyCursor = json.RawMessage("1")
	if !c.submit("Hello world", nil, nil) {
		t.Fatal("submit")
	}
	p := h.read("session/prompt")
	chunk := func(kind, id, text string) {
		h.update(map[string]any{"sessionUpdate": kind, "messageId": id, "content": map[string]string{"type": "text", "text": text}})
	}
	chunk("user_message_chunk", "first", "Hello")
	chunk("user_message_chunk", "other", "o")
	chunk("user_message_chunk", "other", "th")
	awaitChat(t, c, func(s chatSnapshot) bool { return len(s.Messages) == 2 && s.Messages[1].Text == "oth" })
	if !c.submit("queued", nil, nil) {
		t.Fatal("queue")
	}
	chunk("agent_message_chunk", "reply", "A")
	chunk("agent_message_chunk", "reply", "B")
	awaitChat(t, c, func(s chatSnapshot) bool { return len(s.Messages) == 4 && s.Messages[3].Text == "AB" })
	before := c.snapshotForView()
	if !c.loadOlderHistory() {
		t.Fatal("page")
	}
	page := h.read("_fx/session/history")
	h.write(map[string]any{"jsonrpc": "2.0", "id": page.ID, "result": map[string]any{"updates": []json.RawMessage{historyBenchChunk("user_message_chunk", "first", "older")}}})
	awaitChat(t, c, func(s chatSnapshot) bool { return !s.HistoryLoading })
	chunk("user_message_chunk", "echo", "Hello world")
	chunk("user_message_chunk", "other", "er")
	chunk("agent_message_chunk", "reply", "C")
	// With both "first" and "echo" pending on the delivery, "first" stays
	// deferred until turn settlement (h.finish below) rather than confirming
	// mid-turn, so 5 rows are visible until finish materializes "first".
	awaitChat(t, c, func(s chatSnapshot) bool { return len(s.Messages) == 5 && s.Messages[4].Text == "ABC" })
	if before.Messages[1].Text != "oth" || before.Messages[3].Text != "AB" {
		t.Fatal("published view mutated")
	}
	ids := []uint64{before.Messages[0].ID, before.Messages[1].ID, before.Messages[2].ID, before.Messages[3].ID}
	h.finish(p, "cancelled")
	view := c.snapshotForView()
	rows, after, statuses := userRows(view)
	if !slices.Equal(rows, []string{"older", "Hello world", "Hello", "other", "queued"}) || statuses[4] != "paused" || view.Messages[5].Text != "ABC" || !view.Messages[5].Done {
		t.Fatalf("view after insertion: %+v", view.Messages)
	}
	if !slices.Equal(ids, []uint64{after[1], after[3], after[4], view.Messages[5].ID}) {
		t.Fatal("existing IDs changed")
	}
}

func BenchmarkChatQueueStatusSingleOldest(b *testing.B) {
	for _, count := range []int{100, 10000, 100000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			chat := &chatSession{}
			index := chat.appendLocked("user", "", "queued before the transcript grew")
			for i := 1; i < count; i++ {
				chat.appendLocked("assistant", "", "output")
			}
			ref := messageRef{id: chat.messages[index].ID, index: index}
			chat.setMessageStatusLocked(ref, "queued")
			statuses := [2]string{"paused", "queued"}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				chat.setMessageStatusLocked(ref, statuses[i%2])
			}
		})
	}
}

func BenchmarkChatQueueStatusBatch(b *testing.B) {
	const transcriptRows = 100000
	for _, batchSize := range []int{1, 16, 64, 256} {
		b.Run(fmt.Sprintf("rows=%d/batch=%d", transcriptRows, batchSize), func(b *testing.B) {
			chat := &chatSession{}
			items := make([]queuedPrompt, batchSize)
			for i := range batchSize {
				idx := chat.appendLocked("user", "", "queued item")
				chat.messages[idx].Status = "queued"
				items[i] = queuedPrompt{messageID: chat.messages[idx].ID, messageIndex: idx, text: "queued item"}
			}
			for i := batchSize; i < transcriptRows; i++ {
				chat.appendLocked("assistant", "", "output")
			}
			// Warm viewDirty map before timing so steady-state lock work is measured.
			for _, item := range items {
				chat.setMessageStatusLocked(item.ref(), "paused")
			}
			statuses := [2]string{"queued", "paused"}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				status := statuses[i%2]
				chat.mu.Lock()
				for _, item := range items {
					chat.setMessageStatusLocked(item.ref(), status)
				}
				chat.mu.Unlock()
			}
		})
	}
}
