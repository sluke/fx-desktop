package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/sessionstats"
	"fx-desktop/internal/testutil"
)

// TestDraftReopenPreservesNewerWindowEdit verifies that a slow flush from a
// closed window cannot overwrite edits made after the project was reopened.
func TestDraftReopenPreservesNewerWindowEdit(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	mk := func() *ProjectWindow {
		return &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{}, loop: func(func()) {}}
	}
	gate := make(chan struct{})
	old := mk()
	c.addSession(old)
	old.chatUI.Draft = "old"
	old.openDraft(false, gate)
	path := old.drafts.path
	closed := old.finishDraft()
	c.removeSession(old)

	next := mk()
	c.addSession(next)
	next.openDraft(true, nil)
	if next.drafts.path != path {
		close(gate)
		t.Fatal("fixture used different paths")
	}
	next.chatUI.Draft = "new"
	next.draftEdited()
	finished := next.finishDraft()
	c.removeSession(next)

	select {
	case <-finished:
	case <-time.After(150 * time.Millisecond):
	}
	close(gate)
	waitClosed(t, closed, "old writer stuck")
	waitClosed(t, finished, "new writer stuck")

	d, err := readDraft(path)
	if err != nil || d.Text != "new" {
		t.Fatalf("last edit lost: text=%q err=%v", d.Text, err)
	}
}

// TestDraftReopenLateOldWriteDoesNotResurrectClearedOrSentDraft verifies that
// clearing or sending a draft in a reopened window wins over a delayed flush
// from the previously closed window, and restore does not backfill stale text.
func TestDraftReopenLateOldWriteDoesNotResurrectClearedOrSentDraft(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	callbacks := make(chan func(), 4)
	mk := func() *ProjectWindow {
		return &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{}, loop: func(fn func()) { callbacks <- fn }}
	}

	gate := make(chan struct{})
	old := mk()
	c.addSession(old)
	old.chatUI.Draft = "stale old draft"
	old.openDraft(false, gate)
	path := old.drafts.path
	closed := old.finishDraft()
	c.removeSession(old)

	next := mk()
	c.addSession(next)
	next.openDraft(true, nil)
	// Simulate user typing and clearing (or sending) before old finishes.
	next.chatUI.Draft = "sent"
	next.draftEdited()
	next.chatUI.Draft = ""
	next.draftEdited()
	finished := next.finishDraft()
	c.removeSession(next)

	close(gate)
	waitClosed(t, closed, "old writer stuck")
	waitClosed(t, finished, "new writer stuck")

	for len(callbacks) > 0 {
		(<-callbacks)()
	}
	if next.chatUI.Draft != "" {
		t.Fatalf("late restore backfilled stale text %q", next.chatUI.Draft)
	}
	d, err := readDraft(path)
	if err != nil || d.Text != "" || len(d.Images) != 0 {
		t.Fatalf("cleared draft resurrected on disk: text=%q imgs=%d err=%v", d.Text, len(d.Images), err)
	}
}

// TestDraftReopenThreeTimesInSequence verifies strict ordering across three
// consecutive close/reopen cycles on the same project.
func TestDraftReopenThreeTimesInSequence(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	mk := func() *ProjectWindow {
		return &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{}, loop: func(func()) {}}
	}

	gate := make(chan struct{})
	w1 := mk()
	c.addSession(w1)
	w1.chatUI.Draft = "first"
	w1.openDraft(false, gate)
	path := w1.drafts.path
	d1 := w1.finishDraft()
	c.removeSession(w1)

	w2 := mk()
	c.addSession(w2)
	w2.openDraft(true, nil)
	w2.chatUI.Draft = "second"
	w2.draftEdited()
	d2 := w2.finishDraft()
	c.removeSession(w2)

	w3 := mk()
	c.addSession(w3)
	w3.openDraft(true, nil)
	w3.chatUI.Draft = "third"
	w3.draftEdited()
	d3 := w3.finishDraft()
	c.removeSession(w3)

	close(gate)
	waitClosed(t, d1, "w1 stuck")
	waitClosed(t, d2, "w2 stuck")
	waitClosed(t, d3, "w3 stuck")

	d, err := readDraft(path)
	if err != nil || d.Text != "third" {
		t.Fatalf("three-way reopen lost final edit: text=%q err=%v", d.Text, err)
	}
}

