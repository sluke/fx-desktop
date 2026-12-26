package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/configdir"
	"fx-desktop/internal/fxhome"
)

// A startup draft belongs to its project and fx profile. Explicit resumes
// have separate slots. Never persist expanded @files, credentials or previews.
type composerDraft struct {
	Text   string
	Images []promptImage
}

// maxDraftImages bounds one draft's images. It is the one limit shared by
// admission (attach), writing and reading back, so an accepted draft always
// restores whole. The bound is this app's own restore limit, not an fx one.
const maxDraftImages = 128

// draftReadLimit bounds a draft file on disk.
const draftReadLimit = 8 * chrome.MaxPromptBytes

// errDraftTooManyImages marks a saved draft over maxDraftImages (written by
// an older build). Its file is left unchanged rather than silently losing
// images to a truncated restore.
var errDraftTooManyImages = errors.New("invalid draft data")

// draftHandoff records the outcome of finishing or moving a draft slot. When
// ok is false, recoveryPath names where the unmoved or backed-up draft lives.
type draftHandoff struct {
	ok           bool
	sourcePath   string
	targetPath   string
	recoveryPath string
	err          error
	// backupErr is the failure of the recovery-copy write attempted after
	// the primary save failed. It is recorded separately so the user-facing
	// message never claims a copy exists when both writes failed.
	backupErr error
	// latest is the newest snapshot a failed save could not persist. It is
	// retained (in memory, on the coordinator) so a later write to the same
	// path can preserve it before overwriting the stale file.
	latest      composerDraft
	hasLatest   bool
	latestSaved bool
	// unmoved marks a lost rename to targetPath: the latest draft is intact
	// at sourcePath because the save to sourcePath itself succeeded.
	unmoved bool
	// staleSource marks that sourcePath still holds an older version only:
	// present, but verified not to contain latest.
	staleSource bool
	// protectSource asks the coordinator to guard sourcePath: its file holds
	// content the current window has not shown (an unseen restored draft, or
	// the only copy left after a double write failure), so a blank new chat
	// must not delete it and an explicit edit must back it up first.
	protectSource bool
}

type draftSlot struct {
	dir, profile, project string
	path                  string
	coord                 *Coordinator
	notify                func(string)
	timer                 *time.Timer
	dirty                 bool
	blankInit             bool
	latest                composerDraft
	// restoreDone (restore slots only) closes once the restore goroutine has
	// read the file, captured any unseen snapshot and queued its callback.
	// A finish of this slot waits for it, so the handoff always knows the
	// persisted content even when the user switches chats before the
	// callback runs. restorePending and unseen are guarded by mu: unseen is
	// the snapshot read from disk that the composer has not confirmed
	// showing yet (not applied, not superseded by an edit flush).
	restoreDone    chan struct{}
	restorePending bool
	unseen         composerDraft
	unseenSet      bool
	// abandoned closes when this slot is finished. The background preview
	// filler for a header-only restore stops on it instead of decoding
	// thumbnails for a composer that has moved on.
	abandoned chan struct{}
	// lastSaved is the last snapshot this slot durably wrote to its path.
	// A non-final flush whose snapshot equals it skips the re-encode and
	// rewrite; a final flush of a still-pending snapshot always writes.
	lastSaved    composerDraft
	lastSavedSet bool
	mu           sync.Mutex
	ioMu         sync.Mutex
	closed       bool
	previous     <-chan struct{}
	deps         []<-chan struct{}
}

func draftPath(dir, profile, project, resume string) string {
	return filepath.Join(dir, "drafts", fmt.Sprintf("%x.json", sha256.Sum256([]byte(profile+"\x00"+project+"\x00"+resume))))
}
func marshalDraft(d composerDraft) ([]byte, error) {
	if d.Text == "" && len(d.Images) == 0 {
		return nil, nil
	}
	if len(d.Images) > maxDraftImages {
		return nil, fmt.Errorf("%w: %d images, at most %d can be saved", errDraftTooManyImages, len(d.Images), maxDraftImages)
	}
	return json.Marshal(d)
}

