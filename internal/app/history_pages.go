package app

import (
	"bytes"
	"context"
	"encoding/json"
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
			// A cycle ends paging just like a final page does, but returns
			// before the page is applied; it must still drop the
			// head-prepend spare the normal terminal path releases below.
			c.releaseTerminalHistoryLocked()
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
				c.releaseHeadPrependLocked(false)
				existing := b.String()
				b.Reset()
				b.WriteString(tail.Text)
				b.WriteString(existing)
				head.Text = b.String()
			} else if tailIdx > 0 {
				// Another row in this page will immediately prepend ahead of
				// head, so head will not receive further continues merges.
				c.releaseHeadPrependLocked(false)
				head.Text = tail.Text + head.Text
			} else {
				c.prependHeadTextLocked(head, tail.Text)
			}
			page.messages = page.messages[:tailIdx]

			c.markMessageDirtyLocked(0)
			c.transcriptSeq++
		}
	}

	shift := len(page.messages)
	if shift > 0 {
		if c.headPrependBuf != nil {
			headLen := 0
			if len(c.messages) > 0 {
				headLen = len(c.messages[0].Text)
			}
			c.releaseHeadPrependLocked(c.headPrependOff > max(headLen/2, 4096))
		}
		for i := range page.messages {
			c.next++
			page.messages[i].ID = c.next
			if page.messages[i].Version == 0 {
				page.messages[i].Version = 1
			}
		}
		// Write the page into the head spare of the transcript backing
		// (growing geometrically only when it runs out) instead of
		// allocating an exact-size slice and copying every existing row
		// on each page: continuous scroll-up stays linear-ish in total
		// rows rather than quadratic. The slice remains one continuous
		// window, so every index-based consumer is unchanged.
		c.syncMsgBufferLocked()
		if c.msgHead < shift {
			c.growMsgBufferLocked(len(c.messages)+shift, shift)
		}
		copy(c.msgBuf[c.msgHead-shift:c.msgHead], page.messages)
		oldLen := len(c.messages)
		c.msgHead -= shift
		c.messages = c.msgBuf[c.msgHead : c.msgHead+oldLen+shift]

		c.shiftMessageRefsLocked(0, shift)
		c.finishedThrough += shift

		// Fold the page into the rendered view the same way (head spare,
		// dirty indices shifted), falling back to a full rebuild only when
		// the view is not a prefix of the pre-prepend transcript.
		c.prependViewLocked(shift, oldLen)
		c.transcriptSeq++
	}
	if len(nextCursor) == 0 {
		c.releaseTerminalHistoryLocked()
	}
	return true
}

// releaseTerminalHistoryLocked drops the head-prepend spare once paging has
// terminated — a final page, a damaged response, or a cursor cycle. The
// spare is only worth cloning the head text away from when it is a
// substantial fraction of the text it backs; the threshold matches the one
// the final page has always used. Callers invoke it only after the response
// has been validated as the current chain's, so a stale or retryable reply
// never clears a live chain's head state.
func (c *chatSession) releaseTerminalHistoryLocked() {
	if c.headPrependBuf == nil {
		return
	}
	headLen := 0
	if len(c.messages) > 0 {
		headLen = len(c.messages[0].Text)
	}
	c.releaseHeadPrependLocked(c.headPrependOff > max(headLen/2, 4096))
}
