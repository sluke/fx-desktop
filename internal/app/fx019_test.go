package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/fxbin"
	"fx-desktop/internal/testutil"
)

func TestBareCompactBoundaryAndCommandGeneration(t *testing.T) {
	if !bareCompact("  /compact  ", nil, nil) || bareCompact("/compact please", nil, nil) || bareCompact("/compact", []promptImage{{Name: "a.png"}}, nil) {
		t.Fatal("bare /compact boundary is wrong")
	}
	c := newChatSession("", t.TempDir(), nil, func() {})
	c.event(commandPacket("other-session", "compact"))
	c.mu.Lock()
	c.sessionID = "fixture-session"
	c.bindCommandSessionLocked()
	advertised := c.compactAdvertised
	c.mu.Unlock()
	if advertised {
		t.Fatal("a command advertised for another session survived")
	}
	c.mu.Lock()
	c.sessionID = ""
	c.compactAdvertised = false
	c.commandSession = ""
	c.mu.Unlock()
	c.event(commandPacket("fixture-session", "compact"))
	c.mu.Lock()
	c.sessionID = "fixture-session"
	c.bindCommandSessionLocked()
	advertised = c.compactAdvertised
	c.mu.Unlock()
	if !advertised {
		t.Fatal("a command that arrived before the session id was dropped")
	}
	c.event(commandPacket("fixture-session", "compact"))
	c.mu.Lock()
	if !c.compactAdvertised {
		t.Fatal("matching command update was ignored")
	}
	c.ready = true
	c.busy = true
	paused := len(c.pausedQueued)
	c.mu.Unlock()
	if c.send("/compact", nil, nil, true) {
		t.Fatal("busy /compact was accepted")
	}
	snap := c.snapshot()
	if len(snap.Messages) != 0 || snap.PausedQueued != paused || !strings.Contains(snap.Problem, "idle") {
		t.Fatalf("busy compact changed the transcript: %+v", snap)
	}
}

func commandPacket(sessionID, name string) acp.Packet {
	payload := `{"sessionId":"` + sessionID + `","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"` + name + `"}]}}`
	return acp.Packet{Method: "session/update", Params: []byte(payload)}
}

func TestCompactDoesNotDeliverAUserMessage(t *testing.T) {
	t.Setenv("FX_DESKTOP_ACP_TEST_COMMANDS", "1")
	c := chatFixture(t)
	if c.send("/compact", nil, nil, true) {
		t.Fatal("/compact consumed the draft")
	}
	snap := awaitChat(t, c, func(s chatSnapshot) bool {
		return !s.Busy && s.InputTokens == 9 && hasText(s, "Compacted summary")
	})
	if snap.Recovery == "Compacted summary" || snap.Recovery == compactProgress {
		t.Fatalf("compact progress was taken from the reply: %q", snap.Recovery)
	}
	for _, message := range snap.Messages {
		if message.Role == "user" {
			t.Fatalf("compact was delivered as a user message: %+v", message)
		}
	}
}

func TestCompactWithoutTheCommandIsRefused(t *testing.T) {
	c := chatFixture(t)
	if c.send("/compact", nil, nil, true) {
		t.Fatal("accepted /compact from an fx that did not offer it")
	}
	snap := c.snapshot()
	if snap.Problem == "" || hasText(snap, "/compact") {
		t.Fatalf("refusal = %+v", snap.Problem)
	}
}

func TestContinueRecoveryDoesNotReplayToolsOrQueuedText(t *testing.T) {
	t.Setenv("FX_DESKTOP_ACP_TEST_REPLAY_TOOL", "1")
	prompts := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("FX_DESKTOP_ACP_TEST_PROMPTS", prompts)
	c := chatFixtureSetup(t, func(c *chatSession) { c.continueRecovery = true }, "--resume", "fixture-session")
	body, err := os.ReadFile(prompts)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if strings.Count(text, "continueRecovery") != 1 || strings.Contains(text, "Earlier question") || strings.Contains(text, "Read old") {
		t.Fatalf("prompts = %s", text)
	}
	snap := c.snapshot()
	if !hasText(snap, "Earlier question") || !hasTitle(snap, "Read old") {
		t.Fatalf("load replay missing: %+v", snap.Messages)
	}
	for _, message := range snap.Messages {
		if message.Role == "user" && message.Text != "Earlier question" {
			t.Fatalf("continued turn resent a user message: %+v", message)
		}
	}
	paused := newChatSession("", t.TempDir(), nil, nil)
	paused.adoptPaused([]queuedPrompt{{text: "still queued"}})
	paused.mu.Lock()
	defer paused.mu.Unlock()
	if len(paused.queued) != 0 || len(paused.pausedQueued) != 1 || paused.pausedQueued[0].text != "still queued" {
		t.Fatalf("paused queue was armed for delivery: queued=%d paused=%d", len(paused.queued), len(paused.pausedQueued))
	}
}