func writeDraftData(path string, data []byte) error {
	if data == nil {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			return errors.New("invalid draft file")
		}
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("invalid draft file")
	}
	return configdir.WriteFile(path, data, 0600)
}

func writeDraft(path string, d composerDraft) error {
	data, err := marshalDraft(d)
	if err != nil {
		return err
	}
	return writeDraftData(path, data)
}

func readDraft(path string) (composerDraft, error) {
	b, err := readDraftBytes(path)
	if err != nil || b == nil {
		return composerDraft{}, err
	}
	return parseDraft(b)
}

// readDraftBytes reads one draft file whole, preallocating from the opened
// file's size instead of growing a buffer. A file that changes length while
// it is read — truncated, or still growing past the stat size — is refused
// rather than parsed as a torn snapshot. A missing file reads as (nil, nil).
func readDraftBytes(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > draftReadLimit {
		return nil, errors.New("invalid draft file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// The handle is what will actually be read; its size sizes the buffer.
	if opened, err := f.Stat(); err == nil {
		if !opened.Mode().IsRegular() || opened.Size() > draftReadLimit {
			return nil, errors.New("invalid draft file")
		}
		info = opened
	}
	if info.Size() == 0 {
		return []byte{}, nil
	}
	b := make([]byte, info.Size())
	if _, err := io.ReadFull(f, b); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New("invalid draft data")
		}
		return nil, err
	}
	// Anything past the size we sized for means the file changed under us.
	var tail [1]byte
	if n, err := f.Read(tail[:]); n > 0 || err == nil {
		return nil, errors.New("invalid draft data")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return b, nil
}

// parseDraft decodes a draft snapshot. It does no I/O, so a caller holding
// the disk lock only long enough to snapshot the bytes can parse unlocked.
func parseDraft(b []byte) (composerDraft, error) {
	var d composerDraft
	if len(b) > draftReadLimit {
		return composerDraft{}, errors.New("invalid draft file")
	}
	if json.Unmarshal(b, &d) != nil {
		return composerDraft{}, errors.New("invalid draft data")
	}
	if len(d.Images) > maxDraftImages {
		return d, fmt.Errorf("%w: %d images, at most %d can be restored", errDraftTooManyImages, len(d.Images), maxDraftImages)
	}
	return d, nil
}

// Per-path disk locks order writers and readers that touch the same draft file
// without blocking operations on unrelated projects, profiles, or sessions.
type draftPathLock struct {
	mu   sync.Mutex
	refs int
}

var (
	draftLocksMu sync.Mutex
	draftLocks   = make(map[string]*draftPathLock)
)

func lockDraftPaths(paths ...string) func() {
	keys := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		dup := false
		for _, k := range keys {
			if k == clean {
				dup = true
				break
			}
		}
		if !dup {
			keys = append(keys, clean)
		}
	}
	if len(keys) == 0 {
		return func() {}
	}
	if len(keys) > 1 {
		sort.Strings(keys)
	}
	entries := make([]*draftPathLock, len(keys))
	draftLocksMu.Lock()
	for i, k := range keys {
		e := draftLocks[k]
		if e == nil {
			e = &draftPathLock{}
			draftLocks[k] = e
		}
		e.refs++
		entries[i] = e
	}
	draftLocksMu.Unlock()
	for _, e := range entries {
		e.mu.Lock()
	}
	return func() {
		for i := len(entries) - 1; i >= 0; i-- {
			entries[i].mu.Unlock()
		}
		draftLocksMu.Lock()
		for i, k := range keys {
			e := entries[i]
			e.refs--
			if e.refs == 0 && draftLocks[k] == e {
				delete(draftLocks, k)
			}
		}
		draftLocksMu.Unlock()
	}
}

func (s *ProjectWindow) saveDraft(now bool) {
	s.scheduleDraftSave(now, false)
}

