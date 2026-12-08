package app

import (
	"encoding/json"
	"testing"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/conversation"
)

func TestRound2Task2StreamDeltaBypassesShellRevision(t *testing.T) {
	shellPublishes := 0
	chatPublishes := 0
	c := newChatSession("", "/proj", nil, func() { shellPublishes++ })
	c.chatChanged = func() { chatPublishes++ }
	c.mu.Lock()
	c.sessionID = "s1"
	c.ready = true
	c.busy = true
	c.appendLocked("user", "u1", "hi")
	c.mu.Unlock()

	params, _ := json.Marshal(map[string]any{
		"sessionId": "s1",
		"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"messageId":     "m1",
			"content":       map[string]any{"type": "text", "text": "hello"},
		},
	})
	c.event(acp.Packet{Method: "session/update", Params: params})
	if shellPublishes != 0 || chatPublishes != 1 {
		t.Fatalf("after stream delta: shellPublishes=%d chatPublishes=%d, want 0, 1", shellPublishes, chatPublishes)
	}
	snap := c.snapshotForView()
	if snap.TranscriptSeq < 2 {
		t.Fatalf("TranscriptSeq = %d, want >= 2", snap.TranscriptSeq)
	}
	if got := snap.Messages[len(snap.Messages)-1].Version; got < 2 {
		t.Fatalf("streamed message Version = %d, want >= 2", got)
	}
}

func TestRound2Task2SessionActionsCachedWhenUnchanged(t *testing.T) {
	c := NewCoordinator()
	s := &ProjectWindow{coord: c, project: t.TempDir(), shell: chrome.DefaultShell()}
	s.chat = newChatSession("", s.project, nil, nil)
	s.chat.mu.Lock()
	s.chat.ready = true
	s.chat.configs = []conversation.ConfigOption{{ID: "model", Options: []conversation.ConfigChoice{{Value: "m1", Name: "m1"}}}}
	s.chat.mu.Unlock()

	_ = c.sessionActions(s)
	allocs := testing.AllocsPerRun(50, func() {
		_ = c.sessionActions(s)
	})
	if allocs > 0 {
		t.Fatalf("cached sessionActions allocated %.1f allocs/run, want 0", allocs)
	}
}
