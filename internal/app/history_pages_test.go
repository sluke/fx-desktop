package app

import (
	"encoding/json"
	"strings"
	"testing"
	"unsafe"

	"fx-desktop/internal/conversation"
)

func TestHistoryCursorMustAdvance(t *testing.T) {
	for _, tc := range []struct {
		name string
		next []string
	}{
		{"unchanged", []string{`{"n":1,"p":2}`}},
		{"reordered", []string{`{ "p": 2, "n": 1 }`}},
		{"cycle", []string{`{"n":2}`, `{"n":1,"p":2}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeHarness(t, false)
			c := h.chat
			c.historyLoaded = true
			c.historyCursor = json.RawMessage(`{"n":1,"p":2}`)
			c.appendLocked("assistant", "assistant:x", "new")
			for _, next := range tc.next {
				if !c.loadOlderHistory() || c.loadOlderHistory() {
					t.Fatal("expected one in-flight request")
				}
				req := h.read("_fx/session/history")
				h.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
					"updates": []json.RawMessage{json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"user_message_chunk","messageId":"a","content":{"type":"text","text":"old"}}}`)},
					"cursor":  json.RawMessage(next),
				}})
				awaitChat(t, c, func(s chatSnapshot) bool { return !s.HistoryLoading })
			}
			snap := c.snapshotForView()
			if snap.HasOlderHistory || !snap.HistoryDamaged || len(snap.Messages) != len(tc.next) || snap.Messages[len(snap.Messages)-1].Text != "new" || c.loadOlderHistory() {
				t.Fatalf("invalid cursor published: %+v older=%v damaged=%v", snap.Messages, snap.HasOlderHistory, snap.HistoryDamaged)
			}
		})
	}
}

func TestHistoryPageMergesAcrossBoundariesAndRetainsLiveRows(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	defer c.Close()
	c.sessionID = "s"
	c.historyCursor = json.RawMessage(`{"n":9007199254740993}`)
	c.appendLocked("assistant", "assistant:new", "end")
	c.finishMessagesLocked()
	c.appendLocked("assistant", "assistant:current", "")
	c.appendStreamText(1, "live")
	c.queued = []queuedPrompt{{messageIndex: 1}}
	c.pausedQueued = []queuedPrompt{{messageIndex: -1}, {messageIndex: 1}}
	c.activeDelivery = &promptDelivery{ref: messageRef{index: 1}}
	c.activeSteers = []*promptDelivery{{ref: messageRef{index: 1}}}
	before := c.snapshotForView()
	id := before.Messages[0].ID
	p := buildHistoryPage("s", []json.RawMessage{
		json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"tool_call","toolCallId":"foreign"}}`),
		json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"private","_meta":{"fx":{"toolCall":{"internal":true}}}}}`),
		json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"private","title":"hidden"}}`),
		json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"t","title":"reading","status":"completed"}}`),
		json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"t","title":"corrected"}}`),
		json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","messageId":"prev","content":{"type":"text","text":"start-"}}}`),
	})
	cursor := c.historyCursor
	if !c.publishOlderHistoryLocked("s", 0, cursor, p, json.RawMessage(`{"n":9007199254740992}`), false, true) {
		t.Fatal("page rejected")
	}
	if c.historyDamaged || c.publishOlderHistoryLocked("s", 0, cursor, p, nil, false, true) || c.publishOlderHistoryLocked("other", 1, c.historyCursor, p, nil, false, true) {
		t.Fatal("stale page accepted or cursor rounded")
	}
	if c.queued[0].messageIndex != 2 || c.pausedQueued[0].messageIndex != -1 || c.pausedQueued[1].messageIndex != 2 || c.activeDelivery.ref.index != 2 || c.activeSteers[0].ref.index != 2 || c.finishedThrough != 2 {
		t.Fatal("shifted references are inconsistent")
	}
	if _, ok := c.byID["tool:t"]; ok {
		t.Fatal("old tool binding leaked into live turn")
	}
	c.appendStreamText(c.byID["assistant:current"], "!")
	snap := c.snapshotForView()
	if len(snap.Messages) != 3 || snap.Messages[0].Title != "corrected" || !snap.Messages[0].Done || snap.Messages[1].ID != id || snap.Messages[1].Text != "start-end" || snap.Messages[2].Text != "live!" {
		t.Fatalf("unexpected view: %+v", snap.Messages)
	}
}