func (s *ProjectWindow) scheduleDraftSave(now, blankInit bool) {
	slot := s.drafts
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.closed {
		return
	}
	if slot.coord == nil {
		slot.coord = s.coord
	}
	slot.latest = composerDraft{s.chatUI.Draft, toPromptImages(s.chatUI.Attachments)}
	slot.dirty = true
	slot.blankInit = blankInit
	if slot.timer != nil {
		slot.timer.Stop()
	}
	delay := 200 * time.Millisecond
	if now {
		delay = 0
	}
	slot.timer = time.AfterFunc(delay, slot.flush)
}

func (slot *draftSlot) waitPrevious() {
	if slot.previous != nil {
		<-slot.previous
	}
	for _, ch := range slot.deps {
		if ch != nil {
			<-ch
		}
	}
}

func (slot *draftSlot) flush() {
	_, _, _ = slot.flushRun(false)
}

func (slot *draftSlot) flushRun(final bool) (composerDraft, bool, error) {
	slot.waitPrevious()
	slot.ioMu.Lock()
	defer slot.ioMu.Unlock()
	slot.mu.Lock()
	if !final && slot.closed {
		slot.mu.Unlock()
		return composerDraft{}, false, nil
	}
	// A final flush with no user edit but an unseen restored snapshot writes
	// that snapshot: the handoff must be able to move or keep the persisted
	// draft even though the composer never showed it. Writing it to its own
	// source path is idempotent, and the finish decides move vs. leave.
	unseenSnapshot := false
	if !slot.dirty {
		if !final || !slot.unseenSet || (slot.unseen.Text == "" && len(slot.unseen.Images) == 0) {
			slot.mu.Unlock()
			return composerDraft{}, false, nil
		}
		unseenSnapshot = true
	}
	var d composerDraft
	blankInit := false
	savedDraft, savedSet := slot.lastSaved, slot.lastSavedSet
	if unseenSnapshot {
		d = slot.unseen
	} else {
		d = slot.latest
		blankInit = slot.blankInit
		slot.dirty = false
		slot.blankInit = false
		slot.latest = composerDraft{}
	}
	slot.mu.Unlock()

	// A debounced flush whose snapshot is already durable at this path
	// (no-op edit events re-mark the slot dirty) skips the re-encode and
	// rewrite entirely. Final flushes never skip: a close rewrites, so
	// the file move that may follow always finds its content in place.
	if !final && !unseenSnapshot && savedSet && composerDraftEqual(d, savedDraft) {
		return d, true, nil
	}

	// Encoding streams into the temporary file inside writeBytesLocked,
	// under the path lock the write and fsync already held; this avoids
	// materializing the whole encoded draft (base64 images included) as
	// one intermediate []byte for large drafts.
	unlock := lockDraftPaths(slot.path)
	if unseenSnapshot {
		// The snapshot is written to the path it was read from; backing
		// it up onto itself would leave a stray copy. The finish
		// re-protects the path (or clears it after a move).
		slot.coord.clearDraftProtection(slot.path)
	}
	wrote, err := slot.writeBytesLocked(d, blankInit)
	unlock()
	if err != nil {
		log.Println("save draft:", err)
		// A failed write must stay observable and retryable, not silently
		// dropped as if saved — unless a newer edit already superseded it.
		// An unseen snapshot stays pending for the finish to report.
		if !unseenSnapshot {
			slot.mu.Lock()
			if !slot.dirty {
				slot.latest = d
				slot.dirty = true
				slot.blankInit = blankInit
			}
			slot.mu.Unlock()
		}
		return d, true, err
	}
	if !unseenSnapshot {
		// The user's edit reached disk; any unseen snapshot was preserved by
		// writeBytesLocked's protected backup (or there was no file to keep).
		slot.mu.Lock()
		slot.unseenSet = false
		slot.unseen = composerDraft{}
		if wrote {
			slot.lastSaved = d
			slot.lastSavedSet = true
		}
		slot.mu.Unlock()
	}
	return d, true, nil
}

