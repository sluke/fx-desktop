package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/configdir"
	"fx-desktop/internal/conversation"
	"fx-desktop/internal/fxhome"
	"fx-desktop/internal/testutil"
)

// The startup draft was read from disk and its restore callback queued, but
// the user switched to a new chat before the callback ran, so nobody ever
// saw the text. The blank new chat must not delete the only copy.
func TestUnseenDraftSurvivesNewChatBeforeRestore(t *testing.T) {
	for _, sid := range []string{"", "saved"} {
		t.Run("session-"+sid, func(t *testing.T) {
			s, apply, path := lateRestoreWindow(t)
			s.chat.sessionID = sid
			prev := s.swapDraft()
			s.chat = &chatSession{}
			s.chatUI = chrome.ConversationState{}
			s.draftEditGen++
			s.draftSeen = ""
			s.openDraft(false, prev)
			apply()
			if s.chatUI.Draft != "" {
				t.Fatal("late callback populated a different session")
			}
			<-s.finishDraft()
			files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				d, e := readDraft(f)
				if e == nil && d.Text == "old text" {
					return
				}
			}
			t.Errorf("new chat before restore lost unseen text; remaining files=%d", len(files))
		})
	}
}

// Same unseen draft, but the switch happens before the restore has even
// read the file (the read is gated): the handoff must still account for the
// persisted content instead of letting the blank new chat delete it.
func TestUnseenDraftBeforeReadSurvivesNewChat(t *testing.T) {
	root := testutil.IsolateHome(t)
	dir, err := configdir.Root()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := fxhome.Root()
	if err != nil {
		t.Fatal(err)
	}
	callbacks := make(chan func(), 4)
	s := &ProjectWindow{coord: &Coordinator{}, project: filepath.Join(root, "work"), chat: &chatSession{}, loop: func(f func()) { callbacks <- f }}
	path := draftPath(dir, profile, s.project, "")
	if err := writeDraft(path, composerDraft{Text: "old text"}); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	s.openDraft(true, gate)
	prev := s.swapDraft()
	s.chat = &chatSession{}
	s.chatUI = chrome.ConversationState{}
	s.draftEditGen++
	s.draftSeen = ""
	s.openDraft(false, prev)
	close(gate)
	<-s.finishDraft()
	for len(callbacks) > 0 {
		(<-callbacks)()
	}
	if s.chatUI.Draft != "" {
		t.Fatal("late callback populated a different session")
	}
	found := false
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json"))
	for _, f := range files {
		if d, e := readDraft(f); e == nil && d.Text == "old text" {
			found = true
		}
	}
	if !found {
		t.Errorf("unseen draft lost when switching before the read; files=%v", files)
	}
}

// An immediate edit in the new chat supersedes the startup slot's content,
// but the unseen original must survive as a recovery copy, not vanish.
func TestUnseenDraftImmediateEditPreservesOriginal(t *testing.T) {
	s, apply, path := lateRestoreWindow(t)
	prev := s.swapDraft()
	s.chat = &chatSession{}
	s.chatUI = chrome.ConversationState{}
	s.draftEditGen++
	s.draftSeen = ""
	s.openDraft(false, prev)
	s.chatUI.Draft = "new edit"
	s.draftEdited()
	apply()
	if s.chatUI.Draft != "new edit" {
		t.Fatal("late callback overwrote the new edit")
	}
	<-s.finishDraft()
	live, err := readDraft(path)
	if err != nil || live.Text != "new edit" {
		t.Fatalf("new edit not persisted at startup slot: %q err=%v", live.Text, err)
	}
	found := false
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json"))
	for _, f := range files {
		if d, e := readDraft(f); e == nil && d.Text == "old text" {
			found = true
		}
	}
	if !found {
		t.Errorf("unseen original lost on immediate edit; files=%v", files)
	}
}

