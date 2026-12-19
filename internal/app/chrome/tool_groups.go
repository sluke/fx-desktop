package chrome

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func toolGroupName(m ChatMessage) string {
	if m.Role != "tool" {
		return ""
	}
	switch m.ToolName {
	case "read_file":
		return "File reads"
	case "write_file", "edit_file":
		return "File edits"
	case "shell":
		return "Commands"
	}
	return ""
}

// Only project newly appended rows. Keep the original IDs and indices for
// expansion, and never merge across the viewport anchor on history prepend.
func appendToolGroups(rows []transcriptRow, msgs []ChatMessage, from int, anchor uint64) []transcriptRow {
	for i := from; i < len(msgs); i++ {
		m := msgs[i]
		if label := toolGroupName(m); label != "" && i > 0 && len(rows) > 0 && m.ID != anchor && label == toolGroupName(msgs[i-1]) {
			last := &rows[len(rows)-1]
			if last.count < 16 {
				last.count++
				continue
			}
		}
		rows = append(rows, transcriptRow{id: m.ID, role: m.Role, start: i, count: 1})
	}
	return rows
}

func toolGroup(state *ConversationState, host func() ConversationHost, row transcriptRow, p Palette) {
	msgs := host().Messages
	if row.start+row.count > len(msgs) || msgs[row.start].ID != row.id {
		return
	}
	members := msgs[row.start : row.start+row.count]
	label := fmt.Sprintf("%s (%d)", toolGroupName(members[0]), row.count)
	open := ui.NewSignal(false)
	ui.Button(func() string {
		current := host().Messages
		if row.start+row.count > len(current) {
			return label
		}
		pending, failed := 0, 0
		for _, m := range current[row.start : row.start+row.count] {
			if !m.Done {
				pending++
			} else if m.Status == "failed" {
				failed++
			}
		}
		text := label
		if pending > 0 {
			text += fmt.Sprintf(" · %d pending", pending)
		}
		if failed > 0 {
			text += fmt.Sprintf(" · %d failed", failed)
		}
		return text
	}).Label(label).Style(style.FontSize(TypeControl), style.Width(style.Fill), style.Padding(Space3, Space5), style.TextColor(p.Ink)).OnClick(func() { open.Set(!open.Peek()) })
	ids := make([]uint64, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	ui.Show(open.Get, func() {
		for i, id := range ids {
			conversationMessageRow(state, host, transcriptRow{id: id, role: "tool"}, func() int { return row.start + i }, p)
		}
	})
}
