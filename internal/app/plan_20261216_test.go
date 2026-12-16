package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"fx-desktop/internal/conversation"
)

// Formal regression tests and benchmarks for the 2026-12-16 (85931e7) plan
// (C1, C2, Q1, Q2, M1, H1). Names are kept distinct from the overlay probes.

// --- C1: late steering requestId reconciliation -----------------------------

func TestChatLateSteerRequestIDMigratesOrPreservesPrefix(t *testing.T) {
	for _, suffix := range []string{"B", "there"} {
		t.Run("suffix_"+suffix, func(t *testing.T) {
			h := newPipeHarness(t, true)
			img := []promptImage{{Name: "shot.png", MimeType: "image/png", Data: []byte("png")}}
			if !h.chat.submit("main", img, nil) {
				t.Fatal("main refused")
			}
			mainPkt := h.read("session/prompt")
			if !h.chat.submit("Hello A", nil, nil) {
				t.Fatal("first steer refused")
			}
			first := h.read("session/prompt")
			if !h.chat.submit("Hello B", nil, nil) {
				t.Fatal("second steer refused")
			}
			second := h.read("session/prompt")

			beforeSnap := h.chat.snapshot()
			_, origIDs, origStatuses := userRows(beforeSnap)

			send := func(text string, meta any) {
				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk",
					"messageId":     "b",
					"_meta":         map[string]any{"fx": map[string]any{"steering": meta}},
					"content":       map[string]string{"type": "text", "text": text},
				})
			}
			send("Hello ", true)
			// Interleave an assistant chunk and a queued row after arrival of
			// "Hello " to confirm row order, IDs, attachments and statuses stay intact.
			h.update(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"messageId":     "asst-mid",
				"content":       map[string]string{"type": "text", "text": "thinking"},
			})
			awaitChat(t, h.chat, func(s chatSnapshot) bool { return hasText(s, "thinking") })
			if !h.chat.queue("queued-after", nil) {
				t.Fatal("queue refused")
			}
			queuedSnap := h.chat.snapshot()
			var queuedID uint64
			for _, m := range queuedSnap.Messages {
				if m.Text == "queued-after" {
					queuedID = m.ID
				}
			}

			send(suffix, map[string]any{"requestId": second.ID})
			h.reply(first, "end_turn")
			h.reply(second, "end_turn")
			h.finish(mainPkt, "cancelled")

			snap := h.chat.snapshotForView()
			rows, ids, statuses := userRows(snap)
			want := []string{"main", "Hello A", "Hello B", "queued-after"}
			if suffix != "B" {
				// Independent message arrived before "thinking" and "queued-after".
				want = []string{"main", "Hello A", "Hello B", "Hello " + suffix, "queued-after"}
			}
			if !slices.Equal(rows, want) {
				t.Fatalf("rows=%q want=%q", rows, want)
			}
			if !slices.Equal(ids[:3], origIDs) || !slices.Equal(statuses[:3], origStatuses) {
				t.Fatalf("local rows mutated: ids=%v (want %v) statuses=%q", ids[:3], origIDs, statuses[:3])
			}
			if !slices.Equal(snap.Messages[0].Images, []string{"shot.png"}) {
				t.Fatalf("attachment lost: %v", snap.Messages[0].Images)
			}
			if ids[len(ids)-1] != queuedID || statuses[len(statuses)-1] != "paused" {
				t.Fatalf("queued row mutated: id=%d (want %d) status=%q", ids[len(ids)-1], queuedID, statuses[len(statuses)-1])
			}
		})
	}
}