// TestDraftReopenUneditedRestoresClosedWindowDraft verifies that a reopened
// window without edits waits for the prior close flush and restores its draft.
func TestDraftReopenUneditedRestoresClosedWindowDraft(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	callbacks := make(chan func(), 4)
	mk := func() *ProjectWindow {
		return &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{}, loop: func(fn func()) { callbacks <- fn }}
	}

	gate := make(chan struct{})
	old := mk()
	old.chatUI.Draft = "carry forward"
	old.openDraft(false, gate)
	closed := old.finishDraft()

	next := mk()
	next.openDraft(true, nil)
	defer func() { <-next.finishDraft() }()

	close(gate)
	waitClosed(t, closed, "old writer stuck")

	select {
	case fn := <-callbacks:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("restore callback did not arrive")
	}
	if next.chatUI.Draft != "carry forward" {
		t.Fatalf("restored draft = %q, want carry forward", next.chatUI.Draft)
	}
}

// TestDraftOperationsOnDifferentProjectsAndProfilesDoNotBlock verifies that
// a blocked write on one project or fx profile never stalls another.
func TestDraftOperationsOnDifferentProjectsAndProfilesDoNotBlock(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	gate := make(chan struct{})

	blocked := &ProjectWindow{project: filepath.Join(root, "projA"), coord: c, chat: &chatSession{}, loop: func(func()) {}}
	blocked.chatUI.Draft = "blocked-a"
	blocked.openDraft(false, gate)
	dBlocked := blocked.finishDraft()

	// Different project under the same profile finishes immediately.
	otherProj := &ProjectWindow{project: filepath.Join(root, "projB"), coord: c, chat: &chatSession{}, loop: func(func()) {}}
	otherProj.chatUI.Draft = "proj-b"
	otherProj.openDraft(false, nil)
	pathB := otherProj.drafts.path
	dB := otherProj.finishDraft()
	waitClosed(t, dB, "different project was blocked by projA")
	if d, err := readDraft(pathB); err != nil || d.Text != "proj-b" {
		t.Fatalf("projB draft = %q err=%v", d.Text, err)
	}

	// Same project under a different FX_HOME profile also finishes immediately.
	t.Setenv("FX_HOME", filepath.Join(root, "other-profile"))
	otherProfile := &ProjectWindow{project: filepath.Join(root, "projA"), coord: c, chat: &chatSession{}, loop: func(func()) {}}
	otherProfile.chatUI.Draft = "other-profile"
	otherProfile.openDraft(false, nil)
	pathP := otherProfile.drafts.path
	dP := otherProfile.finishDraft()
	waitClosed(t, dP, "different profile was blocked by original profile")
	if d, err := readDraft(pathP); err != nil || d.Text != "other-profile" {
		t.Fatalf("other profile draft = %q err=%v", d.Text, err)
	}

	// Ensure the blocked writer is still waiting until gate closes.
	select {
	case <-dBlocked:
		t.Fatal("blocked writer completed before gate closed")
	default:
	}
	close(gate)
	waitClosed(t, dBlocked, "blocked writer did not finish after gate closed")
}