// composerDraftEqual compares two snapshots by value, images included.
func composerDraftEqual(a, b composerDraft) bool {
	if a.Text != b.Text || len(a.Images) != len(b.Images) {
		return false
	}
	for i := range a.Images {
		if a.Images[i].Name != b.Images[i].Name || a.Images[i].MimeType != b.Images[i].MimeType ||
			!bytes.Equal(a.Images[i].Data, b.Images[i].Data) {
			return false
		}
	}
	return true
}

// encodeDraft streams d as JSON into w. It returns the same over-limit
// refusal marshalDraft makes, before writing any image data.
func encodeDraft(w io.Writer, d composerDraft) error {
	if len(d.Images) > maxDraftImages {
		return fmt.Errorf("%w: %d images, at most %d can be saved", errDraftTooManyImages, len(d.Images), maxDraftImages)
	}
	return json.NewEncoder(w).Encode(d)
}

// writeBytesLocked persists d at the slot path (caller holds the path disk
// lock) and reports whether anything was actually written: a protected
// blank initialization writes nothing and reports false.
func (slot *draftSlot) writeBytesLocked(d composerDraft, blankInit bool) (bool, error) {
	// A previous finish failed to save its latest snapshot anywhere and
	// retained it on the coordinator. Preserve it now — before this write
	// overwrites or deletes the stale file — unless this very write is the
	// retry (same snapshot), in which case success below clears the record.
	failedLatestSavedByThisWrite := false
	if failed, ok := slot.coord.failedDraftLatest(slot.path); ok {
		if composerDraftEqual(failed, d) {
			failedLatestSavedByThisWrite = true
		} else if backupPath, berr := saveDraftRecovery(slot.path, failed); berr == nil {
			slot.coord.markDraftLatestSaved(slot.path, backupPath)
			if slot.notify != nil {
				slot.notify("An earlier draft could not be saved at the time and was saved to " + filepath.Base(backupPath) + ".")
			}
		}
	}
	if _, protected := slot.coord.isDraftProtected(slot.path); protected {
		if blankInit && d.Text == "" && len(d.Images) == 0 {
			// Blank initialization of a fresh chat must never delete a protected
			// fallback left behind by a failed draft move.
			return false, nil
		}
		// An explicit edit or clear on this slot preserves the protected draft
		// in a durable recovery copy before touching slot.path.
		backupPath, err := preserveDraftBackup(slot.path)
		if err != nil {
			return false, fmt.Errorf("preserve unmoved draft: %w", err)
		}
		slot.coord.updateProtectedRecovery(slot.path, backupPath)
		if slot.notify != nil && backupPath != "" {
			slot.notify("Previous draft could not be moved earlier and was saved to " + filepath.Base(backupPath) + ".")
		}
	}
	var err error
	if d.Text == "" && len(d.Images) == 0 {
		err = writeDraftData(slot.path, nil)
	} else if err = os.MkdirAll(filepath.Dir(slot.path), 0700); err == nil {
		err = configdir.ReplaceFile(slot.path, 0600, func(w io.Writer) error {
			return encodeDraft(w, d)
		})
	}
	if err == nil && failedLatestSavedByThisWrite {
		slot.coord.markDraftLatestSaved(slot.path, slot.path)
	}
	return err == nil, err
}

func nextRecoveryDraftPath(srcPath string) string {
	stem := strings.TrimSuffix(srcPath, ".json")
	for i := 1; i <= 1000; i++ {
		candidate := fmt.Sprintf("%s.recovery-%d.json", stem, i)
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return fmt.Sprintf("%s.recovery-%d.json", stem, time.Now().UnixNano())
}

func preserveDraftBackup(srcPath string) (string, error) {
	raw, err := readDraftBytes(srcPath)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", nil
	}
	backupPath := nextRecoveryDraftPath(srcPath)
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o700); err != nil {
		return "", err
	}
	if err := configdir.WriteFile(backupPath, raw, 0o600); err != nil {
		return "", err
	}
	return backupPath, nil
}

