package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"

	"github.com/egoist/mygo/ui"
)

func TestRound2Task5ReleasedClaimCannotAcquire(t *testing.T) {
	reg := &sessionRegistry{}
	claim, err := reg.claim("sess-1")
	if err != nil {
		t.Fatal(err)
	}
	claim.release()
	if claim.tryAcquire() {
		t.Fatal("released claim tryAcquire returned true, want false")
	}
	if err := claim.acquire(context.Background()); !errors.Is(err, errChatClosed) {
		t.Fatalf("released claim acquire err = %v, want errChatClosed", err)
	}
}

func TestRound2Task5MalformedPermissionRequestRejectsInsteadOfHanging(t *testing.T) {
	client, fromClient, _, stop := acp.NewPipe(func(acp.Packet) {})
	t.Cleanup(stop)

	chat := &chatSession{
		ctx:       context.Background(),
		client:    client,
		sessionID: "sess-1",
		byID:      map[string]int{},
	}

	respCh := make(chan acp.Packet, 1)
	go func() {
		var pkt acp.Packet
		_ = fromClient.Decode(&pkt)
		respCh <- pkt
	}()

	chat.event(acp.Packet{
		ID:     json.RawMessage(`42`),
		Method: "session/request_permission",
		Params: json.RawMessage(`{invalid json`),
	})

	select {
	case pkt := <-respCh:
		if string(pkt.ID) != "42" || pkt.Error == nil {
			t.Fatalf("unexpected reject response: %+v", pkt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("malformed session/request_permission did not send JSON-RPC reject response")
	}
}

func TestRound2Task5SendRejectsWhileStoppingAndRunTurnDoesNotDrainQueuedOnError(t *testing.T) {
	chat := &chatSession{
		ctx:      context.Background(),
		ready:    true,
		busy:     true,
		stopping: true,
		steering: true,
		byID:     map[string]int{},
	}
	if chat.send("hello", nil, nil, true) {
		t.Fatal("send succeeded while stopping")
	}

	client, fromClient, toClient, stop := acp.NewPipe(func(acp.Packet) {})
	t.Cleanup(stop)
	chat2 := &chatSession{
		ctx:       context.Background(),
		client:    client,
		ready:     true,
		busy:      true,
		sessionID: "s1",
		queued:    []queuedPrompt{{text: "second prompt"}},
		byID:      map[string]int{},
	}
	if !chat2.producers.enter() {
		t.Fatal("producers.enter failed")
	}

	calls := 0
	go func() {
		for {
			var req acp.Packet
			if err := fromClient.Decode(&req); err != nil {
				return
			}
			calls++
			_ = toClient.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32000, "message": "boom"},
			})
		}
	}()

	chat2.runTurn(client, "s1", chat2.turnGen, "first prompt", nil, nil)
	if calls != 1 {
		t.Fatalf("prompt calls = %d, want 1 (queued prompt must not auto-run after turn error)", calls)
	}
	chat2.mu.Lock()
	problem := chat2.problem
	queuedLen := len(chat2.queued)
	pausedLen := len(chat2.pausedQueued)
	chat2.mu.Unlock()
	if !strings.Contains(problem, "boom") {
		t.Fatalf("problem = %q, want boom error preserved", problem)
	}
	if queuedLen != 0 || pausedLen != 1 {
		t.Fatalf("queued=%d paused=%d, want 0 active and 1 paused", queuedLen, pausedLen)
	}
	st := chat2.status()
	if st.Queued != 0 || st.PausedQueued != 1 {
		t.Fatalf("status queued=%d paused=%d, want 0/1", st.Queued, st.PausedQueued)
	}
}

func TestRound2Task5LockSettingsFileCreatesMissingDir(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "fresh-fx-dir", "settings.lock")
	unlock, err := lockSettingsFile(lockPath)
	if err != nil {
		t.Fatalf("lockSettingsFile on missing parent dir failed: %v", err)
	}
	unlock()
}

func TestRound2Task5RunCommandAskInvalidatesWindow(t *testing.T) {
	c := &Coordinator{}
	s := &ProjectWindow{}
	var shellRev func() uint64
	ts := ui.NewTester(func() {
		_, shellRev, _ = s.viewRefresh.bindShell()
		ui.Text("ok")
	}, 400, 300)
	ts.Frame()
	before := shellRev()
	c.runCommand(s, "ask")
	ts.Frame()
	if !s.shell.AskOpen {
		t.Fatal("runCommand(ask) did not open Ask dialog")
	}
	if shellRev() <= before {
		t.Fatalf("runCommand(ask) did not advance shell revision: before=%d after=%d", before, shellRev())
	}
}
