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
type draftSlot struct {
	dir, profile, project string
	path                  string
	timer                 *time.Timer
	dirty                 bool
	latest                composerDraft
	mu                    sync.Mutex
	closed                bool
	previous              <-chan struct{}
}

func draftPath(dir, profile, project, resume string) string {
	return filepath.Join(dir, "drafts", fmt.Sprintf("%x.json", sha256.Sum256([]byte(profile+"\x00"+project+"\x00"+resume))))
}
func writeDraft(path string, d composerDraft) error {
	if d.Text == "" && len(d.Images) == 0 {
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
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return configdir.WriteFile(path, data, 0600)
}

func readDraft(path string) (composerDraft, error) {
	var d composerDraft
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	const limit = 8 * chrome.MaxPromptBytes
	if !info.Mode().IsRegular() || info.Size() > limit {
		return d, errors.New("invalid draft file")
	}
	f, err := os.Open(path)
	if err != nil {
		return d, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return d, err
	}
	if len(b) > limit || json.Unmarshal(b, &d) != nil || len(d.Images) > 128 {
		return composerDraft{}, errors.New("invalid draft data")
	}
	return d, nil
}

// Only the worker takes the disk lock. Revisions supersede a pending
// debounce and writes complete in order even if the previous sync is slow.
var draftDisk sync.Mutex

func (s *ProjectWindow) saveDraft(now bool) {
	slot := s.drafts
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.closed {
		return
	}
	slot.latest = composerDraft{s.chatUI.Draft, toPromptImages(s.chatUI.Attachments)}
	slot.dirty = true
	if slot.timer != nil {
		slot.timer.Stop()
	}
	delay := 200 * time.Millisecond
	if now {
		delay = 0
	}
	slot.timer = time.AfterFunc(delay, slot.flush)
}

func (slot *draftSlot) flush() {
	if slot.previous != nil {
		<-slot.previous
	}
	draftDisk.Lock()
	defer draftDisk.Unlock()
	slot.mu.Lock()
	if !slot.dirty {
		slot.mu.Unlock()
		return
	}
	d := slot.latest
	slot.dirty = false
	slot.latest = composerDraft{}
	slot.mu.Unlock()
	if err := writeDraft(slot.path, d); err != nil {
		log.Println("save draft:", err)
	}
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
	slot.closed = true
	if slot.timer != nil {
		slot.timer.Stop()
	}
	slot.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		slot.flush()
		if resume != "" {
			draftDisk.Lock()
			defer draftDisk.Unlock()
			path := draftPath(slot.dir, slot.profile, slot.project, resume)
			if err := os.Rename(slot.path, path); err != nil {
				log.Println("move draft:", err)
			}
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
	slot := &draftSlot{dir: dir, profile: profile, project: s.project, previous: previous, path: draftPath(dir, profile, s.project, s.chat.resume)}
	s.drafts = slot
	if !restore {
		s.saveDraft(true)
		return
	}
	revision := s.draftRevision
	go func() {
		if previous != nil {
			<-previous
		}
		draftDisk.Lock()
		d, err := readDraft(slot.path)
		draftDisk.Unlock()
		if err == nil && d.Text == "" && len(d.Images) == 0 {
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
			if s.drafts != slot || s.draftRevision != revision || s.chatUI.Draft != "" || len(s.chatUI.Attachments) != 0 {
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
			s.invalidate()
		})
	}()
}
