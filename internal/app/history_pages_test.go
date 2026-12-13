package app

import (
	"encoding/json"
	"testing"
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