// Closing the window before the restore callback runs keeps the draft; the
// next window for the project restores it normally.
func TestUnseenDraftSurvivesCloseAndReopen(t *testing.T) {
	s, apply, path := lateRestoreWindow(t)
	<-s.finishDraft()
	apply()
	if s.chatUI.Draft != "" {
		t.Fatal("closed window's late callback populated the composer")
	}
	callbacks := make(chan func(), 4)
	next := &ProjectWindow{coord: s.coord, project: s.project, chat: &chatSession{}, loop: func(f func()) { callbacks <- f }}
	next.openDraft(true, nil)
	defer func() { <-next.finishDraft() }()
	select {
	case fn := <-callbacks:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("reopened window never queued its restore")
	}
	if next.chatUI.Draft != "old text" || path == "" {
		t.Fatalf("reopened draft=%q", next.chatUI.Draft)
	}
}

// A draft the user actually saw and then cleared must not come back: no
// backup of the seen text may be left behind by the clear.
func TestSeenDraftClearDoesNotResurrect(t *testing.T) {
	s, apply, path := lateRestoreWindow(t)
	apply()
	if s.chatUI.Draft != "old text" {
		t.Fatalf("restore not applied: %q", s.chatUI.Draft)
	}
	s.chatUI.Draft = ""
	s.draftEdited()
	<-s.finishDraft()
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json"))
	for _, f := range files {
		if d, e := readDraft(f); e == nil && d.Text == "old text" {
			t.Fatalf("cleared seen draft resurrected in %s", f)
		}
	}
	if d, e := readDraft(path); e != nil || d.Text != "" {
		t.Fatalf("startup slot not cleared: %q err=%v", d.Text, e)
	}
}

// A restored image draft appears from its header alone — text and chip
// bytes immediately, preview filled in the background.
func TestRestoredDraftImagePreviewFillsInBackground(t *testing.T) {
	root := testutil.IsolateHome(t)
	dir, err := configdir.Root()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := fxhome.Root()
	if err != nil {
		t.Fatal(err)
	}
	callbacks := make(chan func(), 8)
	s := &ProjectWindow{coord: &Coordinator{}, project: filepath.Join(root, "work"), chat: &chatSession{}, loop: func(f func()) { callbacks <- f }}
	path := draftPath(dir, profile, s.project, "")
	png := pngBytes(t, 8, 8)
	if err := writeDraft(path, composerDraft{
		Text:   "with image",
		Images: []promptImage{{Name: "a.png", MimeType: "image/png", Data: png}},
	}); err != nil {
		t.Fatal(err)
	}
	s.openDraft(true, nil)
	defer func() { <-s.finishDraft() }()

	nextCallback := func() {
		t.Helper()
		select {
		case fn := <-callbacks:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("missing restore callback")
		}
	}
	nextCallback() // the apply: header-only, no preview yet
	if s.chatUI.Draft != "with image" || len(s.chatUI.Attachments) != 1 {
		t.Fatalf("applied draft=%q attachments=%d", s.chatUI.Draft, len(s.chatUI.Attachments))
	}
	if !bytes.Equal(s.chatUI.Attachments[0].Data, png) {
		t.Fatal("restored image bytes changed")
	}
	if s.chatUI.Attachments[0].Preview != nil {
		t.Fatal("preview was decoded on the restore path")
	}
	if s.chatUI.Attachments[0].MimeType != "image/png" || s.chatUI.Attachments[0].Width != 8 {
		t.Fatalf("header fields: %+v", s.chatUI.Attachments[0])
	}
	// The background fill publishes the preview through the same loop.
	for s.chatUI.Attachments[0].Preview == nil {
		nextCallback()
	}
}

