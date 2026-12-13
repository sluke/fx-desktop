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
			tool, _ := json.Marshal(map[string]any{
				"sessionId": "s",
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": fmt.Sprintf("t%d", i),
					"title": "reading", "status": "completed",
					"content": []map[string]any{{"type": "text", "text": strings.Repeat("tool output line\n", 40)}},
				},
			})
			updates = append(updates, tool)
		}
	}
	return updates
}

// BenchmarkHistoryPageBuild is one 256-update older page, the size fx
// returns for a paged load.
func BenchmarkHistoryPageBuild(b *testing.B) {
	updates := historyBenchUpdates(102, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buildHistoryPage("s", updates)
	}
}

func BenchmarkHistoryPageBuildLargeText(b *testing.B) {
	updates := historyBenchUpdates(64, 100000)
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