func TestHistoryTransientFailureCanRetryAndDamageStopsPaging(t *testing.T) {
	h := newPipeHarness(t, false)
	c := h.chat
	c.historyLoaded = true
	c.historyCursor = json.RawMessage(`{"n":1}`)
	c.appendLocked("assistant", "assistant:new", "keep")
	if !c.loadOlderHistory() {
		t.Fatal("no request")
	}
	first := h.read("_fx/session/history")
	h.write(map[string]any{"jsonrpc": "2.0", "id": first.ID, "error": map[string]any{"code": -32603, "message": "temporary"}})
	awaitChat(t, c, func(s chatSnapshot) bool { return s.HistoryProblem != "" })
	if !c.loadOlderHistory() {
		t.Fatal("retry refused")
	}
	retry := h.read("_fx/session/history")
	if string(first.Params) != string(retry.Params) {
		t.Fatal("retry changed cursor")
	}
	h.write(map[string]any{"jsonrpc": "2.0", "id": retry.ID, "result": map[string]any{"damaged": true, "cursor": 2}})
	snap := awaitChat(t, c, func(s chatSnapshot) bool { return s.HistoryDamaged })
	if snap.HistoryProblem != "" || snap.HasOlderHistory || c.loadOlderHistory() || len(snap.Messages) != 1 || snap.Messages[0].Text != "keep" {
		t.Fatal("damaged response lost visible messages or allowed paging")
	}
}