func saveDraftRecovery(srcPath string, d composerDraft) (string, error) {
	backupPath := nextRecoveryDraftPath(srcPath)
	if err := writeDraft(backupPath, d); err != nil {
		return "", err
	}
	return backupPath, nil
}

// draftFileMatches reports whether the regular file at path parses to
// exactly d. Only a verified match may be reported as holding the latest
// draft; a file that merely exists may be an older version.
func draftFileMatches(path string, d composerDraft) bool {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	got, err := readDraft(path)
	return err == nil && composerDraftEqual(got, d)
}

func draftFailureMessage(h draftHandoff) string {
	if h.recoveryPath != "" && h.latestSaved {
		if h.unmoved && h.recoveryPath == h.sourcePath {
			return "Could not move the previous draft to its saved conversation; kept the draft in its startup slot so nothing was lost."
		}
		return "Could not save or move the previous draft; kept a recovery copy at " + filepath.Base(h.recoveryPath) + " with your latest draft."
	}
	if h.err != nil {
		msg := "Could not save the latest draft: " + h.err.Error()
		if h.backupErr != nil {
			msg += "; a recovery copy also failed: " + h.backupErr.Error()
		}
		switch {
		case h.staleSource:
			msg += "; an earlier saved version is still in its place, but it is not the latest draft."
		case h.hasLatest:
			msg += "; the latest draft was not saved anywhere."
		}
		return msg
	}
	if h.recoveryPath != "" {
		return "Could not save or move the previous draft; kept a recovery copy at " + filepath.Base(h.recoveryPath) + "."
	}
	return "Could not transfer the previous draft."
}

func notifyDraftFailure(s *ProjectWindow, h draftHandoff) {
	if s == nil || (s.loop == nil && s.winSnapshot() == nil) {
		return
	}
	msg := draftFailureMessage(h)
	s.dispatch(func() {
		s.chatUI.AttachError = msg
		s.invalidate()
	})
}

func (s *ProjectWindow) finishDraft() <-chan struct{} {
	return s.finishDraftTo("")
}

// The startup slot follows a project across relaunches. Once the user
// switches chats, park that draft with the actual saved conversation.
func (s *ProjectWindow) swapDraft() <-chan struct{} {
	slot := s.drafts
	if slot != nil && s.chat != nil && s.chat.resume == "" {
		visible := s.chatUI.Draft != "" || len(s.chatUI.Attachments) > 0
		// A restored draft the user has not seen yet is still this slot's
		// draft to hand over: include it instead of deciding from the
		// (still empty) composer, which would drop it on the floor.
		slot.mu.Lock()
		unseen := slot.unseenSet || slot.restorePending
		slot.mu.Unlock()
		if visible || unseen {
			if id := s.chat.status().SessionID; id != "" {
				if visible {
					s.saveDraft(false)
				}
				return s.finishDraftTo(id)
			}
		}
	}
	return s.finishDraft()
}