func TestChatLateSteerRequestIDEdgeCases(t *testing.T) {
	t.Run("reverse_order_two_inflight", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("main", nil, nil) {
			t.Fatal("main")
		}
		mainPkt := h.read("session/prompt")
		if !h.chat.submit("Hello A", nil, nil) {
			t.Fatal("first")
		}
		first := h.read("session/prompt")
		if !h.chat.submit("Hello B", nil, nil) {
			t.Fatal("second")
		}
		second := h.read("session/prompt")

		send := func(id, text string, meta any) {
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     id,
				"_meta":         map[string]any{"fx": map[string]any{"steering": meta}},
				"content":       map[string]string{"type": "text", "text": text},
			})
		}
		// Both arrive tentatively in reverse order, then reveal explicit requestIds.
		send("b", "Hello ", true)
		send("a", "Hello ", true)
		send("b", "B", map[string]any{"requestId": second.ID})
		send("a", "A", map[string]any{"requestId": first.ID})

		h.reply(first, "end_turn")
		h.reply(second, "end_turn")
		h.finish(mainPkt, "end_turn")
		rows, _, _ := userRows(h.chat.snapshotForView())
		if !slices.Equal(rows, []string{"main", "Hello A", "Hello B"}) {
			t.Fatalf("reverse order rows=%q", rows)
		}
	})

	t.Run("different_prefix_materializes_and_keeps_both_ids", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("main", nil, nil) {
			t.Fatal("main")
		}
		mainPkt := h.read("session/prompt")
		if !h.chat.submit("Hello A", nil, nil) {
			t.Fatal("first")
		}
		first := h.read("session/prompt")
		if !h.chat.submit("Goodbye B", nil, nil) {
			t.Fatal("second")
		}
		second := h.read("session/prompt")

		// Tentative prefix matches first, then late requestId targets second ("Goodbye B").
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "m-diff",
			"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
			"content": map[string]string{"type": "text", "text": "Hello "},
		})
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "m-diff",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": second.ID}}},
			"content": map[string]string{"type": "text", "text": "world"},
		})
		// Follow-up carrying requestId only still appends to the materialized row.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"_meta":         map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": second.ID}}},
			"content":       map[string]string{"type": "text", "text": "!"},
		})
		// Real echo of first still binds cleanly.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "real-a",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": first.ID}}},
			"content": map[string]string{"type": "text", "text": "Hello A"},
		})
		h.reply(first, "end_turn")
		h.reply(second, "end_turn")
		h.finish(mainPkt, "end_turn")
		rows, _, _ := userRows(h.chat.snapshotForView())
		want := []string{"main", "Hello A", "Goodbye B", "Hello world!"}
		if !slices.Equal(rows, want) {
			t.Fatalf("rows=%q want=%q", rows, want)
		}
	})

	t.Run("chinese_multichunk_and_request_id_only_followup", func(t *testing.T) {
		for _, tail := range []string{"界乙", "界丙"} {
			t.Run(tail, func(t *testing.T) {
				h := newPipeHarness(t, true)
				if !h.chat.submit("主请求", nil, nil) {
					t.Fatal("main")
				}
				mainPkt := h.read("session/prompt")
				if !h.chat.submit("你好世界甲", nil, nil) {
					t.Fatal("first")
				}
				first := h.read("session/prompt")
				if !h.chat.submit("你好世界乙", nil, nil) {
					t.Fatal("second")
				}
				second := h.read("session/prompt")

				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk", "messageId": "zh",
					"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
					"content": map[string]string{"type": "text", "text": "你"},
				})
				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk", "messageId": "zh",
					"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
					"content": map[string]string{"type": "text", "text": "好"},
				})
				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk", "messageId": "zh",
					"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": second.ID}}},
					"content": map[string]string{"type": "text", "text": "世"},
				})
				// Follow-up with requestId only (no messageId) finishes the migrated candidate.
				h.update(map[string]any{
					"sessionUpdate": "user_message_chunk",
					"_meta":         map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": second.ID}}},
					"content":       map[string]string{"type": "text", "text": tail},
				})
				h.reply(first, "end_turn")
				h.reply(second, "end_turn")
				h.finish(mainPkt, "end_turn")

				rows, _, _ := userRows(h.chat.snapshotForView())
				want := []string{"主请求", "你好世界甲", "你好世界乙"}
				if tail != "界乙" {
					want = append(want, "你好世"+tail)
				}
				if !slices.Equal(rows, want) {
					t.Fatalf("rows=%q want=%q", rows, want)
				}
			})
		}
	})

	t.Run("explicit_identity_conflict_never_splices_across_requests", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("main", nil, nil) {
			t.Fatal("main")
		}
		mainPkt := h.read("session/prompt")
		if !h.chat.submit("Hello A", nil, nil) {
			t.Fatal("first")
		}
		first := h.read("session/prompt")
		if !h.chat.submit("Hello B", nil, nil) {
			t.Fatal("second")
		}
		second := h.read("session/prompt")

		// Explicitly bound to first.ID.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "shared",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": first.ID}}},
			"content": map[string]string{"type": "text", "text": "Hello "},
		})
		// Conflicting chunk reuses messageId with second.ID: must not steal "Hello " from first.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "shared",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": second.ID}}},
			"content": map[string]string{"type": "text", "text": "conflict"},
		})
		// Original request completes cleanly without being spliced into "conflict".
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "shared",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": first.ID}}},
			"content": map[string]string{"type": "text", "text": "A"},
		})
		h.reply(first, "end_turn")
		h.reply(second, "end_turn")
		h.finish(mainPkt, "end_turn")

		rows, _, _ := userRows(h.chat.snapshotForView())
		want := []string{"main", "Hello A", "Hello B", "conflict"}
		if !slices.Equal(rows, want) {
			t.Fatalf("conflict rows=%q want=%q", rows, want)
		}
	})

	t.Run("steer_rejection_and_disconnect", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("main", nil, nil) {
			t.Fatal("main")
		}
		mainPkt := h.read("session/prompt")
		if !h.chat.submit("Hello A", nil, nil) {
			t.Fatal("first")
		}
		first := h.read("session/prompt")
		done, secondReq := startSteerForFailure(t, h, "Hello B")

		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "late-rej",
			"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
			"content": map[string]string{"type": "text", "text": "Hello "},
		})
		h.update(map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "barrier",
			"content": map[string]string{"type": "text", "text": "sync"},
		})
		awaitChat(t, h.chat, func(s chatSnapshot) bool { return hasText(s, "sync") })

		// Reject second steer before its late chunk arrives.
		rejectSteer(t, h, done, secondReq, "rejected")
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "late-rej",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": secondReq}}},
			"content": map[string]string{"type": "text", "text": "B"},
		})
		h.update(map[string]any{
			"sessionUpdate": "agent_message_chunk", "messageId": "barrier",
			"content": map[string]string{"type": "text", "text": "!"},
		})
		waitForFx(t, func() bool { return hasText(h.chat.snapshotForView(), "sync!") })
		h.chat.fail(errors.New("disconnect"))
		h.reply(first, "end_turn")
		h.reply(mainPkt, "end_turn")

		rows, _, statuses := userRows(h.chat.snapshotForView())
		want := []string{"main", "Hello A", "Hello B", "Hello B"}
		if !slices.Equal(rows, want) || statuses[2] != "failed" {
			t.Fatalf("rows=%q statuses=%q", rows, statuses)
		}
	})

	t.Run("old_turn_events_cannot_mutate_new_turn", func(t *testing.T) {
		h := newPipeHarness(t, true)
		if !h.chat.submit("turn1", nil, nil) {
			t.Fatal("turn1")
		}
		t1 := h.read("session/prompt")
		if !h.chat.submit("Hello A", nil, nil) {
			t.Fatal("steer1")
		}
		s1 := h.read("session/prompt")
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "old-msg",
			"_meta":   map[string]any{"fx": map[string]any{"steering": true}},
			"content": map[string]string{"type": "text", "text": "Hello "},
		})
		h.reply(s1, "end_turn")
		h.finish(t1, "end_turn")

		// Start turn 2 with a new prompt and steer.
		if !h.chat.submit("turn2", nil, nil) {
			t.Fatal("turn2")
		}
		t2 := h.read("session/prompt")
		if !h.chat.submit("Hello B", nil, nil) {
			t.Fatal("steer2")
		}
		s2 := h.read("session/prompt")
		_, idsBefore, _ := userRows(h.chat.snapshot())

		// Late chunk citing old-msg + s1.ID must not touch turn 2's local rows or
		// splice turn 1's discarded prefix.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "old-msg",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": s1.ID}}},
			"content": map[string]string{"type": "text", "text": "stale"},
		})
		// Turn 2's own steer echo still matches cleanly.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "messageId": "new-msg",
			"_meta":   map[string]any{"fx": map[string]any{"steering": map[string]any{"requestId": s2.ID}}},
			"content": map[string]string{"type": "text", "text": "Hello B"},
		})
		h.reply(s2, "end_turn")
		h.finish(t2, "end_turn")

		rows, idsAfter, _ := userRows(h.chat.snapshotForView())
		want := []string{"turn1", "Hello A", "turn2", "Hello B", "stale"}
		if !slices.Equal(rows, want) {
			t.Fatalf("rows=%q want=%q", rows, want)
		}
		if !slices.Equal(idsAfter[:4], idsBefore) {
			t.Fatalf("existing IDs changed: %v vs %v", idsAfter[:4], idsBefore)
		}
	})
}