// An image whose header is fine but whose pixels are truncated restores
// its text, then the background decode drops just that image with a notice.
func TestRestoredCorruptPixelImageDroppedInBackground(t *testing.T) {
	root := testutil.IsolateHome(t)
	dir, err := configdir.Root()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := fxhome.Root()
	if err != nil {
		t.Fatal(err)
	}
	callbacks := make(chan func(), 8)
	s := &ProjectWindow{coord: &Coordinator{}, project: filepath.Join(root, "work"), chat: &chatSession{}, loop: func(f func()) { callbacks <- f }}
	path := draftPath(dir, profile, s.project, "")
	truncated := pngBytes(t, 8, 8)[:40] // signature + IHDR + partial IDAT header
	if _, err := chrome.InspectImage("a.png", truncated, chrome.DefaultImageLimit); err != nil {
		t.Fatalf("fixture header must pass: %v", err)
	}
	if err := writeDraft(path, composerDraft{
		Text:   "keep me",
		Images: []promptImage{{Name: "a.png", MimeType: "image/png", Data: truncated}},
	}); err != nil {
		t.Fatal(err)
	}
	s.openDraft(true, nil)
	defer func() { <-s.finishDraft() }()

	runNext := func() {
		t.Helper()
		select {
		case fn := <-callbacks:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("missing restore callback")
		}
	}
	runNext() // apply
	if s.chatUI.Draft != "keep me" || len(s.chatUI.Attachments) != 1 {
		t.Fatalf("applied draft=%q attachments=%d", s.chatUI.Draft, len(s.chatUI.Attachments))
	}
	for len(s.chatUI.Attachments) != 0 {
		runNext() // background decode failure removal
	}
	if s.chatUI.Draft != "keep me" {
		t.Fatalf("text lost with the bad image: %q", s.chatUI.Draft)
	}
	if !strings.Contains(s.chatUI.AttachError, "Could not restore draft image") {
		t.Fatalf("notice=%q", s.chatUI.AttachError)
	}
}

// A debounced flush whose snapshot is already durable skips the rewrite;
// the final flush on close always writes. The external overwrite between
// flushes makes the skip observable.
func TestDraftUnchangedFlushSkipsRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "draft.json")
	s := &ProjectWindow{coord: &Coordinator{}, chat: &chatSession{}, drafts: &draftSlot{path: path}}
	s.chatUI.Draft = "v1"
	s.draftEdited()
	s.drafts.flush()
	if d, err := readDraft(path); err != nil || d.Text != "v1" {
		t.Fatalf("first flush: %q err=%v", d.Text, err)
	}
	if err := writeDraft(path, composerDraft{Text: "external"}); err != nil {
		t.Fatal(err)
	}
	s.draftEdited() // same "v1" snapshot, re-marked dirty
	s.drafts.flush()
	if d, err := readDraft(path); err != nil || d.Text != "external" {
		t.Fatalf("unchanged flush rewrote the file: %q err=%v", d.Text, err)
	}
	s.draftEdited() // a still-pending snapshot at close is written by the final flush
	<-s.finishDraft()
	if d, err := readDraft(path); err != nil || d.Text != "v1" {
		t.Fatalf("final flush: %q err=%v", d.Text, err)
	}
}

