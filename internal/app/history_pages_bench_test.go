package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/conversation"
)

// Fixtures mirror the 400-turn acceptance session: mostly short text turns,
// one 100k-char user message, and tool calls with content.

func historyBenchChunk(kind, id, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"sessionId": "s",
		"update": map[string]any{
			"sessionUpdate": kind,
			"messageId":     id,
			"content":       map[string]string{"type": "text", "text": text},
		},
	})
	return b
}

func historyBenchUpdates(turns int, bigText int) []json.RawMessage {
	updates := make([]json.RawMessage, 0, turns*3)
	for i := 0; i < turns; i++ {
		ask := fmt.Sprintf("question %d %s", i, strings.Repeat("word ", 8))
		if i == turns/2 && bigText > 0 {
			ask = strings.Repeat("x", bigText)
		}
		updates = append(updates,
			historyBenchChunk("user_message_chunk", fmt.Sprintf("u%d", i), ask),
			historyBenchChunk("agent_message_chunk", fmt.Sprintf("a%d", i), fmt.Sprintf("answer %d %s", i, strings.Repeat("text ", 20))),
		)
		if i%4 == 0 {
			// toolContent decodes content[].content.{type,text}; a flat
			// {type:Text} block silently drops the whole tool body, so the
			// benchmarks measured JSON parsing but no tool-text handling.
			tool, _ := json.Marshal(map[string]any{
				"sessionId": "s",
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": fmt.Sprintf("t%d", i),
					"title": "reading", "status": "completed",
					"content": []map[string]any{{"type": "content", "content": map[string]string{"type": "text", "text": strings.Repeat("tool output line\n", 40)}}},
				},
			})
			updates = append(updates, tool)
		}
	}
	return updates
}

// checkHistoryBenchFixture fails a benchmark whose fixture silently
// stopped exercising what its comment claims: exactly wantUpdates raw
// updates decoding to wantUpdates rows, with every tool row carrying its
// nested text body.
func checkHistoryBenchFixture(b *testing.B, updates []json.RawMessage, wantUpdates int) {
	b.Helper()
	if len(updates) != wantUpdates {
		b.Fatalf("fixture has %d updates, want %d", len(updates), wantUpdates)
	}
	page := buildHistoryPage("s", updates)
	if len(page.messages) != wantUpdates {
		b.Fatalf("fixture decoded to %d rows, want %d", len(page.messages), wantUpdates)
	}
	tools, withText := 0, 0
	for _, m := range page.messages {
		if m.Role != "tool" {
			continue
		}
		tools++
		if strings.Contains(m.Text, "tool output line") {
			withText++
		}
	}
	if tools == 0 || withText != tools {
		b.Fatalf("fixture dropped tool payload: %d/%d tool rows have text", withText, tools)
	}
}

// BenchmarkHistoryPageBuild is one 256-update older page, the size fx
// returns for a paged load.
func BenchmarkHistoryPageBuild(b *testing.B) {
	// 114 turns yield 257 updates; take exactly the claimed 256.
	updates := historyBenchUpdates(114, 0)[:256]
	checkHistoryBenchFixture(b, updates, 256)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buildHistoryPage("s", updates)
	}
}

func BenchmarkHistoryPageBuildLargeText(b *testing.B) {
	updates := historyBenchUpdates(64, 100000)
	page := buildHistoryPage("s", updates)
	big := false
	for _, m := range page.messages {
		if len(m.Text) >= 100000 {
			big = true
		}
	}
	if !big {
		b.Fatal("fixture lost the 100k-char user message")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buildHistoryPage("s", updates)
	}
}

// BenchmarkHistoryPublishAndSync prepends a built page to an 800-row newest
// page and syncs the rendered view, as the first scroll-up does.
func BenchmarkHistoryPublishAndSync(b *testing.B) {
	page := buildHistoryPage("s", historyBenchUpdates(102, 0))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := newChatSession("", "", nil, nil)
		c.sessionID = "s"
		c.historyCursor = json.RawMessage(`{"n":2}`)
		for j := 0; j < 800; j++ {
			c.appendLocked("assistant", fmt.Sprintf("assistant:new%d", j), "newest page row")
		}
		c.snapshotForView()
		fresh := builtHistoryPage{messages: append([]conversation.Message(nil), page.messages...)}
		c.publishOlderHistoryLocked("s", 0, json.RawMessage(`{"n":2}`), fresh, json.RawMessage(`{"n":1}`), false, false)
		c.snapshotForView()
		c.Close()
	}
}