func TestHistoryOldWireIDCannotStealLiveEcho(t *testing.T) {
	h := newPipeHarness(t, false)
	c := h.chat
	c.historyLoaded = true
	c.historyCursor = json.RawMessage("1")
	if !c.loadOlderHistory() {
		t.Fatal("page refused")
	}
	page := h.read("_fx/session/history")
	if !c.submit("now", nil, nil) {
		t.Fatal("live submit refused")
	}
	turn := h.read("session/prompt")
	h.write(map[string]any{"jsonrpc": "2.0", "id": page.ID, "result": map[string]any{"updates": []json.RawMessage{json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"user_message_chunk","messageId":"same","content":{"type":"text","text":"earlier"}}}`)}}})
	awaitChat(t, c, func(s chatSnapshot) bool { return !s.HistoryLoading })
	h.update(map[string]any{"sessionUpdate": "user_message_chunk", "messageId": "same", "content": map[string]string{"type": "text", "text": "now"}})
	c.stopTurn()
	h.read("session/cancel")
	h.finish(turn, "cancelled")
	texts, _, _ := userRows(c.snapshot())
	if len(texts) != 2 || texts[0] != "earlier" || texts[1] != "now" {
		t.Fatalf("misbound echo: %q", texts)
	}
}

func historyContinuesPage() builtHistoryPage {
	return builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: strings.Repeat("x", 16384)}}}
}

// seedHeadPrepend drives one continues=true page onto a one-row session so
// the head row's text is backed by the head spare, then syncs the view.
func seedHeadPrepend(t *testing.T, c *chatSession, cursor, next json.RawMessage) {
	t.Helper()
	c.appendLocked("assistant", "", "!")
	if !c.publishOlderHistoryLocked("s", c.historyGen, cursor, historyContinuesPage(), next, false, true) {
		t.Fatal("seed page rejected")
	}
	c.syncViewLocked()
	if c.headPrependBuf == nil {
		t.Fatal("seed page left no head-prepend spare")
	}
}

func assertHeadPrependReleased(t *testing.T, c *chatSession) {
	t.Helper()
	if c.headPrependBuf != nil || c.headPrependID != 0 || c.headPrependOff != 0 {
		t.Fatalf("head spare retained: cap=%d spare=%d", cap(c.headPrependBuf), c.headPrependOff)
	}
}

// A cursor cycle ends paging before its page is applied, but it must still
// release the head-prepend spare a final page would drop.
func TestHistoryCursorCycleReleasesHeadPrependSpare(t *testing.T) {
	c := &chatSession{sessionID: "s", historyCursor: json.RawMessage("0")}
	seedHeadPrepend(t, c, json.RawMessage("0"), json.RawMessage("1"))
	before := c.viewMessages[0].Text
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), historyContinuesPage(), json.RawMessage("0"), false, true) {
		t.Fatal("cycle page rejected")
	}
	if !c.historyDamaged || len(c.historyCursor) > 0 || c.messages[0].Text != before || len(c.messages) != 1 {
		t.Fatalf("cycle applied its page or kept paging: damaged=%v cursor=%q rows=%d", c.historyDamaged, c.historyCursor, len(c.messages))
	}
	assertHeadPrependReleased(t, c)
	if got := c.snapshotForView().Messages[0].Text; got != before {
		t.Fatalf("view after cycle = %d bytes, want the pre-cycle text", len(got))
	}
}

func TestHistoryCursorSelfLoopAndEquivalentJSONReleaseSpare(t *testing.T) {
	t.Run("self loop", func(t *testing.T) {
		c := &chatSession{sessionID: "s", historyCursor: json.RawMessage("0")}
		seedHeadPrepend(t, c, json.RawMessage("0"), json.RawMessage("1"))
		before := c.messages[0].Text
		if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), historyContinuesPage(), json.RawMessage("1"), false, true) {
			t.Fatal("self-loop page rejected")
		}
		if !c.historyDamaged || c.messages[0].Text != before {
			t.Fatalf("self loop damaged=%v", c.historyDamaged)
		}
		assertHeadPrependReleased(t, c)
	})
	t.Run("equivalent json cursor", func(t *testing.T) {
		start := json.RawMessage(`{"n":1,"p":2}`)
		c := &chatSession{sessionID: "s", historyCursor: start}
		seedHeadPrepend(t, c, start, json.RawMessage(`{"n":2}`))
		if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage(`{"n":2}`), historyContinuesPage(), json.RawMessage(`{ "p": 2, "n": 1 }`), false, true) {
			t.Fatal("equivalent-cursor page rejected")
		}
		if !c.historyDamaged || len(c.historyCursor) > 0 {
			t.Fatalf("equivalent cursor not detected: damaged=%v", c.historyDamaged)
		}
		assertHeadPrependReleased(t, c)
	})
}

func TestHistoryDamagedFinalPageReleasesHeadPrependSpare(t *testing.T) {
	c := &chatSession{sessionID: "s", historyCursor: json.RawMessage("0")}
	seedHeadPrepend(t, c, json.RawMessage("0"), json.RawMessage("1"))
	before := c.messages[0].Text
	oldBuf := c.headPrependBuf
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), builtHistoryPage{}, json.RawMessage("99"), true, false) {
		t.Fatal("damaged page rejected")
	}
	if !c.historyDamaged || len(c.historyCursor) > 0 {
		t.Fatalf("damaged page kept paging: damaged=%v cursor=%q", c.historyDamaged, c.historyCursor)
	}
	assertHeadPrependReleased(t, c)
	if got := c.snapshotForView().Messages[0].Text; got != before {
		t.Fatalf("damaged page lost the merged head text")
	}
	if ptr := uintptr(unsafe.Pointer(unsafe.StringData(c.messages[0].Text))); len(oldBuf) > 0 &&
		ptr >= uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf))) && ptr < uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf)))+uintptr(len(oldBuf)) {
		t.Fatal("head text still aliases the released spare")
	}
}

// A stale reply is not part of the current chain: it must neither apply nor
// clear the live head state, and the valid chain must still terminate
// cleanly afterwards.
func TestHistoryStaleReplyKeepsHeadPrependSpare(t *testing.T) {
	c := &chatSession{sessionID: "s", historyCursor: json.RawMessage("0")}
	seedHeadPrepend(t, c, json.RawMessage("0"), json.RawMessage("1"))
	if c.publishOlderHistoryLocked("s", c.historyGen+9, json.RawMessage("1"), historyContinuesPage(), json.RawMessage("0"), false, true) ||
		c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("zzz"), historyContinuesPage(), json.RawMessage("0"), false, true) ||
		c.publishOlderHistoryLocked("other", c.historyGen, json.RawMessage("1"), historyContinuesPage(), json.RawMessage("0"), false, true) {
		t.Fatal("stale reply accepted")
	}
	if c.headPrependBuf == nil || c.historyDamaged || string(c.historyCursor) != "1" {
		t.Fatalf("stale reply cleared live chain: spare=%v damaged=%v cursor=%q", c.headPrependBuf != nil, c.historyDamaged, c.historyCursor)
	}
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), historyContinuesPage(), json.RawMessage("0"), false, true) {
		t.Fatal("valid cycle reply rejected after stale attempts")
	}
	assertHeadPrependReleased(t, c)
}

// Terminal release clones only the head text: an in-flight snapshot row is
// not rewritten in place, the view keeps its backing (no full rebuild), and
// the next sync copies just that dirty row.
func TestHistoryTerminalReleaseSyncsOnlyHeadRow(t *testing.T) {
	c := &chatSession{sessionID: "s", historyCursor: json.RawMessage("0")}
	for range 64 {
		c.appendLocked("assistant", "", "row")
	}
	c.syncViewLocked()
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("0"), historyContinuesPage(), json.RawMessage("1"), false, true) {
		t.Fatal("continues page rejected")
	}
	c.syncViewLocked()
	inFlight := c.snapshotForView()
	inFlightVersion := inFlight.Messages[0].Version
	viewBase := unsafe.SliceData(c.viewMessages)
	oldBuf := c.headPrependBuf
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), builtHistoryPage{}, nil, false, false) {
		t.Fatal("final page rejected")
	}
	assertHeadPrependReleased(t, c)
	// The published row was not rewritten behind the renderer's back.
	if inFlight.Messages[0].Version != inFlightVersion {
		t.Fatal("terminal release mutated an in-flight snapshot row")
	}
	if c.viewFullSync || unsafe.SliceData(c.viewMessages) != viewBase || len(c.viewMessages) != 64 {
		t.Fatalf("terminal release discarded the view: fullSync=%v rows=%d", c.viewFullSync, len(c.viewMessages))
	}
	// The transcript row was cloned away from the spare.
	if ptr := uintptr(unsafe.Pointer(unsafe.StringData(c.messages[0].Text))); ptr >= uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf))) &&
		ptr < uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf)))+uintptr(len(oldBuf)) {
		t.Fatal("transcript head text still aliases the released spare")
	}
	c.syncViewLocked()
	view := c.snapshotForView()
	if view.Messages[0].Text != c.messages[0].Text || view.Messages[0].Version != c.messages[0].Version {
		t.Fatal("sync did not fold the cloned head row into the view")
	}
	if len(view.Messages) != 64 || view.Messages[63].Text != "row" {
		t.Fatalf("sync corrupted untouched rows: %d rows", len(view.Messages))
	}
}

// Closing with no intervening frame must still drop the view's reference to
// the released spare (by detaching the cached view, not by rewriting the
// possibly published row), and a later snapshot rebuilds from the transcript.
func TestHistoryTerminalReleaseCloseWithoutFrameReleasesSpare(t *testing.T) {
	c := newChatSession("", "", nil, nil)
	c.sessionID = "s"
	c.historyCursor = json.RawMessage("0")
	seedHeadPrepend(t, c, json.RawMessage("0"), json.RawMessage("1"))
	before := c.messages[0].Text
	oldBuf := c.headPrependBuf
	if !c.publishOlderHistoryLocked("s", c.historyGen, json.RawMessage("1"), builtHistoryPage{}, nil, false, false) {
		t.Fatal("final page rejected")
	}
	assertHeadPrependReleased(t, c)
	c.Close()
	c.mu.Lock()
	viewDetached := c.viewMessages == nil
	for i := range c.viewMessages {
		if ptr := uintptr(unsafe.Pointer(unsafe.StringData(c.viewMessages[i].Text))); len(c.viewMessages[i].Text) > 0 &&
			ptr >= uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf))) && ptr < uintptr(unsafe.Pointer(unsafe.SliceData(oldBuf)))+uintptr(len(oldBuf)) {
			c.mu.Unlock()
			t.Fatal("closed session's view still aliases the released spare")
		}
	}
	c.mu.Unlock()
	if !viewDetached {
		t.Log("view retained at close but no row aliases the spare")
	}
	if got := c.snapshotForView().Messages[0].Text; got != before {
		t.Fatalf("snapshot after close = %d bytes, want the merged head text", len(got))
	}
}