func (s *ProjectWindow) finishDraftTo(resume string) <-chan struct{} {
	slot := s.drafts
	if slot == nil {
		return nil
	}
	s.drafts = nil
	slot.mu.Lock()
	if slot.coord == nil {
		slot.coord = s.coord
	}
	slot.closed = true
	if slot.timer != nil {
		slot.timer.Stop()
	}
	slot.mu.Unlock()
	if slot.abandoned != nil {
		close(slot.abandoned)
	}
	var targetPath string
	paths := []string{slot.path}
	if resume != "" {
		targetPath = draftPath(slot.dir, slot.profile, slot.project, resume)
		paths = append(paths, targetPath)
	}
	done := make(chan struct{})
	// Register on the coordinator synchronously so any reopened window or
	// subsequent swap sees this operation as its predecessor, and quit waits
	// for it even after the window is removed.
	opDeps := s.coord.registerDraftOp(done, paths...)
	go func() {
		var handoff draftHandoff
		defer func() {
			s.coord.completeDraftOp(done, handoff, paths...)
			close(done)
		}()
		for _, dep := range opDeps {
			<-dep
		}
		// A restore of this slot may still be reading: wait until it has
		// captured its snapshot and queued (or definitively dropped) its
		// callback, so the handoff below always sees the persisted draft.
		if slot.restoreDone != nil {
			<-slot.restoreDone
		}
		slot.mu.Lock()
		unseenPending := slot.unseenSet
		dirtyPending := slot.dirty
		slot.mu.Unlock()
		snapshot, hadSnapshot, flushErr := slot.flushRun(true)
		// The flush wrote the unseen snapshot itself (no editor snapshot was
		// pending): it stays unshown wherever this handoff leaves it.
		snapshotIsUnseen := hadSnapshot && unseenPending && !dirtyPending
		if flushErr != nil {
			// The latest snapshot failed to persist to slot.path. Never move a
			// stale file to targetPath; preserve the in-memory snapshot instead.
			handoff = draftHandoff{
				ok:         false,
				sourcePath: slot.path,
				targetPath: targetPath,
				err:        flushErr,
				latest:     snapshot,
				hasLatest:  hadSnapshot,
			}
			// Whatever the failed write left at the source still matters: an
			// unseen draft read from there, or the only (older) copy. Guard
			// it from a blank new chat either way.
			if unseenPending && !snapshotIsUnseen {
				handoff.protectSource = true
			}
			if hadSnapshot && (snapshot.Text != "" || len(snapshot.Images) > 0) {
				unlock := lockDraftPaths(slot.path)
				backupPath, backupErr := saveDraftRecovery(slot.path, snapshot)
				if backupErr == nil {
					handoff.recoveryPath = backupPath
					handoff.latestSaved = true
					if snapshotIsUnseen {
						handoff.protectSource = true
					}
				} else {
					log.Println("save draft recovery:", backupErr)
					handoff.backupErr = backupErr
					// The source file may be claimed as the recovery only if
					// it verifiably contains the latest snapshot. An older
					// file that merely exists is stale, not a recovery.
					if draftFileMatches(slot.path, snapshot) {
						handoff.recoveryPath = slot.path
						handoff.latestSaved = true
						handoff.protectSource = true
					} else if info, err := os.Lstat(slot.path); err == nil && info.Mode().IsRegular() {
						if existing, err := readDraft(slot.path); err == nil && (existing.Text != "" || len(existing.Images) > 0) {
							handoff.staleSource = true
							handoff.protectSource = true
						}
					}
				}
				unlock()
			} else if hadSnapshot {
				// The failed snapshot is empty (a clear that could not
				// delete): the file still holding the old draft is stale.
				if info, err := os.Lstat(slot.path); err == nil && info.Mode().IsRegular() {
					if existing, err := readDraft(slot.path); err == nil && (existing.Text != "" || len(existing.Images) > 0) {
						handoff.staleSource = true
						handoff.protectSource = true
					}
				}
			}
			notifyDraftFailure(s, handoff)
			return
		}
		if resume == "" {
			handoff = draftHandoff{
				ok:            true,
				sourcePath:    slot.path,
				latest:        snapshot,
				hasLatest:     hadSnapshot,
				latestSaved:   hadSnapshot,
				protectSource: snapshotIsUnseen,
			}
			return
		}
		unlock := lockDraftPaths(slot.path, targetPath)
		renameErr := os.Rename(slot.path, targetPath)
		unlock()
		if renameErr != nil {
			if errors.Is(renameErr, os.ErrNotExist) && !hadSnapshot {
				handoff = draftHandoff{ok: true, sourcePath: slot.path, targetPath: targetPath}
				return
			}
			log.Println("move draft:", renameErr)
			handoff = draftHandoff{
				ok:            false,
				sourcePath:    slot.path,
				targetPath:    targetPath,
				recoveryPath:  slot.path,
				err:           renameErr,
				latest:        snapshot,
				hasLatest:     hadSnapshot,
				latestSaved:   hadSnapshot,
				unmoved:       true,
				protectSource: true,
			}
			notifyDraftFailure(s, handoff)
			return
		}
		handoff = draftHandoff{
			ok:          true,
			sourcePath:  slot.path,
			targetPath:  targetPath,
			latest:      snapshot,
			hasLatest:   hadSnapshot,
			latestSaved: hadSnapshot,
		}
		// The source slot is gone; its unseen protection now belongs to the
		// target file until that slot's restore confirms or supersedes it.
		s.coord.clearDraftProtection(slot.path)
		if snapshotIsUnseen {
			s.coord.protectUnseenDraft(targetPath)
		}
	}()
	return done
}