// BenchmarkHistoryPrependChain publishes a chain of pre-built 256-row pages
// from an empty session, syncing the view after each page, as continuous
// scroll-up does. Cumulative allocation per operation must grow roughly
// linearly with page count (the head-spare buffers), not quadratically.
func BenchmarkHistoryPrependChain(b *testing.B) {
	const size = 256
	for _, n := range []int{8, 16, 32, 64} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			cursors := make([]json.RawMessage, n+1)
			for i := 0; i < n; i++ {
				cursors[i] = json.RawMessage(fmt.Sprint(i + 1))
			}
			pages := make([]builtHistoryPage, n)
			for i := range pages {
				msgs := make([]conversation.Message, size)
				for j := range msgs {
					msgs[j] = conversation.Message{Role: "assistant", Version: 1, Done: true, Text: "page"}
				}
				pages[i] = builtHistoryPage{messages: msgs}
			}
			b.ReportAllocs()
			for b.Loop() {
				c := &chatSession{sessionID: "s", historyCursor: cursors[0]}
				for i := range pages {
					c.mu.Lock()
					ok := c.publishOlderHistoryLocked("s", uint64(i), cursors[i], pages[i], cursors[i+1], false, false)
					c.mu.Unlock()
					if !ok || len(c.snapshotForView().Messages) != (i+1)*size {
						b.Fatal("lost page")
					}
				}
			}
		})
	}
}

// BenchmarkHistoryContinuesPrepend publishes a chain of continues=true pages
// merging onto the same head row, syncing the view on every page. Cumulative
// allocation grows linearly with total bytes via head-spare storage.
func BenchmarkHistoryContinuesPrepend(b *testing.B) {
	for _, n := range []int{8, 16, 32, 64} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			part := strings.Repeat("x", 16384)
			page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: part}}}
			cursors := make([]json.RawMessage, n+1)
			for i := range cursors {
				cursors[i] = json.RawMessage(fmt.Sprint(i))
			}
			b.ReportAllocs()
			for b.Loop() {
				c := &chatSession{sessionID: "s", historyCursor: cursors[0]}
				c.appendLocked("assistant", "", "!")
				for i := range n {
					if !c.publishOlderHistoryLocked("s", uint64(i), cursors[i], page, cursors[i+1], false, true) {
						b.Fatal("publish")
					}
					c.syncViewLocked()
					if len(c.viewMessages[0].Text) != (i+1)*len(part)+1 {
						b.Fatal("merge")
					}
				}
			}
		})
	}
}

// BenchmarkSessionLoadReplay is a full (unpaged) 400-turn replay through the
// live update path.
func BenchmarkSessionLoadReplay(b *testing.B) {
	updates := historyBenchUpdates(400, 100000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := newChatSession("", "", nil, nil)
		c.sessionID = "s"
		for _, raw := range updates {
			c.applySessionUpdate(raw, false)
		}
		c.finishMessagesLocked()
		c.Close()
	}
}

// BenchmarkHistoryResultDecode is the wire-to-page cost of one history RPC:
// packet unmarshal, result unmarshal, then the detached replay.
func BenchmarkHistoryResultDecode(b *testing.B) {
	result, _ := json.Marshal(map[string]any{
		"updates":   historyBenchUpdates(102, 100000),
		"cursor":    map[string]int{"n": 1},
		"continues": false,
	})
	packet, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "result": json.RawMessage(result)})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var p acp.Packet
		if err := json.Unmarshal(packet, &p); err != nil {
			b.Fatal(err)
		}
		var resp historyPageResult
		if err := json.Unmarshal(p.Result, &resp); err != nil {
			b.Fatal(err)
		}
		_ = buildHistoryPage("s", resp.Updates)
	}
}

// BenchmarkHistoryTerminalReleaseEnd reuses an already-synced N-row session:
// each round prepends a fixed 16 KiB continues page, syncs, publishes the
// empty final page (which releases the head spare), and syncs again. The
// terminal release must clone only the head text, not rebuild the whole
// view, so cost stays flat in N.
func BenchmarkHistoryTerminalReleaseEnd(b *testing.B) {
	for _, n := range []int{128, 2048, 8192} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			page := builtHistoryPage{messages: []conversation.Message{{Role: "assistant", Text: strings.Repeat("x", 16384)}}}
			c := &chatSession{sessionID: "s"}
			for range n {
				c.appendLocked("assistant", "", "!")
			}
			c.syncViewLocked()
			b.ReportAllocs()
			for b.Loop() {
				c.messages[0].Text = "!"
				c.historyCursor = []byte("0")
				if !c.publishOlderHistoryLocked("s", c.historyGen, []byte("0"), page, []byte("1"), false, true) {
					b.Fatal("first")
				}
				c.syncViewLocked()
				if !c.publishOlderHistoryLocked("s", c.historyGen, []byte("1"), builtHistoryPage{}, nil, false, false) {
					b.Fatal("end")
				}
				c.syncViewLocked()
				if len(c.viewMessages) != n || len(c.viewMessages[0].Text) != 16385 {
					b.Fatal("view")
				}
			}
		})
	}
}
