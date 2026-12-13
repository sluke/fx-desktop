package app

import (
	"encoding/json"
	"testing"
)

func TestCancelConfigKeepsSessionAndRejectsLateReply(t *testing.T) {
	for _, batch := range []bool{false, true} {
		h := newPipeHarness(t, false)
		c := h.chat
		if batch {
			c.setAdvanced("high", true, false)
		} else {
			c.setConfig("model", "old")
		}
		old := h.read("session/set_config_option")
		if !c.cancelConfig() || c.cancelConfig() {
			t.Fatal("cancel must be accepted exactly once")
		}
		cancel := h.read("$/cancel_request")
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(cancel.Params, &p) != nil || string(p.RequestID) != string(old.ID) || len(cancel.ID) != 0 {
			t.Fatalf("wrong cancel notification %+v", cancel)
		}
		c.setConfig("model", "vercel/auto")
		next := h.read("session/set_config_option")
		reply := func(id json.RawMessage, model string) {
			h.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"configOptions": []map[string]string{{"id": "model", "currentValue": model}}}})
		}
		reply(next.ID, "vercel/auto")
		reply(old.ID, "old")
		awaitChat(t, c, func(s chatSnapshot) bool { return !s.ConfigChanging })
		if !c.submit("still connected", nil, nil) {
			t.Fatal("cancel closed chat")
		}
		h.finish(h.read("session/prompt"), "end_turn")
		if s := c.snapshot(); s.Model != "vercel/auto" || s.Problem != "" || s.Fast || s.Effort == "high" {
			t.Fatalf("late response changed state: %+v", s)
		}
	}
}

func TestConfigRemoteCancellationIsNotAChatFailure(t *testing.T) {
	h := newPipeHarness(t, false)
	h.chat.setConfig("provider", "google")
	p := h.read("session/set_config_option")
	h.write(map[string]any{"jsonrpc": "2.0", "id": p.ID, "error": map[string]any{"code": -32800, "message": "Request cancelled"}})
	s := awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.ConfigChanging })
	if !s.Ready || s.Problem != "" || s.AdvancedProblem != "" {
		t.Fatalf("cancel left session unusable: %+v", s)
	}
}