func TestContinueRecoveryReportsNoTurn(t *testing.T) {
	t.Setenv("FX_DESKTOP_ACP_TEST_NO_TURN", "1")
	c := startChatFixture(t, func(c *chatSession) { c.continueRecovery = true }, "--resume", "fixture-session")
	deadline := time.Now().Add(5 * time.Second)
	var snap chatSnapshot
	for time.Now().Before(deadline) {
		snap = c.snapshot()
		if snap.Ready && strings.Contains(snap.Problem, "no turn") {
			if !hasText(snap, "Earlier question") {
				t.Fatalf("history was dropped: %+v", snap.Messages)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no-turn error did not surface: %+v", snap)
}

func TestContinueRecoveryReplaysHistoryBeforePausedRows(t *testing.T) {
	c := chatFixtureSetup(t, func(c *chatSession) {
		c.continueRecovery = true
		c.adoptPaused([]queuedPrompt{{text: "Unsent follow-up"}, {text: "Second follow-up"}})
	}, "--resume", "fixture-session")
	texts, _, statuses := userRows(c.snapshot())
	if strings.Join(texts, "|") != "Earlier question|Unsent follow-up|Second follow-up" || statuses[1] != "paused" || statuses[2] != "paused" {
		t.Fatalf("history and paused rows: texts=%q statuses=%q", texts, statuses)
	}
}

func TestContinuationFinishesMessagesAndApproval(t *testing.T) {
	h := newPipeHarness(t, false)
	go h.chat.continueLoadedTurn(h.chat.client, "s")
	prompt := h.read("session/prompt")
	h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "continued",
		"content": map[string]string{"type": "text", "text": "continued output"}})
	h.write(map[string]any{"jsonrpc": "2.0", "id": "approval-retracted-by-agent",
		"method": "session/request_permission", "params": map[string]any{"sessionId": "s",
			"toolCall": map[string]string{"title": "Read fixture"},
			"options":  []map[string]string{{"name": "Allow once", "optionId": "allow_once", "kind": "allow_once"}},
		}})
	h.finish(prompt, "end_turn")
	state := h.chat.snapshot()
	if len(state.Messages) != 1 || state.Messages[0].Text != "continued output" || !state.Messages[0].Done || state.Permission != nil {
		t.Fatalf("continuation left unfinished state: messages=%+v permission=%+v", state.Messages, state.Permission)
	}
}

func TestFailedRecoveryRetainsPausedRowsForRetry(t *testing.T) {
	for _, failure := range []string{"admission", "handshake"} {
		t.Run(failure, func(t *testing.T) {
			c := newChatSession("", t.TempDir(), []string{"--resume", "fixture-session"}, nil)
			c.continueRecovery = true
			c.adoptPaused([]queuedPrompt{{text: "first"}, {text: "second"}})
			if failure == "admission" {
				c.abandon(errors.New("previous process still owns the writer"))
			} else {
				c.fail(errors.New("lost during handshake"))
			}
			state := c.snapshot()
			if state.Problem == "" || state.Ready || len(state.Messages) != 2 || state.PausedQueued != 2 || c.resumableSessionID() != "fixture-session" {
				t.Fatalf("failed connection lost state: %+v", state)
			}
			prompts := c.exportPaused()
			c.Close()
			if len(c.exportPaused()) != 0 || len(prompts) != 2 || prompts[0].text != "first" || prompts[1].text != "second" {
				t.Fatalf("queued prompts were lost or retained after close: %v", prompts)
			}
			next := chatFixtureSetup(t, func(next *chatSession) {
				next.continueRecovery = true
				next.adoptPaused(prompts)
			}, "--resume", "fixture-session")
			texts, _, statuses := userRows(next.snapshot())
			if strings.Join(texts, "|") != "Earlier question|first|second" || statuses[1] != "paused" || statuses[2] != "paused" {
				t.Fatalf("retry transcript: texts=%q statuses=%q", texts, statuses)
			}
		})
	}
}

func TestACPProtocolVersion2IsRefused(t *testing.T) {
	t.Setenv("FX_DESKTOP_ACP_TEST_PROTOCOL", "2")
	c := startChatFixture(t, nil)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := c.snapshot()
		if strings.Contains(snap.Problem, "not supported") {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("protocol 2 was not refused: %+v", c.snapshot())
}

func TestRunningSessionKeepsItsBinaryWhenTheResolvedFxChanges(t *testing.T) {
	home := testutil.IsolateHome(t)
	oldPath := filepath.Join(home, "fx-old")
	newPath := filepath.Join(home, "fx-new")
	if err := os.WriteFile(oldPath, []byte("#!/bin/sh\necho 0.0.18\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("#!/bin/sh\necho 0.0.19\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FX_DESKTOP_FX_PATH", oldPath)
	c := NewCoordinator()
	c.refreshFx()
	waitForFx(t, func() bool { return c.fxVersionSnapshot() == "fx v0.0.18" })
	running := newChatSession(c.fxPathSnapshot(), t.TempDir(), nil, nil)
	running.bindIdentity(c.fxIdentitySnapshot())
	started := running.bound
	t.Setenv("FX_DESKTOP_FX_PATH", newPath)
	c.refreshFx()
	waitForFx(t, func() bool { return c.fxVersionSnapshot() == "fx v0.0.19" })
	if running.executable != oldPath || running.boundVersionLabel() != "fx v0.0.18" {
		t.Fatalf("running session moved to %s %s", running.executable, running.boundVersionLabel())
	}
	if started.Same(c.fxIdentitySnapshot()) {
		t.Fatal("the new file reused the previous identity cache")
	}
	fresh := newChatSession(c.fxPathSnapshot(), t.TempDir(), nil, nil)
	fresh.bindIdentity(c.fxIdentitySnapshot())
	if fresh.executable != newPath || fresh.boundVersionLabel() != "fx v0.0.19" {
		t.Fatalf("next session = %s %s", fresh.executable, fresh.boundVersionLabel())
	}
	if c.fxSupports018() != true {
		t.Fatal("0.0.19 should allow 0.0.18 features")
	}
	c.fxIdentity = fxbin.ParseIdentity("0.0.17")
	if c.fxSupports018() {
		t.Fatal("exact 0.0.17 was treated as 0.0.18")
	}
	c.fxIdentity = fxbin.ParseIdentity("0.0.19-dev")
	if !c.fxSupports018() {
		t.Fatal("a dev build should be allowed to report its own capability errors")
	}
}

func TestUpgradeSlotRejectsOverlapAndKeepsTheOldIdentityOnFailure(t *testing.T) {
	home := testutil.IsolateHome(t)
	path := filepath.Join(home, "fx")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 0.0.18\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FX_DESKTOP_FX_PATH", path)
	t.Setenv("FX_AUTO_UPGRADE", "1")
	c := NewCoordinator()
	c.refreshFx()
	waitForFx(t, func() bool { return c.fxVersionSnapshot() == "fx v0.0.18" })
	if c.startUpgrade("launch", path) {
		t.Fatal("launch upgrade ran beside FX_AUTO_UPGRADE")
	}
	t.Setenv("FX_AUTO_UPGRADE", "0")
	started := make(chan struct{})
	release := make(chan struct{})
	previous := runFxUpgrade
	runFxUpgrade = func(context.Context, string) error {
		close(started)
		<-release
		return errors.New("upgrade failed")
	}
	t.Cleanup(func() { runFxUpgrade = previous })
	if !c.startUpgrade("launch", path) {
		t.Fatal("launch upgrade did not start")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upgrade did not start")
	}
	if c.startUpgrade("manual", path) {
		t.Fatal("a second upgrade overlapped the first")
	}
	close(release)
	waitForFx(t, func() bool {
		c.upgradeMu.Lock()
		defer c.upgradeMu.Unlock()
		return !c.upgradeRunning
	})
	if got := c.fxVersionSnapshot(); got != "fx v0.0.18" {
		t.Fatalf("failed upgrade changed the identity to %s", got)
	}
}

func TestContinueOutlivesAShortHandshakeBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "fake-fx")
	script := `#!/bin/sh
IFS= read -r initialize || exit 0
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
IFS= read -r load || exit 0
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"fixture"}}'
IFS= read -r prompt || exit 0
case "$prompt" in
  *continueRecovery*) sleep 2.5; echo '{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":3,"outputTokens":4}}}' ;;
  *) exit 3 ;;
esac
while IFS= read -r other; do :; done
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	chat := newChatSession(path, root, []string{"--resume", "fixture"}, nil)
	chat.continueRecovery = true
	chat.handshakeTimeout = 1500 * time.Millisecond
	t.Cleanup(chat.Close)
	go chat.connect()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		st := chat.status()
		if st.Ready && !st.Busy && !strings.Contains(st.Problem, "Could not continue") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("continue did not finish past the handshake budget: %+v", chat.status())
}

func hasText(s chatSnapshot, text string) bool {
	for _, message := range s.Messages {
		if strings.Contains(message.Text, text) {
			return true
		}
	}
	return false
}

func hasTitle(s chatSnapshot, title string) bool {
	for _, message := range s.Messages {
		if message.Title == title {
			return true
		}
	}
	return false
}

func TestContinuationReopensReplayedAssistantRow(t *testing.T) {
	h := newPipeHarness(t, false)
	update := func(text string) {
		h.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "same-reply",
			"content": map[string]string{"type": "text", "text": text}})
	}
	update("before")
	awaitChat(t, h.chat, func(s chatSnapshot) bool { return len(s.Messages) == 1 })
	h.chat.mu.Lock()
	h.chat.finishMessagesLocked()
	h.chat.mu.Unlock()
	go h.chat.continueLoadedTurn(h.chat.client, "s")
	prompt := h.read("session/prompt")
	update(" after")
	during := awaitChat(t, h.chat, func(s chatSnapshot) bool {
		return len(s.Messages) == 1 && s.Messages[0].Text == "before after"
	})
	h.finish(prompt, "end_turn")
	if during.Messages[0].Done {
		t.Fatalf("updating replayed row %d was still done during continuation", during.Messages[0].ID)
	}
	if final := h.chat.snapshot(); len(final.Messages) != 1 || !final.Messages[0].Done {
		t.Fatalf("continued row was not finalized: %+v", final.Messages)
	}
}