// TestDraftSwapMoveFailurePreservesFallback verifies that when moving a startup
// draft to its saved session fails, opening a blank new chat does not delete
// the unmoved fallback file, and subsequent edits back it up before writing.
func TestDraftSwapMoveFailurePreservesFallback(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	callbacks := make(chan func(), 8)
	s := &ProjectWindow{
		project: filepath.Join(root, "work"),
		coord:   c,
		chat:    &chatSession{sessionID: "saved"},
		loop:    func(fn func()) { callbacks <- fn },
	}
	img1 := pngBytes(t, 2, 2)
	img2 := pngBytes(t, 3, 2)
	s.chatUI.Draft = "keep on transfer error"
	s.chatUI.Attachments = []chrome.Attachment{
		{ID: 1, Name: "first.png", MimeType: "image/png", Data: img1},
		{ID: 2, Name: "second.png", MimeType: "image/png", Data: img2},
	}
	s.openDraft(false, nil)
	slot := s.drafts
	target := draftPath(slot.dir, slot.profile, slot.project, "saved")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}

	done := s.swapDraft()
	<-done
	handoff, ok := c.draftHandoffFor(done)
	if !ok || handoff.ok || handoff.recoveryPath != slot.path || handoff.err == nil {
		t.Fatalf("unexpected handoff after rename failure: %+v ok=%t", handoff, ok)
	}

	// Simulate replaceConversationKept opening a blank new chat.
	s.chat = &chatSession{}
	s.chatUI = chrome.ConversationState{}
	s.openDraft(false, done)
	<-s.finishDraft()

	// Drain UI notifications and verify the user was informed.
	for len(callbacks) > 0 {
		(<-callbacks)()
	}
	if !strings.Contains(s.chatUI.AttachError, "Could not move") {
		t.Fatalf("expected user-visible move failure notice, got %q", s.chatUI.AttachError)
	}

	// Fallback file at slot.path must still contain the exact text and images.
	after, err := readDraft(slot.path)
	if err != nil || after.Text != "keep on transfer error" {
		t.Fatalf("fallback lost after blank init: text=%q err=%v", after.Text, err)
	}
	if len(after.Images) != 2 || after.Images[0].Name != "first.png" || after.Images[1].Name != "second.png" ||
		!bytes.Equal(after.Images[0].Data, img1) || !bytes.Equal(after.Images[1].Data, img2) {
		t.Fatalf("fallback attachments corrupted: %+v", after.Images)
	}

	// Now simulate a subsequent edit in a new chat on the same startup slot:
	// the protected fallback must be copied to a recovery backup before the
	// new edit is written to slot.path.
	s.chat = &chatSession{}
	s.chatUI = chrome.ConversationState{}
	s.openDraft(false, nil)
	s.chatUI.Draft = "brand new chat draft"
	s.draftEdited()
	<-s.finishDraft()

	live, err := readDraft(slot.path)
	if err != nil || live.Text != "brand new chat draft" {
		t.Fatalf("new chat draft not persisted: text=%q err=%v", live.Text, err)
	}
	updated, ok := c.lastDraftHandoff(slot.path)
	if !ok || updated.recoveryPath == "" || updated.recoveryPath == slot.path {
		// Recovery path is updated on the original failed handoff record.
		updated, ok = c.draftHandoffFor(done)
	}
	if !ok || updated.recoveryPath == "" || updated.recoveryPath == slot.path {
		t.Fatalf("expected backup recoveryPath after subsequent edit, got %+v", updated)
	}
	backup, err := readDraft(updated.recoveryPath)
	if err != nil || backup.Text != "keep on transfer error" || len(backup.Images) != 2 ||
		backup.Images[0].Name != "first.png" || backup.Images[1].Name != "second.png" ||
		!bytes.Equal(backup.Images[0].Data, img1) || !bytes.Equal(backup.Images[1].Data, img2) {
		t.Fatalf("recovery backup corrupted: %+v err=%v", backup, err)
	}
}

// TestDraftSwapSaveFailureDoesNotMoveStaleFile verifies that when persisting
// the latest snapshot fails, a stale file at the source path is never moved to
// the target and the latest snapshot is saved to a recovery copy instead.
func TestDraftSwapSaveFailureDoesNotMoveStaleFile(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	s := &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{sessionID: "saved"}}
	s.openDraft(false, nil)
	slot := s.drafts
	target := draftPath(slot.dir, slot.profile, slot.project, "saved")

	// Occupy slot.path with a directory so writeDraft(slot.path, ...) fails.
	if err := os.MkdirAll(slot.path, 0o700); err != nil {
		t.Fatal(err)
	}
	img := pngBytes(t, 2, 2)
	s.chatUI.Draft = "latest unsaved text"
	s.chatUI.Attachments = []chrome.Attachment{{ID: 1, Name: "shot.png", MimeType: "image/png", Data: img}}

	done := s.swapDraft()
	<-done

	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target path should not have received a stale move: %v", err)
	}
	handoff, ok := c.draftHandoffFor(done)
	if !ok || handoff.ok || handoff.recoveryPath == "" {
		t.Fatalf("expected failed handoff with recoveryPath, got %+v ok=%t", handoff, ok)
	}
	recovered, err := readDraft(handoff.recoveryPath)
	if err != nil || recovered.Text != "latest unsaved text" || len(recovered.Images) != 1 ||
		recovered.Images[0].Name != "shot.png" || !bytes.Equal(recovered.Images[0].Data, img) {
		t.Fatalf("recovery draft mismatch: %+v err=%v", recovered, err)
	}
}