// --- C2: candidate cap on full echoes & priority eviction -------------------

func TestChatEchoCandidateLimitAcrossFullAndPrefixMix(t *testing.T) {
	for _, count := range []int{7, 8, 9, 32} {
		t.Run(fmt.Sprintf("full_%d", count), func(t *testing.T) {
			c := &chatSession{}
			d := c.beginSteerLocked("hi")
			for i := range count {
				id := fmt.Sprintf("id-%d", i)
				if !c.matchUserEchoLocked(id, true, "", "hi") {
					c.appendRemoteUserLocked(id, "", 0, "hi")
				}
				if len(d.pendingEchoes) > maxPendingEchoCandidates {
					t.Fatalf("step %d: pending=%d exceeds %d", i, len(d.pendingEchoes), maxPendingEchoCandidates)
				}
			}
			// Appending a suffix to an overflow ID appends once (no duplication).
			if count > maxPendingEchoCandidates {
				overflowID := fmt.Sprintf("id-%d", maxPendingEchoCandidates)
				if !c.matchUserEchoLocked(overflowID, true, "", "!") {
					c.appendRemoteUserLocked(overflowID, "", 0, "!")
				}
			}
			c.flushPendingEchoesLocked()
			// Settlement is idempotent.
			c.flushPendingEchoesLocked()

			rows, _, _ := userRows(c.snapshotForView())
			if len(rows) != count {
				t.Fatalf("rows=%d want=%d (%q)", len(rows), count, rows)
			}
			if count > maxPendingEchoCandidates {
				if rows[maxPendingEchoCandidates] != "hi!" {
					t.Fatalf("overflow row at %d = %q, want hi! (all=%q)", maxPendingEchoCandidates, rows[maxPendingEchoCandidates], rows)
				}
			}
		})
	}

	t.Run("eight_short_prefixes_then_unique_full_echo", func(t *testing.T) {
		h := newPipeHarness(t, false)
		if !h.chat.submit("Hello world", nil, nil) {
			t.Fatal("submit")
		}
		p := h.read("session/prompt")
		for i := range maxPendingEchoCandidates {
			h.update(map[string]any{
				"sessionUpdate": "user_message_chunk",
				"messageId":     fmt.Sprintf("short-%d", i),
				"content":       map[string]string{"type": "text", "text": "Hello"},
			})
		}
		// The unique real complete echo arrives when all 8 slots hold short prefixes:
		// it must evict a short prefix instead of appearing as a duplicate "Hello world".
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     "real-echo",
			"content":       map[string]string{"type": "text", "text": "Hello world"},
		})
		// A suffix for the evicted 8th prefix appends exactly once.
		h.update(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"messageId":     fmt.Sprintf("short-%d", maxPendingEchoCandidates-1),
			"content":       map[string]string{"type": "text", "text": " there"},
		})
		h.finish(p, "end_turn")

		rows, _, _ := userRows(h.chat.snapshotForView())
		want := []string{"Hello world", "Hello", "Hello", "Hello", "Hello", "Hello", "Hello", "Hello", "Hello there"}
		if !slices.Equal(rows, want) {
			t.Fatalf("rows=%q want=%q", rows, want)
		}
	})

	t.Run("explicit_request_id_displaces_non_earliest_full_match", func(t *testing.T) {
		c := &chatSession{}
		d := c.beginSteerLocked("hi")
		d.requestID = "req-42"
		for i := range maxPendingEchoCandidates {
			id := fmt.Sprintf("full-%d", i)
			if !c.matchUserEchoLocked(id, true, "", "hi") {
				c.appendRemoteUserLocked(id, "", 0, "hi")
			}
		}
		// Explicit requestId arrives when all 8 slots hold full matches.
		if !c.matchUserEchoLocked("explicit-echo", true, "req-42", "hi") {
			c.appendRemoteUserLocked("explicit-echo", "req-42", 0, "hi")
		}
		if len(d.pendingEchoes) != maxPendingEchoCandidates {
			t.Fatalf("pending=%d want=%d", len(d.pendingEchoes), maxPendingEchoCandidates)
		}
		// Earliest full match ("full-0") and explicit match ("explicit-echo") are both kept.
		if d.echoIndexByRemote("full-0") < 0 || d.echoIndexByReq("req-42") < 0 {
			t.Fatalf("protected candidates lost: %+v", d.pendingEchoes)
		}
		// Settlement picks explicit-echo and materializes full-0..full-6 in order before full-7.
		c.flushPendingEchoesLocked()
		rows, _, _ := userRows(c.snapshotForView())
		if len(rows) != maxPendingEchoCandidates+1 {
			t.Fatalf("rows=%d want=%d", len(rows), maxPendingEchoCandidates+1)
		}
		if len(d.pendingEchoes) != 1 || d.pendingEchoes[0].reqID != "req-42" {
			t.Fatalf("chosen=%+v want req-42", d.pendingEchoes)
		}
	})
}

