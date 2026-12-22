package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/configdir"
	"fx-desktop/internal/conversation"
	"fx-desktop/internal/fxhome"
	"fx-desktop/internal/sessionstats"
	"fx-desktop/internal/testutil"
)

// A message queued behind /compact or /rename is delivered as soon as the
// command succeeds — without another send — in the order it was typed.
func TestCommandTurnQueueDrainsAfterSuccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cmd      string
		steering bool
	}{
		{"compact", "/compact", false},
		{"rename", "/rename fixture", false},
		{"compact with steering advertised", "/compact", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeHarness(t, tc.steering)
			h.chat.compactAdvertised = true
			h.chat.renameAdvertised = true
			s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
			s.sendDraft(tc.cmd, nil)
			p := h.read("session/prompt")
			if !strings.Contains(string(p.Params), tc.cmd) {
				t.Fatal(string(p.Params))
			}
			s.chatUI.Draft = "follow-up A"
			if !s.sendDraft(s.chatUI.Draft, nil) {
				t.Fatal("message during a command was refused")
			}
			h.reply(p, "end_turn")
			// No further send: A must arrive on its own, first.
			a := h.read("session/prompt")
			if !strings.Contains(string(a.Params), "follow-up A") {
				t.Fatalf("queued message did not follow the command: %s", a.Params)
			}
			h.finish(a, "end_turn")
			st := h.chat.snapshot()
			if st.PausedQueued != 0 || st.Queued != 0 {
				t.Fatalf("queue left behind: %+v", st)
			}
		})
	}
}

// A cancelled command pauses the queued message instead of delivering it,
// and the paused queue survives for an explicit resume.
func TestCommandTurnCancelledPausesQueuedMessage(t *testing.T) {
	h := newPipeHarness(t, false)
	h.chat.compactAdvertised = true
	s := &ProjectWindow{chat: h.chat, coord: &Coordinator{}, project: t.TempDir()}
	s.sendDraft("/compact", nil)
	p := h.read("session/prompt")
	s.chatUI.Draft = "follow-up A"
	if !s.sendDraft(s.chatUI.Draft, nil) {
		t.Fatal("message during a command was refused")
	}
	h.reply(p, "cancelled")
	st := awaitChat(t, h.chat, func(s chatSnapshot) bool { return !s.Busy && s.PausedQueued == 1 })
	if st.Queued != 0 || !strings.Contains(st.Problem, "cancelled") {
		t.Fatalf("cancelled command did not pause the queue: %+v", st)
	}
}

// Closing a window detaches its draft flush, but a quit that follows must
// still wait for that last write instead of exiting on the unregistered
// window.
func TestClosedWindowDraftFlushBlocksQuit(t *testing.T) {
	root := t.TempDir()
	c := &Coordinator{stats: sessionstats.New(filepath.Join(root, "stats.json")), quitBudget: 3 * time.Second}
	barrier := make(chan struct{})
	path := filepath.Join(root, "draft.json")
	s := &ProjectWindow{coord: c, drafts: &draftSlot{previous: barrier, path: path}}
	c.addSession(s)
	s.chatUI.Draft = "latest edit"
	s.draftEdited()
	// The same steps as the project window's OnClosed handler.
	flushed := s.finishDraft()
	c.removeSession(s)
	quit := make(chan struct{})
	c.beginQuit(nil, func() { close(quit) })
	select {
	case <-quit:
		t.Fatal("quit callback ran with closed-window draft still blocked")
	case <-time.After(100 * time.Millisecond):
	}
	close(barrier)
	waitClosed(t, flushed, "draft flush did not finish")
	waitClosed(t, quit, "quit did not finish")
	if d, e := readDraft(path); e != nil || d.Text != "latest edit" {
		t.Fatalf("last edit lost: %v %q", e, d.Text)
	}
}

// lateRestoreWindow builds a window whose saved-draft restore callback is
// captured before it runs, so a test can edit first and apply it late.
func lateRestoreWindow(t *testing.T) (*ProjectWindow, func(), string) {
	t.Helper()
	root := testutil.IsolateHome(t)
	dir, err := configdir.Root()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := fxhome.Root()
	if err != nil {
		t.Fatal(err)
	}
	callbacks := make(chan func(), 1)
	s := &ProjectWindow{coord: &Coordinator{}, project: filepath.Join(root, "work"), chat: &chatSession{}, loop: func(f func()) { callbacks <- f }}
	path := draftPath(dir, profile, s.project, "")
	if err := writeDraft(path, composerDraft{Text: "old text"}); err != nil {
		t.Fatal(err)
	}
	s.openDraft(true, nil)
	t.Cleanup(func() {
		if done := s.finishDraft(); done != nil {
			<-done
		}
	})
	var apply func()
	select {
	case apply = <-callbacks:
	case <-time.After(3 * time.Second):
		t.Fatal("missing restore callback")
	}
	return s, apply, path
}

// Attachment edits after a restore was queued invalidate that restore, even
// when the attachment is removed again before the callback runs.
func TestLateRestoreAfterAttachmentEditsStaysEmpty(t *testing.T) {
	t.Run("add then remove", func(t *testing.T) {
		s, apply, path := lateRestoreWindow(t)
		if err := s.coord.attachImage(s, "tiny.png", pngBytes(t, 1, 1)); err != nil {
			t.Fatal(err)
		}
		s.coord.removeAttachment(s, s.chatUI.Attachments[0].ID)
		s.drafts.flush()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("draft not cleared: %v", err)
		}
		apply()
		if s.chatUI.Draft != "" {
			t.Fatalf("late restore brought back %q", s.chatUI.Draft)
		}
	})

	t.Run("no edit restores", func(t *testing.T) {
		s, apply, _ := lateRestoreWindow(t)
		apply()
		if s.chatUI.Draft != "old text" {
			t.Fatalf("undisturbed restore lost the draft: %q", s.chatUI.Draft)
		}
	})

	t.Run("removing a missing attachment is not an edit", func(t *testing.T) {
		s, apply, _ := lateRestoreWindow(t)
		s.coord.removeAttachment(s, 9999)
		apply()
		if s.chatUI.Draft != "old text" {
			t.Fatalf("a no-op removal invalidated the restore: %q", s.chatUI.Draft)
		}
	})
}

