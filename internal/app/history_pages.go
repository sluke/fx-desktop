package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"fx-desktop/internal/conversation"
)

const historyPageTimeout = 20 * time.Second

type historyPageResult struct {
	Updates   []json.RawMessage `json:"updates"`
	Cursor    json.RawMessage   `json:"cursor"`
	Damaged   bool              `json:"damaged"`
	Continues bool              `json:"continues"`
}

type builtHistoryPage struct {
	messages []conversation.Message
}

func normalizeHistoryCursor(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return append(json.RawMessage(nil), trimmed...)
}

// Cursor values are opaque. Compare JSON objects independently of key order
// and whitespace without rounding large offsets or changing the wire payload.
func historyCursorKey(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return string(raw)
	}
	key, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(key)
}

// buildHistoryPage decodes one older history page completely off c.mu so large
// tool outputs, diffs, and 256-update chunks never stall frame rendering or Close.
func buildHistoryPage(expectedSessionID string, updates []json.RawMessage) builtHistoryPage {
	replay := chatSession{
		sessionID: expectedSessionID,
		byID:      make(map[string]int),
		messages:  make([]conversation.Message, 0, len(updates)),
		detached:  true,
	}
	for _, raw := range updates {
		replay.applySessionUpdate(raw, true)
	}
	replay.finishMessagesLocked()
	return builtHistoryPage{messages: replay.messages}
}

// loadOlderHistory fetches the page immediately above the current historyCursor
// via _fx/session/history. Concurrent triggers while a page is in flight are
// coalesced; stale replies for another session, generation, or cursor are ignored.
func (c *chatSession) loadOlderHistory() bool {
	c.mu.Lock()
	if c.closed || !c.ready || !c.historyLoaded || c.historyLoading || c.historyDamaged || len(c.historyCursor) == 0 || c.client == nil || c.sessionID == "" {
		c.mu.Unlock()
		return false
	}
	c.historyLoading = true
	c.historyProblem = ""
	client := c.client
	sid := c.sessionID
	cursor := append(json.RawMessage(nil), c.historyCursor...)
	gen := c.historyGen
	c.mu.Unlock()
	c.invalidateChat()

	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, historyPageTimeout)
		defer cancel()
		var resp historyPageResult
		err := client.Call(ctx, "_fx/session/history", map[string]any{
			"sessionId": sid,
			"cursor":    cursor,
		}, &resp)
		if err != nil {
			c.mu.Lock()
			if c.closed || c.sessionID != sid || c.historyGen != gen || !bytes.Equal(c.historyCursor, cursor) {
				c.mu.Unlock()
				return
			}
			c.historyLoading = false
			c.historyProblem = err.Error()
			c.mu.Unlock()
			c.invalidateChat()
			return
		}
		page := buildHistoryPage(sid, resp.Updates)
		c.mu.Lock()
		changed := c.publishOlderHistoryLocked(sid, gen, cursor, page, resp.Cursor, resp.Damaged, resp.Continues)
		c.mu.Unlock()
		if changed {
			c.invalidateChat()
		}
	}()
	return true
}

func (c *chatSession) publishOlderHistoryLocked(
	sid string,
	gen uint64,
	cursor json.RawMessage,
	page builtHistoryPage,
	nextCursorRaw json.RawMessage,
	damaged bool,
	continues bool,
) bool {
	if c.closed || c.sessionID != sid || c.historyGen != gen || !bytes.Equal(c.historyCursor, cursor) {
		return false
	}
	c.historyLoading = false
	c.historyProblem = ""
	c.historyGen++
	// Validate the cursor chain before mutating any transcript or queue
	// state. A stalled or cyclic response can contain an already visible
	// page. Retrying the same cursor after an RPC error remains safe.
	nextCursor := normalizeHistoryCursor(nextCursorRaw)
	if len(nextCursor) > 0 {
		if c.historyVisited == nil {
			c.historyVisited = make(map[string]struct{})
		}
		c.historyVisited[historyCursorKey(cursor)] = struct{}{}
		if _, repeated := c.historyVisited[historyCursorKey(nextCursor)]; repeated {
			c.historyDamaged = true
			c.historyVisited = nil
			c.historyCursor = nil
			return true
		}
	}
	c.historyDamaged = damaged
	if damaged {
		nextCursor = nil
	}
	c.historyCursor = nextCursor
	if len(nextCursor) == 0 {
		c.historyVisited = nil
	}

	if continues && len(page.messages) > 0 && len(c.messages) > 0 {
		tailIdx := len(page.messages) - 1
		tail := page.messages[tailIdx]
		head := &c.messages[0]
		if tail.Role == head.Role && (tail.Role == "user" || tail.Role == "assistant") {
			if b := c.streams[0]; b != nil {
				existing := b.String()
				b.Reset()
				b.WriteString(tail.Text)
				b.WriteString(existing)
				head.Text = b.String()
			} else {
				head.Text = tail.Text + head.Text
			}
			page.messages = page.messages[:tailIdx]

			c.markMessageDirtyLocked(0)
			c.transcriptSeq++
		}
	}

	shift := len(page.messages)
	if shift > 0 {
		for i := range page.messages {
			c.next++
			page.messages[i].ID = c.next
			if page.messages[i].Version == 0 {
				page.messages[i].Version = 1
			}
		}
		combined := make([]conversation.Message, shift+len(c.messages))
		copy(combined, page.messages)
		copy(combined[shift:], c.messages)
		c.messages = combined

		// Shift every index-based reference by +shift so subsequent updates,
		// late tool renames, queues, and streams address the right rows.
		// Wire IDs are scoped to a turn. Retain only the current bindings:
		// publishing an old key could redirect a new echo to a historical row.
		for k, idx := range c.byID {
			if idx >= 0 {
				c.byID[k] = idx + shift
			}
		}

		if len(c.streams) > 0 {
			shifted := make(map[int]*strings.Builder, len(c.streams))
			for idx, b := range c.streams {
				shifted[idx+shift] = b
			}
			c.streams = shifted
		}
		c.finishedThrough += shift
		if len(c.reopenedTools) > 0 {
			shifted := make(map[int]struct{}, len(c.reopenedTools))
			for idx := range c.reopenedTools {
				shifted[idx+shift] = struct{}{}
			}
			c.reopenedTools = shifted
		}
		for i := range c.queued {
			if c.queued[i].messageIndex >= 0 {
				c.queued[i].messageIndex += shift
			}
		}
		for i := range c.pausedQueued {
			if c.pausedQueued[i].messageIndex >= 0 {
				c.pausedQueued[i].messageIndex += shift
			}
		}
		if c.activeDelivery != nil && c.activeDelivery.ref.index >= 0 {
			c.activeDelivery.ref.index += shift
		}
		for _, d := range c.activeSteers {
			if d != nil && d.ref.index >= 0 {
				d.ref.index += shift
			}
		}

		c.viewFullSync = true
		clear(c.viewDirty)
		c.transcriptSeq++
	}
	return true
}
