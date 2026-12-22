package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/testutil"
)

// TestRemoveMissingAttachmentLeavesDraftIntact verifies that removing an
// attachment ID that does not exist leaves memory, error notices, draftEditGen,
// and on-disk drafts untouched, and survives restart restore.
func TestRemoveMissingAttachmentLeavesDraftIntact(t *testing.T) {
	s, apply, path := lateRestoreWindow(t)
	s.chatUI.AttachError = "keep this notice"
	genBefore := s.draftEditGen

	// Missing ID removal must be a total no-op.
	s.coord.removeAttachment(s, 9999)
	if s.draftEditGen != genBefore {
		t.Fatalf("draftEditGen moved on missing removal: %d -> %d", genBefore, s.draftEditGen)
	}
	if s.chatUI.AttachError != "keep this notice" {
		t.Fatalf("AttachError cleared on missing removal: %q", s.chatUI.AttachError)
	}

	apply()
	if s.chatUI.Draft != "old text" {
		t.Fatalf("fixture restore failed: %q", s.chatUI.Draft)
	}
	<-s.finishDraft()

	d, err := readDraft(path)
	if err != nil || d.Text != "old text" {
		t.Fatalf("visible=%q disk=%q err=%v", s.chatUI.Draft, d.Text, err)
	}

	// Reopen a fresh window and verify restart restore still recovers "old text".
	callbacks := make(chan func(), 2)
	reopened := &ProjectWindow{coord: s.coord, project: s.project, chat: &chatSession{}, loop: func(fn func()) { callbacks <- fn }}
	reopened.openDraft(true, nil)
	defer func() { <-reopened.finishDraft() }()
	select {
	case fn := <-callbacks:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("reopened restore did not arrive")
	}
	if reopened.chatUI.Draft != "old text" {
		t.Fatalf("restart restore = %q, want old text", reopened.chatUI.Draft)
	}

	// Double-clicking remove on a real attachment removes once and no-ops the second time.
	if err := reopened.coord.attachImage(reopened, "a.png", pngBytes(t, 2, 2)); err != nil {
		t.Fatal(err)
	}
	id := reopened.chatUI.Attachments[0].ID
	reopened.coord.removeAttachment(reopened, id)
	reopened.chatUI.AttachError = "after first remove"
	genAfterFirst := reopened.draftEditGen
	reopened.coord.removeAttachment(reopened, id)
	if reopened.draftEditGen != genAfterFirst || reopened.chatUI.AttachError != "after first remove" {
		t.Fatalf("duplicate remove click mutated state: gen=%d err=%q", reopened.draftEditGen, reopened.chatUI.AttachError)
	}
}