func BenchmarkChatEchoFullMatchCandidates(b *testing.B) {
	for _, n := range []int{1, 128, 256, 512, 1024} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			b.ReportAllocs()
			for b.Loop() {
				c := &chatSession{}
				c.beginSteerLocked("hi")
				for _, id := range ids {
					if !c.matchUserEchoLocked(id, true, "", "hi") {
						c.appendRemoteUserLocked(id, "", 0, "hi")
					}
				}
				c.flushPendingEchoesLocked()
				if len(c.messages) != n {
					b.Fatal(len(c.messages))
				}
			}
		})
	}
}

// --- Q1: consistent oversized frame classification & head cap ---------------

func TestAskOversizedClassificationInvariantAcrossSplits(t *testing.T) {
	kept := `{"type":"result","final_output":"kept"}` + "\n"
	cases := []struct {
		name        string
		limit       int
		wire        []byte
		wantResult  bool
		wantUnknown bool
		wantTrunc   bool
		wantFrames  int
		wantAnswer  string
	}{
		{
			name:        "type_past_8KiB_default_limit",
			limit:       maxAskResultFrame,
			wire:        []byte(`{"data":"` + strings.Repeat("x", 8192) + `","type":"result","tail":"` + strings.Repeat("z", maxAskResultFrame) + `"}` + "\n" + kept),
			wantResult:  false,
			wantUnknown: true,
			wantTrunc:   false,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
		{
			name:        "type_crossing_4096_boundary_is_unknown",
			limit:       8192,
			wire:        []byte(`{"data":"` + strings.Repeat("x", 4080) + `","type":"result","tail":"` + strings.Repeat("z", 5000) + `"}` + "\n" + kept),
			wantResult:  false,
			wantUnknown: true,
			wantTrunc:   false,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
		{
			name:        "type_ending_within_4096_is_result",
			limit:       8192,
			wire:        []byte(`{"data":"` + strings.Repeat("x", 4050) + `","type":"result","tail":"` + strings.Repeat("z", 5000) + `"}` + "\n" + kept),
			wantResult:  true,
			wantUnknown: false,
			wantTrunc:   true,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
		{
			name:        "nested_type_with_crlf",
			limit:       128,
			wire:        []byte(`{"type":"tool_end","payload":{"type":"result"},"data":"` + strings.Repeat("x", 300) + "\"}\r\n" + kept),
			wantResult:  false,
			wantUnknown: false,
			wantTrunc:   false,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
		{
			name:        "oversized_eof_without_newline",
			limit:       128,
			wire:        []byte(`{"type":"result","data":"` + strings.Repeat("x", 300) + `"}`),
			wantResult:  true,
			wantUnknown: false,
			wantTrunc:   true,
			wantFrames:  1,
			wantAnswer:  "",
		},
		{
			name:        "exact_limit_crlf_above_slab_threshold",
			limit:       70 << 10,
			wire:        []byte(`{"type":"result","final_output":"` + strings.Repeat("a", (70<<10)-len(`{"type":"result","final_output":""}`)) + "\"}\r\n"),
			wantResult:  false,
			wantUnknown: false,
			wantTrunc:   false,
			wantFrames:  0,
			wantAnswer:  strings.Repeat("a", (70<<10)-len(`{"type":"result","final_output":""}`)),
		},
		{
			name:        "limit_plus_one_above_slab_threshold",
			limit:       70 << 10,
			wire:        []byte(`{"type":"result","final_output":"` + strings.Repeat("a", (70<<10)-len(`{"type":"result","final_output":""}`)+1) + "\"}\r\n" + kept),
			wantResult:  true,
			wantUnknown: false,
			wantTrunc:   true,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
		{
			name:        "limit_plus_one_lf_no_cr_above_slab_threshold",
			limit:       70 << 10,
			wire:        []byte(`{"type":"result","final_output":"` + strings.Repeat("a", (70<<10)-len(`{"type":"result","final_output":""}`)+1) + "\"}\n" + kept),
			wantResult:  true,
			wantUnknown: false,
			wantTrunc:   true,
			wantFrames:  1,
			wantAnswer:  "kept",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			splitModes := []struct {
				name string
				run  func([]byte) *askStreamSink
			}{
				{"whole", func(b []byte) *askStreamSink {
					s := newAskStreamSink(0, tc.limit, nil)
					_, _ = s.Write(b)
					return s
				}},
				{"4KiB", func(b []byte) *askStreamSink {
					s := newAskStreamSink(0, tc.limit, nil)
					for len(b) > 0 {
						n := min(len(b), 4096)
						_, _ = s.Write(b[:n])
						b = b[n:]
					}
					return s
				}},
				{"32KiB", func(b []byte) *askStreamSink {
					s := newAskStreamSink(0, tc.limit, nil)
					for len(b) > 0 {
						n := min(len(b), 32768)
						_, _ = s.Write(b[:n])
						b = b[n:]
					}
					return s
				}},
				{"random", func(b []byte) *askStreamSink {
					rng := rand.New(rand.NewPCG(20261216, 1))
					s := newAskStreamSink(0, tc.limit, nil)
					for len(b) > 0 {
						n := min(len(b), 1+rng.IntN(8192))
						_, _ = s.Write(b[:n])
						b = b[n:]
					}
					return s
				}},
			}
			// Run 1-byte split on frames up to 16 KiB so the test stays fast.
			if len(tc.wire) <= 16<<10 {
				splitModes = append(splitModes, struct {
					name string
					run  func([]byte) *askStreamSink
				}{"1B", func(b []byte) *askStreamSink {
					s := newAskStreamSink(0, tc.limit, nil)
					for i := range b {
						_, _ = s.Write(b[i : i+1])
					}
					return s
				}})
			}
			for _, mode := range splitModes {
				t.Run(mode.name, func(t *testing.T) {
					s := mode.run(tc.wire)
					snap := s.finish()
					o := resolveAskStream(fxStreams{askStream: snap}, false)
					answer, _, _ := o.presentation()
					if cap(s.frameHead) > askFrameHeadBytes {
						t.Fatalf("frameHead cap=%d > %d", cap(s.frameHead), askFrameHeadBytes)
					}
					if snap.oversizedFrames != tc.wantFrames ||
						snap.oversizedResult != tc.wantResult ||
						snap.oversizedUnknown != tc.wantUnknown ||
						o.truncated != tc.wantTrunc ||
						answer != tc.wantAnswer {
						t.Fatalf("got frames=%d result=%v unknown=%v trunc=%v answerLen=%d; want frames=%d result=%v unknown=%v trunc=%v answerLen=%d",
							snap.oversizedFrames, snap.oversizedResult, snap.oversizedUnknown, o.truncated, len(answer),
							tc.wantFrames, tc.wantResult, tc.wantUnknown, tc.wantTrunc, len(tc.wantAnswer))
					}
				})
			}
		})
	}
}

// --- Q2: missing result vs confirmed oversized result -----------------------

func TestAskOversizedResultAndMissingResultMatrix(t *testing.T) {
	kept := `{"type":"result","final_output":"kept"}` + "\n"
	resultOver := `{"type":"result","data":"` + strings.Repeat("x", 100) + `"}` + "\n"
	otherOver := `{"type":"tool_start","data":"` + strings.Repeat("x", 100) + `"}` + "\n"
	unknownOver := `{"data":"` + strings.Repeat("x", 5000) + `","type":"result","tail":"` + strings.Repeat("y", 4000) + `"}` + "\n"

	cases := []struct {
		name           string
		limit          int
		wire           string
		streams        fxStreams
		wantAnswer     string
		wantMissing    bool
		wantTruncated  bool
		wantResultNote int
		wantSkipNote   int
		wantSubstrs    []string
	}{
		{
			name:           "result_over_no_later",
			limit:          64,
			wire:           resultOver,
			wantMissing:    true,
			wantTruncated:  true,
			wantResultNote: 1,
			wantSubstrs:    []string{"without a result", "result frame exceeded"},
		},
		{
			name:           "result_over_with_later",
			limit:          64,
			wire:           resultOver + kept,
			wantAnswer:     "kept",
			wantMissing:    false,
			wantTruncated:  true,
			wantResultNote: 1,
			wantSubstrs:    []string{"result frame exceeded"},
		},
		{
			name:          "other_over_no_later",
			limit:         64,
			wire:          otherOver,
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame"},
		},
		{
			name:          "other_over_with_later",
			limit:         64,
			wire:          otherOver + kept,
			wantAnswer:    "kept",
			wantMissing:   false,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"skipped an oversized frame"},
		},
		{
			name:          "unknown_over_no_later",
			limit:         8192,
			wire:          unknownOver,
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame"},
		},
		{
			name:          "unknown_over_with_later",
			limit:         8192,
			wire:          unknownOver + kept,
			wantAnswer:    "kept",
			wantMissing:   false,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"skipped an oversized frame"},
		},
		{
			name:          "mixed_other_and_unknown_no_result",
			limit:         8192,
			wire:          `{"type":"tool_start","data":"` + strings.Repeat("x", 9000) + `"}` + "\n" + unknownOver,
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame"},
		},
		{
			name:           "mixed_other_unknown_and_result",
			limit:          8192,
			wire:           `{"type":"tool_start","data":"` + strings.Repeat("x", 9000) + `"}` + "\n" + unknownOver + `{"type":"result","data":"` + strings.Repeat("z", 9000) + `"}` + "\n",
			wantMissing:    true,
			wantTruncated:  true,
			wantResultNote: 1,
			wantSubstrs:    []string{"without a result", "result frame exceeded"},
		},
		{
			name:          "other_over_with_stdout_capture_truncation",
			limit:         64,
			wire:          otherOver,
			streams:       fxStreams{stdoutTruncated: true},
			wantMissing:   true,
			wantTruncated: true,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame", "capture limit"},
		},
		{
			name:          "other_over_canceled",
			limit:         64,
			wire:          otherOver,
			streams:       fxStreams{canceled: true},
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame", "cancelled"},
		},
		{
			name:          "other_over_timed_out",
			limit:         64,
			wire:          otherOver,
			streams:       fxStreams{timedOut: true},
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "skipped an oversized frame", "timed out"},
		},
		{
			name:          "other_over_nonzero_exit",
			limit:         64,
			wire:          otherOver,
			streams:       fxStreams{exited: true, exitCode: 5},
			wantMissing:   true,
			wantTruncated: false,
			wantSkipNote:  1,
			wantSubstrs:   []string{"without a result", "exit status 5", "skipped an oversized frame"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newAskStreamSink(0, tc.limit, nil)
			_, _ = s.Write([]byte(tc.wire))
			st := tc.streams
			st.askStream = s.finish()
			o := resolveAskStream(st, false)
			answer, _, problem := o.presentation()
			if answer != tc.wantAnswer || o.missingResult != tc.wantMissing || o.truncated != tc.wantTruncated {
				t.Fatalf("answer=%q missing=%v truncated=%v problem=%q", answer, o.missingResult, o.truncated, problem)
			}
			if got := strings.Count(problem, "result frame exceeded"); got != tc.wantResultNote {
				t.Fatalf("result note count=%d want=%d problem=%q", got, tc.wantResultNote, problem)
			}
			if got := strings.Count(problem, "skipped an oversized frame"); got != tc.wantSkipNote {
				t.Fatalf("skip note count=%d want=%d problem=%q", got, tc.wantSkipNote, problem)
			}
			for _, sub := range tc.wantSubstrs {
				if !strings.Contains(problem, sub) {
					t.Fatalf("missing %q in problem=%q", sub, problem)
				}
			}
		})
	}
}

// --- M1: large split frame caller buffer safety, slab release & benchmarks --

func TestAskSinkSplitLargeFrameCopiesCallerBufferAndReleasesSlabs(t *testing.T) {
	payload := strings.Repeat("a", 256<<10)
	frame := []byte(`{"type":"result","final_output":"` + payload + `"}` + "\n")
	s := newAskStreamSink(0, maxAskResultFrame, nil)
	buf := make([]byte, 32<<10)
	for off := 0; off < len(frame); off += len(buf) {
		n := copy(buf, frame[off:])
		_, _ = s.Write(buf[:n])
		// Overwrite the caller's slice immediately, mirroring io.Copy reuse.
		for i := range n {
			buf[i] = 'Z'
		}
	}
	if len(s.frameChunks) != 0 || cap(s.frameBuf) > askFrameReusableBytes {
		t.Fatalf("slabs or large buffer retained: chunks=%d cap=%d", len(s.frameChunks), cap(s.frameBuf))
	}
	// Follow with short frames to confirm clean reuse after a large frame.
	_, _ = s.Write([]byte(`{"type":"tool_start","call_id":"t1","name":"read"}` + "\n"))
	snap := s.finish()
	if !snap.sawResult || snap.result.FinalOutput != payload || !strings.Contains(snap.toolProgress, "read running") {
		t.Fatalf("split large frame corrupted: saw=%v len=%d progress=%q", snap.sawResult, len(snap.result.FinalOutput), snap.toolProgress)
	}
}

func BenchmarkAskStreamChunkedFrames(b *testing.B) {
	validLarge := []byte(`{"type":"result","tool_calls":[{"args":"` + strings.Repeat("x", 768<<10) + `"}]}` + "\n")
	oversized := []byte(`{"data":"` + strings.Repeat("x", 8192) + `","type":"result","tail":"` + strings.Repeat("z", maxAskResultFrame) + `"}` + "\n" + `{"type":"result","final_output":"kept"}` + "\n")
	shortStream := []byte(strings.Repeat(`{"type":"tool_start","call_id":"c","name":"read"}`+"\n", 128) + `{"type":"result","final_output":"ok"}` + "\n")
	largeThenShort := append(append([]byte(nil), validLarge...), shortStream...)

	runChunks := func(b *testing.B, data []byte, size int) {
		b.ReportAllocs()
		for b.Loop() {
			s := newAskStreamSink(0, maxAskResultFrame, nil)
			for off := 0; off < len(data); off += size {
				_, _ = s.Write(data[off:min(off+size, len(data))])
			}
			if !s.finish().sawResult {
				b.Fatal("missing result")
			}
		}
	}

	for _, sz := range []int{1024, 4096, 32768, len(validLarge)} {
		label := fmt.Sprintf("valid/%d", sz)
		if sz == len(validLarge) {
			label = "valid/whole"
		}
		b.Run(label, func(b *testing.B) { runChunks(b, validLarge, sz) })
	}
	for _, sz := range []int{1024, 4096, 32768, len(oversized)} {
		label := fmt.Sprintf("over/%d", sz)
		if sz == len(oversized) {
			label = "over/whole"
		}
		b.Run(label, func(b *testing.B) { runChunks(b, oversized, sz) })
	}
	b.Run("short/whole", func(b *testing.B) { runChunks(b, shortStream, len(shortStream)) })
	b.Run("short/64B", func(b *testing.B) { runChunks(b, shortStream, 64) })
	b.Run("large_then_short/32KiB", func(b *testing.B) { runChunks(b, largeThenShort, 32768) })
}

// --- H1: continues cross-page prepend immutability, concurrency & release ---

func TestHistoryContinuesPrependSnapshotsConcurrencyAndRelease(t *testing.T) {
	t.Run("snapshots_immutable_versions_bump_and_close_releases", func(t *testing.T) {
		c := newChatSession("", "", nil, nil)
		c.sessionID = "s"
		c.historyCursor = json.RawMessage(`0`)
		c.appendLocked("assistant", "assistant:0", "!")
		origID := c.messages[0].ID

		type captured struct {
			view chatSnapshot
			full chatSnapshot
			want string
			ver  uint64
		}
		var history []captured
		want := "!"
		prevVer := c.messages[0].Version

		// Publish 24 continues=true pages (forces multiple geometric head-spare grows).
		for i := range 24 {
			part := fmt.Sprintf("[%02d]%s", i, strings.Repeat("x", 4096+i))
			page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: part}}}
			cur := json.RawMessage(fmt.Sprint(i))
			next := json.RawMessage(fmt.Sprint(i + 1))
			c.mu.Lock()
			ok := c.publishOlderHistoryLocked("s", uint64(i), cur, page, next, false, true)
			c.mu.Unlock()
			if !ok {
				t.Fatalf("page %d rejected", i)
			}
			want = part + want
			view := c.snapshotForView()
			full := c.snapshot()
			if view.Messages[0].ID != origID || view.Messages[0].Version <= prevVer {
				t.Fatalf("page %d id=%d (want %d) ver=%d (prev %d)", i, view.Messages[0].ID, origID, view.Messages[0].Version, prevVer)
			}
			if view.Messages[0].Text != want || full.Messages[0].Text != want {
				t.Fatalf("page %d text mismatch: len=%d want=%d", i, len(view.Messages[0].Text), len(want))
			}
			prevVer = view.Messages[0].Version
			history = append(history, captured{view: view, full: full, want: want, ver: prevVer})
		}

		// Every earlier snapshot's published string must remain byte-for-byte unchanged.
		for i, snap := range history {
			if snap.full.Messages[0].Text != snap.want {
				t.Fatalf("earlier full snapshot %d mutated", i)
			}
		}

		// Remember the head-spare backing before Close.
		c.mu.Lock()
		oldBuf := c.headPrependBuf
		c.mu.Unlock()
		if len(oldBuf) == 0 {
			t.Fatal("expected active headPrependBuf before Close")
		}

		c.Close()
		c.mu.Lock()
		released := c.headPrependBuf == nil && c.headPrependID == 0
		finalText := c.messages[0].Text
		c.mu.Unlock()
		if !released {
			t.Fatal("Close did not release headPrependBuf")
		}
		if finalText != want {
			t.Fatalf("Close corrupted text: len=%d want=%d", len(finalText), len(want))
		}
		base := uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf)))
		end := base + uintptr(len(oldBuf))
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(finalText)))
		if ptr >= base && ptr < end {
			t.Fatal("Close left messages[0].Text aliasing oversized headPrependBuf")
		}
		// Check snapshotForView still works after Close.
		after := c.snapshotForView()
		if len(after.Messages) != 1 || after.Messages[0].Text != want || after.Messages[0].ID != origID {
			t.Fatalf("snapshotForView after Close broken: len=%d id=%d", len(after.Messages), after.Messages[0].ID)
		}
	})

	t.Run("concurrent_readers_and_tail_append_with_active_builder", func(t *testing.T) {
		c := newChatSession("", "", nil, nil)
		defer c.Close()
		c.sessionID = "s"
		c.historyCursor = json.RawMessage(`0`)
		c.appendLocked("assistant", "assistant:0", "END")

		var wg sync.WaitGroup
		var mu sync.Mutex
		var published []string

		stop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					mu.Lock()
					snaps := append([]string(nil), published...)
					mu.Unlock()
					for _, s := range snaps {
						if !strings.HasSuffix(s, "END") && !strings.HasSuffix(s, "END-tail") {
							t.Errorf("published snapshot suffix corrupted")
							return
						}
					}
				}
			}
		}()

		for i := range 12 {
			part := fmt.Sprintf("p%02d:", i) + strings.Repeat("a", 1024+i*3)
			page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: part}}}
			c.mu.Lock()
			ok := c.publishOlderHistoryLocked("s", uint64(i), json.RawMessage(fmt.Sprint(i)), page, json.RawMessage(fmt.Sprint(i+1)), false, true)
			text := c.messages[0].Text
			c.mu.Unlock()
			if !ok {
				t.Fatalf("page %d rejected", i)
			}
			mu.Lock()
			published = append(published, text)
			mu.Unlock()

			// Mid-way, append to the tail (activates c.streams[0] builder) and
			// continue prepending older pages on top of the active builder.
			if i == 5 {
				c.mu.Lock()
				c.appendStreamText(0, "-tail")
				if c.streams[0] == nil || c.headPrependBuf != nil {
					c.mu.Unlock()
					t.Fatal("tail append did not hand ownership to active builder")
				}
				mu.Lock()
				published = append(published, c.messages[0].Text)
				mu.Unlock()
				c.mu.Unlock()
			}
		}
		close(stop)
		wg.Wait()

		final := c.snapshotForView().Messages[0].Text
		if !strings.HasPrefix(final, "p11:") || !strings.HasSuffix(final, "END-tail") {
			t.Fatalf("final merged text wrong: head=%q tail=%q", final[:16], final[len(final)-16:])
		}
	})

	t.Run("prepend_ahead_and_final_page_release_spare", func(t *testing.T) {
		c := newChatSession("", "", nil, nil)
		defer c.Close()
		c.sessionID = "s"
		c.historyCursor = json.RawMessage(`0`)
		c.appendLocked("assistant", "", "!")

		for i := range 4 {
			page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: strings.Repeat("a", 8192)}}}
			c.mu.Lock()
			c.publishOlderHistoryLocked("s", uint64(i), json.RawMessage(fmt.Sprint(i)), page, json.RawMessage(fmt.Sprint(i+1)), false, true)
			c.mu.Unlock()
		}
		// Prepend a multi-row page ahead (shift > 0) with nil nextCursor.
		page := builtHistoryPage{messages: []conversation.Message{
			{Role: "user", Text: "older-user"},
			{Role: "assistant", Text: "head-"},
		}}
		c.mu.Lock()
		c.publishOlderHistoryLocked("s", 4, json.RawMessage(`4`), page, nil, false, true)
		released := c.headPrependBuf == nil
		c.mu.Unlock()
		if !released {
			t.Fatal("headPrependBuf not released after multi-row prepend")
		}
		view := c.snapshotForView()
		if len(view.Messages) != 2 || view.Messages[0].Text != "older-user" || !strings.HasPrefix(view.Messages[1].Text, "head-") || !strings.HasSuffix(view.Messages[1].Text, "!") {
			t.Fatalf("unexpected view after multi-row continues merge: len=%d", len(view.Messages))
		}
	})
}