// The 129th image is refused with the reason named, the 128 accepted images
// and the text round-trip whole, and an over-limit file written by an older
// build is reported without being overwritten.
func TestDraftAttachmentLimitRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "draft.json")
	s := &ProjectWindow{coord: &Coordinator{}, chat: &chatSession{}, drafts: &draftSlot{path: path}}
	s.chatUI.Draft = "preserve this text"
	png := pngBytes(t, 1, 1)
	var refused error
	for i := range maxDraftImages + 1 {
		if err := s.coord.attachImage(s, fmt.Sprintf("%d.png", i), png); err != nil {
			refused = err
			if i != maxDraftImages {
				t.Fatalf("image %d refused early: %v", i+1, err)
			}
		}
	}
	if refused == nil || !strings.Contains(refused.Error(), fmt.Sprint(maxDraftImages)) {
		t.Fatalf("129th image refusal does not name the limit: %v", refused)
	}
	if len(s.chatUI.Attachments) != maxDraftImages {
		t.Fatalf("accepted %d images, want %d", len(s.chatUI.Attachments), maxDraftImages)
	}
	// Deleting one frees a slot again.
	s.coord.removeAttachment(s, s.chatUI.Attachments[0].ID)
	if err := s.coord.attachImage(s, "again.png", png); err != nil {
		t.Fatalf("add after delete refused: %v", err)
	}
	<-s.finishDraft()
	d, err := readDraft(path)
	if err != nil || d.Text != s.chatUI.Draft || len(d.Images) != maxDraftImages {
		t.Fatalf("accepted draft did not round-trip: %v (%d images)", err, len(d.Images))
	}
	if d.Images[0].Name != "1.png" || d.Images[len(d.Images)-1].Name != "again.png" {
		t.Fatalf("round-trip order wrong: %q … %q", d.Images[0].Name, d.Images[len(d.Images)-1].Name)
	}

	// A legacy over-limit file: readDraft reports it, writeDraft refuses to
	// write one, and the file is left byte-for-byte alone.
	legacyImages := make([]promptImage, maxDraftImages+1)
	for i := range legacyImages {
		legacyImages[i] = promptImage{Name: fmt.Sprintf("%d.png", i), MimeType: "image/png", Data: png}
	}
	if err := writeDraft(path, composerDraft{Text: "x", Images: legacyImages}); !errors.Is(err, errDraftTooManyImages) {
		t.Fatalf("writeDraft accepted an over-limit draft: %v", err)
	}
	raw, err := json.Marshal(composerDraft{Text: "legacy", Images: legacyImages})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDraft(path); !errors.Is(err, errDraftTooManyImages) {
		t.Fatalf("over-limit draft not reported as such: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(raw) {
		t.Fatalf("over-limit draft file was modified: %v", err)
	}
}

func formPacket(schema string) acp.Packet {
	return acp.Packet{ID: json.RawMessage("1"), Params: json.RawMessage(`{"sessionId":"s","mode":"form","requestedSchema":` + schema + `}`)}
}

// Enum becomes a choice list and is re-checked at response time; malformed
// required lists and unsupported constraints are refused at parse time.
func TestFormSchemaConstraints(t *testing.T) {
	_, r := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":["red","blue"]}}}`))
	if r == nil || len(r.Questions) != 1 || len(r.Questions[0].Choices) != 2 {
		t.Fatalf("enum schema not parsed as choices: %+v", r)
	}
	if _, _, ok := formResult(r.Questions, map[string]string{"q": "green"}); ok {
		t.Fatal("answer outside the enum was accepted")
	}
	if _, _, ok := formResult(r.Questions, map[string]string{"q": "red"}); !ok {
		t.Fatal("answer inside the enum was refused")
	}

	for name, schema := range map[string]string{
		"duplicate required":    `{"type":"object","required":["q","q"],"properties":{"q":{"type":"string"},"x":{"type":"string"}}}`,
		"missing property":      `{"type":"object","required":["q"],"properties":{"q":{"type":"string"},"x":{"type":"string"}}}`,
		"unknown required key":  `{"type":"object","required":["q","y"],"properties":{"q":{"type":"string"}}}`,
		"unsupported minLength": `{"type":"object","required":["q"],"properties":{"q":{"type":"string","minLength":2}}}`,
		"empty enum":            `{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":[]}}}`,
		"duplicate enum":        `{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":["red","red"]}}}`,
		"enum and oneOf":        `{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":["red"],"oneOf":[{"const":"red"}]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, r := parseQuestions(formPacket(schema)); r != nil {
				t.Fatalf("unsupported schema parsed as questions: %+v", r.Questions)
			}
		})
	}

	// Response construction re-checks even a hand-built question list.
	dup := []conversation.Question{{Key: "q"}, {Key: "q"}}
	if _, _, ok := formResult(dup, map[string]string{"q": "v"}); ok {
		t.Fatal("duplicate question keys accepted at response time")
	}
	one := []conversation.Question{{Key: "q"}}
	if _, _, ok := formResult(one, map[string]string{"q": "v", "extra": "x"}); ok {
		t.Fatal("answer for an unasked key accepted at response time")
	}
}
