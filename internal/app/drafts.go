package app

import (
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
	mu                    sync.Mutex
	ioMu                  sync.Mutex
	closed                bool
	previous              <-chan struct{}
	deps                  []<-chan struct{}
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
	if !slot.dirty {
		slot.mu.Unlock()
		return composerDraft{}, false, nil
	}
	d := slot.latest
	blankInit := slot.blankInit
	slot.dirty = false
	slot.blankInit = false
	slot.latest = composerDraft{}
	slot.mu.Unlock()

	// Marshal JSON before acquiring the path disk lock so encoding large image
	// attachments does not stall concurrent reads or writes on this path.
	data, marshalErr := marshalDraft(d)
	var err error
	if marshalErr != nil {
		err = marshalErr
	} else {
		unlock := lockDraftPaths(slot.path)
		err = slot.writeBytesLocked(d, data, blankInit)
		unlock()
	}
	if err != nil {
		log.Println("save draft:", err)
		// A failed write must stay observable and retryable, not silently
		// dropped as if saved — unless a newer edit already superseded it.
		slot.mu.Lock()
		if !slot.dirty {
			slot.latest = d
			slot.dirty = true
			slot.blankInit = blankInit
		}
		slot.mu.Unlock()
		return d, true, err
	}
	return d, true, nil
}

func (slot *draftSlot) writeBytesLocked(d composerDraft, data []byte, blankInit bool) error {
	if _, protected := slot.coord.isDraftProtected(slot.path); protected {
		if blankInit && d.Text == "" && len(d.Images) == 0 {
			// Blank initialization of a fresh chat must never delete a protected
			// fallback left behind by a failed draft move.
			return nil
		}
		// An explicit edit or clear on this slot preserves the protected draft
		// in a durable recovery copy before touching slot.path.
		backupPath, err := preserveDraftBackup(slot.path)
		if err != nil {
			return fmt.Errorf("preserve unmoved draft: %w", err)
		}
		slot.coord.updateProtectedRecovery(slot.path, backupPath)
		if slot.notify != nil && backupPath != "" {
			slot.notify("Previous draft could not be moved earlier and was saved to " + filepath.Base(backupPath) + ".")
		}
	}
	return writeDraftData(slot.path, data)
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

func draftFailureMessage(h draftHandoff) string {
	if h.recoveryPath != "" {
		if h.recoveryPath == h.sourcePath {
			return "Could not move the previous draft to its saved conversation; kept the draft in its startup slot so nothing was lost."
		}
		return "Could not save or move the previous draft; kept a recovery copy at " + filepath.Base(h.recoveryPath) + "."
	}
	if h.err != nil {
		return "Could not save the previous draft: " + h.err.Error()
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
	if s.drafts != nil && s.chat != nil && s.chat.resume == "" && (s.chatUI.Draft != "" || len(s.chatUI.Attachments) > 0) {
		if id := s.chat.status().SessionID; id != "" {
			s.saveDraft(false)
			return s.finishDraftTo(id)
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
		snapshot, hadSnapshot, flushErr := slot.flushRun(true)
		if flushErr != nil {
			// The latest snapshot failed to persist to slot.path. Never move a
			// stale file to targetPath; preserve the in-memory snapshot instead.
			handoff = draftHandoff{
				ok:         false,
				sourcePath: slot.path,
				targetPath: targetPath,
				err:        flushErr,
			}
			if hadSnapshot && (snapshot.Text != "" || len(snapshot.Images) > 0) {
				unlock := lockDraftPaths(slot.path)
				backupPath, backupErr := saveDraftRecovery(slot.path, snapshot)
				if backupErr == nil {
					handoff.recoveryPath = backupPath
				} else {
					log.Println("save draft recovery:", backupErr)
					if info, err := os.Lstat(slot.path); err == nil && info.Mode().IsRegular() {
						handoff.recoveryPath = slot.path
					}
				}
				unlock()
			}
			notifyDraftFailure(s, handoff)
			return
		}
		if resume == "" {
			handoff = draftHandoff{ok: true, sourcePath: slot.path}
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
				ok:           false,
				sourcePath:   slot.path,
				targetPath:   targetPath,
				recoveryPath: slot.path,
				err:          renameErr,
			}
			notifyDraftFailure(s, handoff)
			return
		}
		handoff = draftHandoff{
			ok:         true,
			sourcePath: slot.path,
			targetPath: targetPath,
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
		dir:      dir,
		profile:  profile,
		project:  s.project,
		path:     path,
		coord:    s.coord,
		previous: previous,
		deps:     deps,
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
	go func() {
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
			return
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
		var chips []chrome.Attachment
		for _, img := range d.Images {
			var a chrome.Attachment
			a, err = s.coord.prepareImage(s, s.lifetime(), img.Name, img.Data)
			if err != nil {
				break
			}
			chips = append(chips, a)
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
			s.coord.clearDraftProtection(slot.path)
			s.invalidate()
		})
	}()
}