// Both the primary draft write and the recovery write fail (read-only
// directory) while an older draft sits at the destination. The handoff must
// not claim the stale file holds the latest draft.
func TestDoubleWriteFailureDoesNotClaimStaleDraftAsLatest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "draft.json")
	if err := writeDraft(path, composerDraft{Text: "old"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if f, e := os.CreateTemp(dir, "probe"); e == nil {
		f.Close()
		t.Skip("requires an unprivileged user and a read-only directory")
	}
	s := &ProjectWindow{coord: &Coordinator{}, drafts: &draftSlot{path: path}}
	s.chatUI.Draft = "latest"
	s.draftEdited()
	done := s.finishDraft()
	<-done
	h, ok := s.coord.draftHandoffFor(done)
	if !ok || h.ok || h.err == nil {
		t.Fatalf("expected failed final save, got %+v", h)
	}
	if h.recoveryPath != "" {
		got, e := readDraft(h.recoveryPath)
		if e != nil || got.Text != "latest" {
			t.Errorf("reported recovery contains %q, err=%v, notice=%q", got.Text, e, draftFailureMessage(h))
		}
	}
	if msg := draftFailureMessage(h); strings.Contains(msg, "nothing was lost") {
		t.Errorf("failure message claims nothing was lost: %q", msg)
	}
	// Once the directory is writable again, the retained latest draft must
	// be preserved (as a recovery copy) before a newer edit overwrites it.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s2 := &ProjectWindow{coord: s.coord, drafts: &draftSlot{path: path, coord: s.coord}}
	s2.chatUI.Draft = "newer"
	s2.draftEdited()
	<-s2.finishDraft()
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	foundLatest := false
	for _, f := range files {
		if d, e := readDraft(f); e == nil && d.Text == "latest" {
			foundLatest = true
		}
	}
	if !foundLatest {
		t.Errorf("retry after writable directory lost the failed latest draft; files=%v", files)
	}
}

// A resumed interrupted turn that ends in failure or refusal must show why,
// without creating a retryable failed prompt or draining the paused queue.
func TestRecoveryContinuationReportsStopReason(t *testing.T) {
	for _, reason := range []string{"failed", "refusal", "cancelled", "end_turn"} {
		t.Run(reason, func(t *testing.T) {
			h := newPipeHarness(t, false)
			h.chat.ready = false
			h.chat.resume = "s"
			h.chat.adoptPaused([]queuedPrompt{{text: "do not send"}})
			done := make(chan struct{})
			go func() { defer close(done); h.chat.continueLoadedTurn(h.chat.client, "s") }()
			p := h.read("session/prompt")
			if !strings.Contains(string(p.Params), "continueRecovery") {
				t.Fatal("missing continuation")
			}
			h.reply(p, reason)
			waitClosed(t, done, "stuck continuation")
			st := h.chat.snapshot()
			if st.Busy || st.PausedQueued != 1 || st.Queued != 0 || st.failed != nil {
				t.Fatalf("bad recovery state: %+v", st)
			}
			if reason == "end_turn" && st.Problem != "" || reason != "end_turn" && !strings.Contains(st.Problem, reason) {
				t.Errorf("recovery stopReason=%q problem=%q", reason, st.Problem)
			}
		})
	}

	t.Run("rpc error", func(t *testing.T) {
		h := newPipeHarness(t, false)
		h.chat.ready = false
		h.chat.resume = "s"
		done := make(chan struct{})
		go func() { defer close(done); h.chat.continueLoadedTurn(h.chat.client, "s") }()
		p := h.read("session/prompt")
		h.write(map[string]any{"jsonrpc": "2.0", "id": p.ID, "error": map[string]any{"code": -32000, "message": "boom"}})
		waitClosed(t, done, "stuck continuation")
		st := h.chat.snapshot()
		if st.Busy || !strings.Contains(st.Problem, "boom") {
			t.Fatalf("rpc error not reported: %+v", st)
		}
	})
}

// A choice whose value carries surrounding spaces must be submitted exactly
// as offered, never trimmed into a different option.
func TestChoicePreservesExactValue(t *testing.T) {
	for name, spec := range map[string]string{
		"enum":   `"enum":["red"," red "]`,
		"oneOf":  `"oneOf":[{"const":"red"},{"const":" red "}]`,
		"single": `"enum":[" red "]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, r := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string",` + spec + `}}}`))
			if r == nil {
				return // Refusing a schema that cannot be represented is safe.
			}
			choice := r.Questions[0].Choices[len(r.Questions[0].Choices)-1]
			if choice != " red " {
				t.Fatalf("choice changed before rendering %q", choice)
			}
			result, extra, ok := formResult(r.Questions, map[string]string{"q": choice})
			if !ok || result["content"].(map[string]string)["q"] != choice || extra != "" {
				t.Errorf("selected %q got %#v accepted=%t extra=%q", choice, result, ok, extra)
			}
		})
	}
}