// TestDraftSwapRapidSwitchAndQuitPreservesUnmovedDraft verifies that rapid
// conversation switches followed immediately by quit do not delete a fallback
// draft whose rename failed.
func TestDraftSwapRapidSwitchAndQuitPreservesUnmovedDraft(t *testing.T) {
	newClosableChat := func(sessionID string) *chatSession {
		return &chatSession{
			sessionID:   sessionID,
			cancel:      func() {},
			closedDone:  make(chan struct{}),
			processDone: make(chan struct{}),
		}
	}
	root := testutil.IsolateHome(t)
	c := &Coordinator{
		stats:      sessionstats.New(filepath.Join(root, "stats.json")),
		quitBudget: 3 * time.Second,
	}
	s := &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: newClosableChat("saved")}
	c.addSession(s)
	img := pngBytes(t, 2, 3)
	s.chatUI.Draft = "rapid switch draft"
	s.chatUI.Attachments = []chrome.Attachment{{ID: 1, Name: "a.png", MimeType: "image/png", Data: img}}
	s.openDraft(false, nil)
	slot := s.drafts
	target := draftPath(slot.dir, slot.profile, slot.project, "saved")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}

	// Switch 1: fails rename, leaves fallback at slot.path.
	d1 := s.swapDraft()
	// Switch 2 immediately without waiting for d1.
	s.chat = newClosableChat("")
	s.chatUI = chrome.ConversationState{}
	s.openDraft(false, d1)
	d2 := s.swapDraft()
	// Switch 3 immediately without waiting for d2.
	s.chat = newClosableChat("")
	s.chatUI = chrome.ConversationState{}
	s.openDraft(false, d2)

	// Quit immediately; coordinator must wait for all chained draft ops.
	quitDone := make(chan struct{})
	c.beginQuit(nil, func() { close(quitDone) })
	waitClosed(t, quitDone, "quit did not finish")

	got, err := readDraft(slot.path)
	if err != nil || got.Text != "rapid switch draft" || len(got.Images) != 1 ||
		got.Images[0].Name != "a.png" || !bytes.Equal(got.Images[0].Data, img) {
		t.Fatalf("draft lost during rapid switch + quit: %+v err=%v", got, err)
	}
}

// TestDraftSwapSuccessLeavesNoStaleStartupDraft verifies that a normal move
// transfers the draft cleanly to the saved session slot and leaves no startup
// file behind.
func TestDraftSwapSuccessLeavesNoStaleStartupDraft(t *testing.T) {
	root := testutil.IsolateHome(t)
	c := &Coordinator{}
	s := &ProjectWindow{project: filepath.Join(root, "work"), coord: c, chat: &chatSession{sessionID: "saved"}}
	s.chatUI.Draft = "moved cleanly"
	s.openDraft(false, nil)
	src := s.drafts.path
	dst := draftPath(s.drafts.dir, s.drafts.profile, s.drafts.project, "saved")

	done := s.swapDraft()
	<-done

	handoff, ok := c.draftHandoffFor(done)
	if !ok || !handoff.ok || handoff.recoveryPath != "" {
		t.Fatalf("unexpected handoff on success: %+v ok=%t", handoff, ok)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("stale startup draft remained after move: %v", err)
	}
	got, err := readDraft(dst)
	if err != nil || got.Text != "moved cleanly" {
		t.Fatalf("moved draft missing at target: %+v err=%v", got, err)
	}
}
