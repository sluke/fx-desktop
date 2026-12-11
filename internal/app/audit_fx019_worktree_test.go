package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/testutil"
)

func TestAuditFx019PausedRecoveryKeepsPreparedResource(t *testing.T) {
	original := newChatSession("", t.TempDir(), nil, nil)
	resource := promptMention{Abs: "/fixture/main.go", Text: "package fixture\n"}
	original.adoptPaused([]queuedPrompt{{text: "review @main.go", mentions: []promptMention{resource}}})
	replacement := newChatSession("", t.TempDir(), nil, nil)
	t.Cleanup(replacement.Close)
	replacement.adoptPaused(original.exportPaused())
	original.Close()
	got := replacement.exportPaused()[0].mentions[0]
	if got != resource {
		t.Fatalf("old connection cleared replacement's prepared resource: got %+v", got)
	}
}

func TestAuditFx019PausedRecoveryCannotChangeReplayedRow(t *testing.T) {
	original := newChatSession("", t.TempDir(), nil, nil)
	t.Cleanup(original.Close)
	old := original.appendLocked("user", "", "unsent B")
	original.adoptPaused([]queuedPrompt{{text: "unsent B", messageID: original.messages[old].ID, messageIndex: old}})
	replacement := newChatSession("", t.TempDir(), nil, nil)
	t.Cleanup(replacement.Close)
	replacement.adoptPaused(original.exportPaused())
	replayed := replacement.appendLocked("user", "user:remote-id", "saved A")
	if replacement.discardQueued() != 1 {
		t.Fatal("expected the paused message to be discarded")
	}
	if got := replacement.messages[replayed].Status; got != "" {
		t.Fatalf("discard changed unrelated replayed row to %q", got)
	}
}

func TestAuditFx019ContinueIsStoppableWhileWaitingForFx(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	path, started := filepath.Join(root, "fake-fx"), filepath.Join(root, "continued")
	t.Setenv("FX_AUDIT_CONTINUE_STARTED", started)
	script := `#!/bin/sh
IFS= read -r initialize || exit 0
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
IFS= read -r load || exit 0
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"fixture"}}'
IFS= read -r prompt || exit 0
case "$prompt" in
  *continueRecovery*) : > "$FX_AUDIT_CONTINUE_STARTED" ;;
  *) exit 3 ;;
esac
IFS= read -r stop || exit 0
case "$stop" in
  *session/cancel*|*cancel_request*) echo '{"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}' ;;
  *) exit 4 ;;
esac
while IFS= read -r other; do :; done
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	chat := newChatSession(path, root, []string{"--resume", "fixture"}, nil)
	chat.continueRecovery = true
	t.Cleanup(func() {
		chat.Close()
		select {
		case <-chat.closedDone:
		case <-time.After(5 * time.Second):
			t.Error("continuation fixture did not close")
		}
	})
	go chat.connect()
	waitForFx(t, func() bool { _, err := os.Stat(started); return err == nil })
	if st := chat.status(); !st.Busy {
		t.Fatalf("fx is waiting on the continuation while chat reports ready=%t busy=%t; Stop cannot act", st.Ready, st.Busy)
	}
	chat.stopTurn()
	waitForFx(t, func() bool { return !chat.status().Busy && chat.status().Ready })
}

func TestAuditFx019AskToolsKeepCallIDAndTerminalStatus(t *testing.T) {
	stdout := strings.Join([]string{
		`{"type":"tool_start","call_id":"a","name":"read"}`,
		`{"type":"tool_end","call_id":"a","name":"read","status":"failed","error":"missing"}`,
		`{"type":"tool_start","call_id":"b","name":"read"}`,
		`{"type":"tool_end","call_id":"b","name":"read","status":"completed"}`,
		`{"type":"result","final_output":"finished","exit_code":0}`,
	}, "\n") + "\n"
	result := resolveAskStream(fxStreams{stdout: stdout}, false)
	if !strings.Contains(result.toolProgress, "read failed") || !strings.Contains(result.toolProgress, "read completed") {
		t.Fatalf("two distinct tool outcomes collapsed into %q", result.toolProgress)
	}
}

func TestAuditFx019AskResultAfterCaptureCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	path := filepath.Join(t.TempDir(), "fake-fx")
	answer := strings.Repeat("answer", 1024)
	script := `#!/bin/sh
i=0
while [ "$i" -lt 50 ]; do
  echo '{"type":"unknown_but_valid","detail":"oversized progress history"}'
  i=$((i+1))
done
echo '{"type":"result","final_output":"` + answer + `","exit_code":0}'
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	streams := runAskStream(t.Context(), path, filepath.Dir(path), 1024, nil, nil)
	if streams.stdout != "" || !streams.stdoutTruncated {
		t.Fatalf("streamed stdout was retained or its budget was lost: bytes=%d, truncated=%v", len(streams.stdout), streams.stdoutTruncated)
	}
	if streams.err != nil {
		t.Fatal(streams.err)
	}
	output, _, problem := resolveAskStream(streams, false).presentation()
	if output != answer || problem != "" {
		t.Fatalf("successfully written %d-byte result was lost: output size=%d problem=%q", len(answer), len(output), problem)
	}
}

func TestAuditFx019IdentityDoesNotMixExecutableGenerations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture and atomic rename of open executable")
	}
	root := testutil.IsolateHome(t)
	path, entered, release := filepath.Join(root, "fx"), filepath.Join(root, "entered"), filepath.Join(root, "release")
	t.Setenv("FX_AUDIT_VERSION_ENTERED", entered)
	t.Setenv("FX_AUDIT_VERSION_RELEASE", release)
	old := `#!/bin/sh
case "$1" in
  --version)
    : > "$FX_AUDIT_VERSION_ENTERED"
    while [ ! -f "$FX_AUDIT_VERSION_RELEASE" ]; do sleep .01; done
    echo 0.0.18 ;;
  *) echo '{}' ;;
esac
`
	next := "#!/bin/sh\ncase \"$1\" in --version) echo 0.0.19 ;; *) echo '{}' ;; esac\n"
	if err := os.WriteFile(path, []byte(old), 0755); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(root, "new-fx")
	if err := os.WriteFile(newPath, []byte(next), 0755); err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator()
	c.fxPath, c.fxGeneration = path, 1
	done := make(chan bool, 1)
	go func() { done <- c.refreshFxVersion(path, 1) }()
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
	waitForFx(t, func() bool { _, err := os.Stat(entered); return err == nil })
	if err := os.Rename(newPath, path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("version worker did not finish")
	}
	id := c.fxIdentitySnapshot()
	if id.Raw == "0.0.18" && id.Size == int64(len(next)) {
		t.Fatalf("published version %q together with replacement file's size %d", id.Raw, id.Size)
	}
}