// The Other mode the user picked is intent: a supplement that happens to
// equal another option still goes out as Other plus the supplement, and an
// all-whitespace choice is a real selectable value.
func TestFormOtherModeAndWhitespaceChoice(t *testing.T) {
	_, r := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":["red","Other"]}}}`))
	if r == nil {
		t.Fatal("Other schema refused")
	}
	out, extra, ok := formResultMode(r.Questions, map[string]conversation.FormAnswer{
		"q": {Text: "red", Custom: true},
	})
	if !ok || out["content"].(map[string]string)["q"] != "Other" || !strings.Contains(extra, "red") {
		t.Fatalf("Other supplement equal to a choice: out=%v extra=%q ok=%t", out, extra, ok)
	}
	// The same text as a plain choice answer is the choice itself.
	out, extra, ok = formResultMode(r.Questions, map[string]conversation.FormAnswer{
		"q": {Text: "red"},
	})
	if !ok || extra != "" || out["content"].(map[string]string)["q"] != "red" {
		t.Fatalf("plain choice: out=%v extra=%q ok=%t", out, extra, ok)
	}
	// Blank typed text is no answer, whichever mode produced it.
	if _, _, ok := formResultMode(r.Questions, map[string]conversation.FormAnswer{
		"q": {Text: "  ", Custom: true},
	}); ok {
		t.Fatal("blank Other supplement accepted")
	}
	_, ws := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":[" ","x"]}}}`))
	if ws == nil {
		t.Fatal("whitespace-choice schema refused")
	}
	out, _, ok = formResult(ws.Questions, map[string]string{"q": " "})
	if !ok || out["content"].(map[string]string)["q"] != " " {
		t.Fatalf("whitespace choice: out=%v ok=%t", out, ok)
	}
}

// The pending-image budget must stay held while a finished batch waits for
// the app loop to adopt it; a second full reservation waits or refuses.
func TestPendingImageBudgetHeldUntilAdopted(t *testing.T) {
	for _, paste := range []bool{false, true} {
		t.Run(fmt.Sprintf("paste=%t", paste), func(t *testing.T) {
			s, loop := attachSessionWithLoop(t)
			data := paddedPNG(t, 64<<10)
			s.imagePending.max = len(data)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			batch := &imageBatch{ctx: ctx, cancel: cancel}
			if paste {
				release, ok := s.imagePending.tryReserve(len(data))
				if !ok {
					t.Fatal("initial reserve failed")
				}
				batch.pasted, batch.pastedName, batch.pending = data, "a.png", release
			} else {
				path := filepath.Join(t.TempDir(), "a.png")
				if e := os.WriteFile(path, data, 0600); e != nil {
					t.Fatal(e)
				}
				batch.paths = []string{path}
			}
			s.images = append(s.images, batch)
			s.coord.readImageBatch(s, batch)
			if !loop.pending() {
				t.Fatal("missing callback")
			}
			held := s.imagePending.state()
			if release, ok := s.imagePending.tryReserve(len(data)); ok {
				release()
				t.Errorf("held before callback=%d, second full reservation succeeded", held)
			}
			loop.drain()
			if len(s.chatUI.Attachments) != 1 || !bytes.Equal(data, s.chatUI.Attachments[0].Data) || s.imagePending.state() != 0 {
				t.Fatal("adoption or release failed")
			}
		})
	}
}