func (s *ProjectWindow) openDraft(restore bool, previous <-chan struct{}) {
	dir, err := configdir.Root()
	if err != nil {
		return
	}
	profile, err := fxhome.Root()
	if err != nil {
		return
	}
	path := draftPath(dir, profile, s.project, s.chat.resume)
	var deps []<-chan struct{}
	if tail := s.coord.draftTail(path); tail != nil && tail != previous {
		deps = append(deps, tail)
	}
	slot := &draftSlot{
		dir:       dir,
		profile:   profile,
		project:   s.project,
		path:      path,
		coord:     s.coord,
		previous:  previous,
		deps:      deps,
		abandoned: make(chan struct{}),
	}
	if s.loop != nil || s.winSnapshot() != nil {
		slot.notify = func(msg string) {
			s.dispatch(func() {
				s.chatUI.AttachError = msg
				s.invalidate()
			})
		}
	}
	s.drafts = slot
	if !restore {
		blankInit := s.chatUI.Draft == "" && len(s.chatUI.Attachments) == 0
		s.scheduleDraftSave(true, blankInit)
		return
	}
	revision := s.draftRevision
	editGen := s.draftEditGen
	// From this moment the file at path holds a draft this window may never
	// show: guard it on the coordinator before reading, so any other slot's
	// blank initialization or first edit preserves it instead of deleting
	// or overwriting the only copy. A confirmed-empty restore releases the
	// guard in the goroutine below; a successful apply clears it too.
	slot.restoreDone = make(chan struct{})
	slot.mu.Lock()
	slot.restorePending = true
	slot.mu.Unlock()
	s.coord.protectUnseenDraft(slot.path)
	go func() {
		confirmedEmpty := false
		defer func() {
			slot.mu.Lock()
			slot.restorePending = false
			slot.mu.Unlock()
			if confirmedEmpty {
				s.coord.clearDraftProtection(slot.path)
			}
			close(slot.restoreDone)
		}()
		slot.waitPrevious()
		// Snapshot the bytes under the path disk lock, then parse unlocked: the
		// lock orders writers on this file, it need not be held across JSON decoding.
		unlock := lockDraftPaths(slot.path)
		raw, readErr := readDraftBytes(slot.path)
		unlock()
		var d composerDraft
		var err error
		switch {
		case readErr != nil:
			err = readErr
		case raw != nil:
			d, err = parseDraft(raw)
		}
		if err == nil && d.Text == "" && len(d.Images) == 0 {
			confirmedEmpty = true
			return
		}
		if err == nil {
			// Capture the persisted draft as unseen before preparing chips:
			// from here a finish of this slot must account for it even if
			// the queued callback is rejected or never runs.
			slot.mu.Lock()
			slot.unseen = d
			slot.unseenSet = true
			slot.mu.Unlock()
		}
		if errors.Is(err, errDraftTooManyImages) {
			// An over-limit draft from an older build is reported, never
			// truncated into the composer or overwritten by this restore.
			s.dispatch(func() {
				if s.drafts != slot || s.draftRevision != revision || s.draftEditGen != editGen || s.chatUI.Draft != "" || len(s.chatUI.Attachments) != 0 {
					return
				}
				s.chatUI.AttachError = "Could not restore draft: " + err.Error() + "; the saved file was left unchanged — remove the excess images from it or clear the draft to start fresh."
				s.invalidate()
			})
			return
		}
		// Header-only restore: the draft is this app's own file, its images
		// were fully decoded and validated when first attached, and a
		// header check still refuses non-images and over-limit canvases.
		// Decoding every pixel before the text can appear cost orders of
		// magnitude more than the header parse (and made a slot finish
		// wait on decodes), so previews are filled in the background by
		// fillRestoredPreviews after the apply below is queued.
		var chips []chrome.Attachment
		var names []string
		var datas [][]byte
		for _, img := range d.Images {
			info, ierr := chrome.InspectImage(img.Name, img.Data, s.imageBudget.imageLimit())
			if ierr != nil {
				err = ierr
				break
			}
			chips = append(chips, chrome.Attachment{
				Name: img.Name, MimeType: info.MimeType, Data: img.Data,
				Width: info.Width, Height: info.Height,
			})
			names = append(names, img.Name)
			datas = append(datas, img.Data)
		}
		s.dispatch(func() {
			if s.drafts != slot || s.draftRevision != revision || s.draftEditGen != editGen || s.chatUI.Draft != "" || len(s.chatUI.Attachments) != 0 {
				return
			}
			if err != nil {
				s.chatUI.AttachError = "Could not restore draft: " + err.Error()
				s.invalidate()
				return
			}
			for i := range chips {
				s.attachmentSeq++
				chips[i].ID = s.attachmentSeq
			}
			s.chatUI.Draft = d.Text
			s.chatUI.Attachments = chips
			s.draftSeen = d.Text
			s.draftRevision++
			s.draftEditGen++
			// The user now sees this draft in the composer, so an explicit
			// clear or edit afterwards is intentional.
			slot.mu.Lock()
			slot.unseenSet = false
			slot.unseen = composerDraft{}
			slot.mu.Unlock()
			s.coord.clearDraftProtection(slot.path)
			s.invalidate()
		})
		if err == nil && len(chips) > 0 {
			s.fillRestoredPreviews(slot, names, datas)
		}
	}()
}