// TestReadImageBatchBoundsDecodesToRemainingCapacity verifies that image drops
// stop decoding once remaining slots are filled, handle full/one-slot/corrupt/
// oversized-then-small/concurrent/switched-conversation cases accurately.
func TestReadImageBatchBoundsDecodesToRemainingCapacity(t *testing.T) {
	testutil.IsolateHome(t)
	var decodes atomic.Int32
	origDecode := decodeImageAttachment
	decodeImageAttachment = func(name string, data []byte, limit chrome.ImageLimit) (chrome.Attachment, error) {
		decodes.Add(1)
		return origDecode(name, data, limit)
	}
	t.Cleanup(func() { decodeImageAttachment = origDecode })

	dir := t.TempDir()
	tiny := filepath.Join(dir, "tiny.png")
	if err := os.WriteFile(tiny, pngBytes(t, 4, 4), 0o600); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(dir, "corrupt.png")
	if err := os.WriteFile(corrupt, []byte("not a png"), 0o600); err != nil {
		t.Fatal(err)
	}
	big4M := filepath.Join(dir, "big.png")
	if err := os.WriteFile(big4M, paddedPNG(t, 4<<20), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("512 valid small images decode at most 128", func(t *testing.T) {
		decodes.Store(0)
		s, loop := attachSessionWithLoop(t)
		paths := make([]string, 512)
		for i := range paths {
			paths[i] = tiny
		}
		s.coord.attachImageFiles(s, paths)
		loop.await(t)
		loop.drain()
		if len(s.chatUI.Attachments) != maxDraftImages {
			t.Fatalf("admitted %d, want %d", len(s.chatUI.Attachments), maxDraftImages)
		}
		if got := decodes.Load(); got > maxDraftImages {
			t.Fatalf("decoded %d images for 512 drop, want <= %d", got, maxDraftImages)
		}
		if !strings.Contains(s.chatUI.AttachError, fmt.Sprint(maxDraftImages)) {
			t.Fatalf("missing count limit notice: %q", s.chatUI.AttachError)
		}
	})

	t.Run("already full decodes zero", func(t *testing.T) {
		decodes.Store(0)
		s, loop := attachSessionWithLoop(t)
		s.chatUI.Attachments = make([]chrome.Attachment, maxDraftImages)
		for i := range s.chatUI.Attachments {
			s.chatUI.Attachments[i] = chrome.Attachment{ID: uint64(i + 1), Data: []byte{1}}
		}
		s.coord.attachImageFiles(s, []string{tiny, tiny, tiny})
		loop.await(t)
		loop.drain()
		if got := decodes.Load(); got != 0 {
			t.Fatalf("full composer decoded %d images, want 0", got)
		}
		if len(s.chatUI.Attachments) != maxDraftImages || s.chatUI.AttachError == "" {
			t.Fatalf("len=%d err=%q", len(s.chatUI.Attachments), s.chatUI.AttachError)
		}
	})

	t.Run("one slot left skips corrupt first and stops after admitting one", func(t *testing.T) {
		decodes.Store(0)
		s, loop := attachSessionWithLoop(t)
		s.chatUI.Attachments = make([]chrome.Attachment, maxDraftImages-1)
		for i := range s.chatUI.Attachments {
			s.chatUI.Attachments[i] = chrome.Attachment{ID: uint64(i + 1), Data: []byte{1}}
		}
		s.coord.attachImageFiles(s, []string{corrupt, tiny, tiny, tiny})
		loop.await(t)
		loop.drain()
		if len(s.chatUI.Attachments) != maxDraftImages {
			t.Fatalf("len=%d, want %d", len(s.chatUI.Attachments), maxDraftImages)
		}
		if got := decodes.Load(); got != 1 {
			t.Fatalf("decoded %d images with 1 slot left, want 1", got)
		}
		if !strings.Contains(s.chatUI.AttachError, "corrupt.png") || !strings.Contains(s.chatUI.AttachError, fmt.Sprint(maxDraftImages)) {
			t.Fatalf("unexpected error: %q", s.chatUI.AttachError)
		}
	})

	t.Run("later small image fits after oversized second image", func(t *testing.T) {
		decodes.Store(0)
		s, loop := attachSessionWithLoop(t)
		s.coord.attachImageFiles(s, []string{big4M, big4M, tiny})
		loop.await(t)
		loop.drain()
		if len(s.chatUI.Attachments) != 2 || s.chatUI.Attachments[0].Name != "big.png" || s.chatUI.Attachments[1].Name != "tiny.png" {
			t.Fatalf("unexpected admitted attachments: %+v", s.chatUI.Attachments)
		}
		if got := decodes.Load(); got != 2 {
			t.Fatalf("decoded %d, want 2 (second 4MB refused before decode)", got)
		}
	})

	t.Run("concurrent drops and conversation switch", func(t *testing.T) {
		s, loop := attachSessionWithLoop(t)
		s.project = t.TempDir()
		s.swap.start = func(*chatSession) {}
		s.coord.attachImageFiles(s, []string{tiny, tiny})
		s.coord.attachImageFiles(s, []string{tiny})
		loop.await(t)
		loop.drain()
		if len(s.chatUI.Attachments) < 1 {
			t.Fatal("first concurrent drop did not attach")
		}
		// Wait for second batch if not already drained.
		if len(s.chatUI.Attachments) < 3 {
			loop.await(t)
			loop.drain()
		}
		if len(s.chatUI.Attachments) != 3 {
			t.Fatalf("concurrent drops admitted %d, want 3", len(s.chatUI.Attachments))
		}

		// Conversation switch retires an in-flight batch.
		s.coord.attachImageFiles(s, []string{tiny})
		loop.await(t)
		next := newChatSession("", s.project, nil, nil)
		s.chat = next
		s.swap.request(next)
		s.chatUI = chrome.ConversationState{}
		loop.drain()
		if len(s.chatUI.Attachments) != 0 {
			t.Fatalf("switched conversation received old batch: %d", len(s.chatUI.Attachments))
		}
	})
}

// TestAdoptAttachmentsBoundsAllocationAndPreservesSnapshot verifies P2:
// excess inputs do not inflate the result slice capacity beyond maxDraftImages,
// boundary counts (127, 128) and all-refused batches behave cleanly, and an
// in-flight submission snapshot of the previous slice is never overwritten.
func TestAdoptAttachmentsBoundsAllocationAndPreservesSnapshot(t *testing.T) {
	t.Run("4096 incoming caps result capacity at 128", func(t *testing.T) {
		s := &ProjectWindow{coord: &Coordinator{}}
		incoming := make([]chrome.Attachment, 4096)
		for i := range incoming {
			incoming[i] = chrome.Attachment{Name: fmt.Sprintf("%d.png", i), Data: []byte{1}}
		}
		errs := s.coord.adoptAttachments(s, incoming)
		if len(s.chatUI.Attachments) != maxDraftImages {
			t.Fatalf("len=%d, want %d", len(s.chatUI.Attachments), maxDraftImages)
		}
		if cap(s.chatUI.Attachments) > maxDraftImages {
			t.Fatalf("cap=%d, want <= %d", cap(s.chatUI.Attachments), maxDraftImages)
		}
		if len(errs) != 1 {
			t.Fatalf("expected 1 count refusal, got %v", errs)
		}
	})

	t.Run("existing 127 admits 1 and existing 128 admits 0", func(t *testing.T) {
		s := &ProjectWindow{coord: &Coordinator{}}
		s.chatUI.Attachments = make([]chrome.Attachment, maxDraftImages-1)
		for i := range s.chatUI.Attachments {
			s.chatUI.Attachments[i] = chrome.Attachment{ID: uint64(i + 1), Data: []byte{1}}
		}
		incoming := make([]chrome.Attachment, 50)
		for i := range incoming {
			incoming[i] = chrome.Attachment{Name: fmt.Sprintf("%d.png", i), Data: []byte{2}}
		}
		errs := s.coord.adoptAttachments(s, incoming)
		if len(s.chatUI.Attachments) != maxDraftImages || cap(s.chatUI.Attachments) > maxDraftImages || len(errs) != 1 {
			t.Fatalf("127->128: len=%d cap=%d errs=%v", len(s.chatUI.Attachments), cap(s.chatUI.Attachments), errs)
		}

		// Now at 128: must refuse immediately and keep exact slice untouched.
		beforePtr := &s.chatUI.Attachments[0]
		genBefore := s.draftEditGen
		errs = s.coord.adoptAttachments(s, incoming)
		if len(errs) != 1 || &s.chatUI.Attachments[0] != beforePtr || s.draftEditGen != genBefore {
			t.Fatalf("full adopt mutated state: errs=%v gen=%d", errs, s.draftEditGen)
		}
	})

	t.Run("all refused by size leaves existing attachments untouched", func(t *testing.T) {
		s := &ProjectWindow{coord: &Coordinator{}}
		existing := []chrome.Attachment{{ID: 1, Name: "a.png", Data: make([]byte, 5<<20)}}
		s.chatUI.Attachments = existing
		genBefore := s.draftEditGen
		errs := s.coord.adoptAttachments(s, []chrome.Attachment{{Name: "b.png", Data: make([]byte, 5<<20)}})
		if len(errs) != 1 || len(s.chatUI.Attachments) != 1 || &s.chatUI.Attachments[0] != &existing[0] || s.draftEditGen != genBefore {
			t.Fatalf("all-refused mutated attachments: errs=%v len=%d gen=%d", errs, len(s.chatUI.Attachments), s.draftEditGen)
		}
	})

	t.Run("preserves in-flight submission slice snapshot with spare capacity", func(t *testing.T) {
		s := &ProjectWindow{coord: &Coordinator{}}
		backing := make([]chrome.Attachment, 2, 10)
		backing[0] = chrome.Attachment{ID: 1, Name: "old0.png", Data: []byte{1}}
		backing[1] = chrome.Attachment{ID: 2, Name: "old1.png", Data: []byte{2}}
		snapshot := backing[:2]
		s.chatUI.Attachments = snapshot

		errs := s.coord.adoptAttachments(s, []chrome.Attachment{{Name: "new.png", Data: []byte{3}}})
		if len(errs) != 0 || len(s.chatUI.Attachments) != 3 {
			t.Fatalf("adopt failed: errs=%v len=%d", errs, len(s.chatUI.Attachments))
		}
		if backing[:3][2].Name != "" {
			t.Fatalf("in-flight backing array was mutated: %+v", backing[:3])
		}
	})
}