// A batch cancelled before it publishes releases its reservation in the
// worker; a batch retired after publishing releases via retire even though
// its queued callback will discard the result.
func TestImageBatchReservationSettlesOnCancelAndRetire(t *testing.T) {
	t.Run("cancel before publish", func(t *testing.T) {
		s, loop := attachSessionWithLoop(t)
		data := paddedPNG(t, 64<<10)
		s.imagePending.max = len(data)
		release, ok := s.imagePending.tryReserve(len(data))
		if !ok {
			t.Fatal("reserve failed")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		batch := &imageBatch{ctx: ctx, cancel: func() {}, pasted: data, pastedName: "a.png", pending: release}
		s.images = append(s.images, batch)
		s.coord.readImageBatch(s, batch)
		if loop.pending() {
			t.Fatal("cancelled batch published")
		}
		if state := s.imagePending.state(); state != 0 {
			t.Fatalf("reservation leaked on cancel: %d", state)
		}
		loop.drain()
		if len(s.chatUI.Attachments) != 0 {
			t.Fatal("cancelled batch attached")
		}
	})

	t.Run("retire after publish", func(t *testing.T) {
		s, loop := attachSessionWithLoop(t)
		data := paddedPNG(t, 64<<10)
		s.imagePending.max = len(data)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		batch := &imageBatch{ctx: ctx, cancel: cancel}
		path := filepath.Join(t.TempDir(), "a.png")
		if e := os.WriteFile(path, data, 0600); e != nil {
			t.Fatal(e)
		}
		batch.paths = []string{path}
		s.images = append(s.images, batch)
		s.coord.readImageBatch(s, batch)
		if !loop.pending() || s.imagePending.state() == 0 {
			t.Fatal("batch did not publish holding its reservation")
		}
		s.retireImageBatches()
		if state := s.imagePending.state(); state != 0 {
			t.Fatalf("retired handed-off batch did not settle: %d", state)
		}
		loop.drain()
		if len(s.chatUI.Attachments) != 0 || s.imagePending.state() != 0 {
			t.Fatal("retired batch attached or leaked")
		}
	})
}

// Removing the last adopted paste must not leave the batch slice's backing
// array referencing the pasted bytes.
func TestRemovedPasteDoesNotRetainBytes(t *testing.T) {
	s, loop := attachSessionWithLoop(t)
	if !s.coord.admitPastedImage(s, s.swap.generation(), paddedPNG(t, 1<<20)) {
		t.Fatal("paste refused")
	}
	loop.await(t)
	loop.drain()
	if len(s.chatUI.Attachments) != 1 {
		t.Fatal("paste missing")
	}
	s.coord.removeAttachment(s, s.chatUI.Attachments[0].ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.images) != 0 || len(s.chatUI.Attachments) != 0 {
		t.Fatal("not cleared")
	}
	for _, stale := range s.images[:cap(s.images)] {
		if stale != nil && len(stale.pasted) > 0 {
			t.Errorf("empty batch list still retains %d pasted bytes", len(stale.pasted))
		}
	}
}

// Sized image reads: one exact allocation for a stable file, refusal when
// the file changes length under the read, and the usual limit checks.
func TestReadImageFileSized(t *testing.T) {
	t.Run("empty exact and over limit", func(t *testing.T) {
		dir := t.TempDir()
		empty := filepath.Join(dir, "empty.png")
		if e := os.WriteFile(empty, nil, 0600); e != nil {
			t.Fatal(e)
		}
		got, err := readImageFile(context.Background(), empty, 16)
		if err != nil || len(got.data) != 0 {
			t.Fatalf("empty: %v %d bytes", err, len(got.data))
		}
		exact := filepath.Join(dir, "exact.png")
		payload := bytes.Repeat([]byte{7}, 16)
		if e := os.WriteFile(exact, payload, 0600); e != nil {
			t.Fatal(e)
		}
		got, err = readImageFile(context.Background(), exact, 16)
		if err != nil || !bytes.Equal(got.data, payload) {
			t.Fatalf("exact limit: %v", err)
		}
		if _, err := readImageFile(context.Background(), exact, 15); err == nil {
			t.Fatal("over-limit file accepted")
		}
	})

	t.Run("changed length refused", func(t *testing.T) {
		if _, err := readSized(bytes.NewReader([]byte("abc")), 5, 16); !errors.Is(err, errImageChanged) {
			t.Fatalf("shrink: %v", err)
		}
		if _, err := readSized(bytes.NewReader([]byte("abcdef")), 3, 16); !errors.Is(err, errImageChanged) {
			t.Fatalf("grow: %v", err)
		}
		got, err := readSized(bytes.NewReader([]byte("abc")), 3, 16)
		if err != nil || string(got) != "abc" {
			t.Fatalf("exact: %v %q", err, got)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		path := filepath.Join(t.TempDir(), "a.png")
		if e := os.WriteFile(path, []byte("x"), 0600); e != nil {
			t.Fatal(e)
		}
		if _, err := readImageFile(ctx, path, 16); err == nil {
			t.Fatal("cancelled read accepted")
		}
	})
}