// sameImageData reports whether two byte slices share one backing array.
func sameImageData(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// fillRestoredPreviews decodes each restored image's thumbnail off the
// restore path and publishes it to the matching chip, still identified by
// its data backing. A pixel-corrupt image that passed the header check is
// dropped with a notice instead of blocking the whole draft text. The
// loop stops when the slot is finished or the window context ends.
func (s *ProjectWindow) fillRestoredPreviews(slot *draftSlot, names []string, datas [][]byte) {
	go func() {
		for i := range names {
			select {
			case <-slot.abandoned:
				return
			default:
			}
			decoded, err := s.coord.prepareImage(s, s.lifetime(), names[i], datas[i])
			if err != nil {
				if s.lifetime().Err() != nil {
					return
				}
				name, data := names[i], datas[i]
				s.dispatch(func() {
					if s.drafts != slot {
						return
					}
					for _, a := range s.chatUI.Attachments {
						if sameImageData(a.Data, data) {
							s.coord.removeAttachment(s, a.ID)
							s.coord.setAttachError(s, "Could not restore draft image "+name+": "+err.Error())
							return
						}
					}
				})
				continue
			}
			if decoded.Preview == nil {
				continue
			}
			preview, data := decoded.Preview, datas[i]
			s.dispatch(func() {
				if s.drafts != slot {
					return
				}
				for j := range s.chatUI.Attachments {
					if sameImageData(s.chatUI.Attachments[j].Data, data) && s.chatUI.Attachments[j].Preview == nil {
						s.chatUI.Attachments[j].Preview = preview
						s.invalidate()
						return
					}
				}
			})
		}
	}()
}
