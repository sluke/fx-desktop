package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fx-desktop/internal/app/chrome"
)

type failedPrompt struct {
	text     string
	images   []promptImage
	mentions []promptMention
}

// Retrying reuses the exact embedded resources and image bytes. Editing
// returns source text to the composer so @files are read again on Send.
func (c *chatSession) retryFailed(f *failedPrompt, omitImages bool) {
	c.mu.Lock()
	if f == nil || c.failed != f || c.closed || !c.ready || c.busy || c.forking || c.configuring || c.client == nil {
		c.mu.Unlock()
		return
	}
	images := f.images
	if omitImages {
		images = nil
	}
	if (f.text == "" && len(images) == 0) || !c.producers.enter() {
		c.mu.Unlock()
		return
	}
	client, sid, gen := c.beginTurnLocked(messageRef{}, f.text, images, true)
	c.mu.Unlock()
	c.invalidate()
	go c.runTurn(client, sid, gen, f.text, images, f.mentions)
}

func (s *ProjectWindow) editFailed(chat *chatSession, f *failedPrompt) {
	if s.chat != chat || f == nil || s.preparingSubmit() {
		return
	}
	if s.chatUI.Draft != "" || len(s.chatUI.Attachments) > 0 {
		s.chatUI.AttachError = "Save or clear the current draft before editing this prompt."
		s.invalidate()
		return
	}
	chat.mu.Lock()
	if chat.failed != f || chat.closed || chat.busy {
		chat.mu.Unlock()
		return
	}
	chat.failed = nil
	chat.problem = ""
	chat.mu.Unlock()
	s.chatUI.Draft = f.text
	for _, img := range f.images {
		s.attachmentSeq++
		s.chatUI.Attachments = append(s.chatUI.Attachments, chrome.Attachment{ID: s.attachmentSeq, Name: img.Name, MimeType: img.MimeType, Data: img.Data})
	}
	s.chatUI.AttachError = ""
	s.draftEdited()
	s.invalidate()
}

func (u *promptUsage) label() string {
	if u == nil {
		return ""
	}
	parts := []string{fmt.Sprintf("Last turn · %d in · %d out", u.InputTokens, u.OutputTokens)}
	for _, v := range []struct {
		label         string
		count, legacy *int
	}{
		{"cache read", u.CachedReadTokens, u.CacheReadTokens}, {"cache write", u.CachedWriteTokens, u.CacheWriteTokens}, {"thought", u.ThoughtTokens, u.ReasoningTokens},
	} {
		n := v.count
		if n == nil {
			n = v.legacy
		}
		if n != nil {
			parts = append(parts, fmt.Sprintf("%d %s", *n, v.label))
		}
	}
	return strings.Join(parts, " · ")
}

func (c *chatSession) requestFork() bool {
	c.mu.Lock()
	if c.closed || !c.ready || c.sessionID == "" || c.configuring || c.compacting || c.stopping || c.forkAfter || c.forking {
		c.mu.Unlock()
		return false
	}
	sid, busy := c.sessionID, c.busy
	c.fork = sessionForkResult{}
	c.forkAfter = busy
	c.forking = !busy
	c.mu.Unlock()
	c.invalidate()
	if !busy {
		go c.createFork(sid)
	}
	return true
}

// Reserve the interval between the prompt response and the next queued
// turn so the fork includes this reply and none of the next one.
func (c *chatSession) createFork(sid string) {
	ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	defer cancel()
	text, err := managementReadJSON(ctx, c.executable, c.project, "session", "fork", "--id", sid, "--json")
	var fork sessionForkResult
	if err == nil {
		fork, err = parseSessionFork(text, sid)
	}
	c.mu.Lock()
	if !c.busy {
		c.forking = false
	}
	if !c.closed && c.sessionID == sid {
		if err != nil {
			c.problem = "Fork: " + readProblem(text, err, "Could not fork session")
		} else {
			c.fork = fork
			if fork.FilesComplete != nil && !*fork.FilesComplete {
				c.problem = "Fork created with some files missing."
			}
		}
	}
	c.mu.Unlock()
	c.invalidate()
}

func (c *chatSession) googleUsage(ctx context.Context, out *FxUsage) (bool, error) {
	if c == nil {
		return false, nil
	}
	c.mu.Lock()
	provider, ok := findConfigOption(c.configs, "provider")
	if !ok || provider.CurrentValue != "google" || !c.sessionUsage || c.client == nil || c.closed || !c.ready {
		c.mu.Unlock()
		return false, nil
	}
	if c.busy || c.configuring {
		c.mu.Unlock()
		return true, fmt.Errorf("Refresh Google usage between turns")
	}
	client, sid := c.client, c.sessionID
	c.mu.Unlock()
	return true, client.Call(ctx, "_fx/session/usage", map[string]string{"sessionId": sid}, out)
}
