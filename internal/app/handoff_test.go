package app

import (
	"testing"

	"fx-desktop/internal/app/chrome"
	"github.com/egoist/mygo/ui"
)

func TestHandoffResizeSelection(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	ts.Resize(1280, 800)
	ts.Frame()
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	ts.Resize(1200, 760)
	ts.Frame()
	ts.Frame()
	ts.Type("X")
	if got := s.chatUI.Draft; got != "abcdXf" {
		t.Fatalf("draft after resize = %q, want abcdXf", got)
	}
}

func TestHandoffAttachmentReplacement(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	s.chat.mu.Lock()
	s.chat.images = true
	s.chat.mu.Unlock()
	if err := s.coord.adoptAttachment(s, chrome.Attachment{Name: "old.png"}); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	ts.Frame()
	if !ts.HasText("old.png") {
		t.Fatal("initial chip missing")
	}
	s.coord.removeAttachment(s, s.chatUI.Attachments[0].ID)
	if err := s.coord.adoptAttachment(s, chrome.Attachment{Name: "new.png"}); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	ts.Frame()
	if old, new := ts.HasText("old.png"), ts.HasText("new.png"); old || !new {
		t.Fatalf("attachment chips after coalesced updates: old=%t new=%t", old, new)
	}
}

func TestHandoffAttachmentError(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	s.chat.mu.Lock()
	s.chat.images = true
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	const problem = "Could not read the selected image."
	s.coord.setAttachError(s, problem)
	ts.Frame()
	ts.Frame()
	if !ts.HasText(problem) {
		t.Fatal("published error was not displayed")
	}
}