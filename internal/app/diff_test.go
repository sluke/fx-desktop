package app

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
)

func kinds(lines []chrome.DiffLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Kind
	}
	return out
}

func TestLineDiffClassifiesLines(t *testing.T) {
	got := lineDiff("a\nb\nc\n", "a\nB\nc\n")
	want := []chrome.DiffLine{
		{Kind: chrome.DiffContext, Text: "a"},
		{Kind: chrome.DiffDel, Text: "b"},
		{Kind: chrome.DiffAdd, Text: "B"},
		{Kind: chrome.DiffContext, Text: "c"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A trailing newline is not a line: "a\n" and "a" must compare equal, or
// every single-line edit would show a spurious removed blank line.
func TestLineDiffIgnoresTrailingNewline(t *testing.T) {
	got := lineDiff("a\n", "a")
	if len(got) != 1 || got[0].Kind != chrome.DiffContext {
		t.Fatalf("a trailing newline should not produce a change: %+v", got)
	}
}

func TestLineDiffNewFileIsAllAdds(t *testing.T) {
	got := lineDiff("", "one\ntwo\n")
	for _, l := range got {
		if l.Kind != chrome.DiffAdd {
			t.Fatalf("a new file should only add lines: %+v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("want 2 added lines, got %+v", got)
	}
}

func TestLineDiffDeletedFileIsAllRemovals(t *testing.T) {
	got := lineDiff("one\ntwo\n", "")
	for _, l := range got {
		if l.Kind != chrome.DiffDel {
			t.Fatalf("a deleted file should only remove lines: %+v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("want 2 removed lines, got %+v", got)
	}
}

func TestLineDiffIdenticalTextIsAllContext(t *testing.T) {
	got := lineDiff("same\nlines", "same\nlines")
	for _, l := range got {
		if l.Kind != chrome.DiffContext {
			t.Fatalf("identical text should be all context: %+v", got)
		}
	}
}

// A file too large to compare must degrade loudly rather than lie: it
// reports the new text as added and never claims a context line it did not
// actually match.
func TestLineDiffDegradesOnHugeInput(t *testing.T) {
	big := strings.Repeat("line\n", maxDiffLines+10)
	got := lineDiff(big, big+"extra\n")
	if len(got) == 0 {
		t.Fatal("degraded diff should still show the new text")
	}
	for _, l := range got {
		if l.Kind != chrome.DiffAdd {
			t.Fatalf("a degraded diff must not claim context: %+v", l)
		}
	}
}

func TestToolContentKeepsDiffStructured(t *testing.T) {
	raw := []byte(`[
		{"type":"content","content":{"type":"text","text":"Applied 1 edit"}},
		{"type":"diff","path":"a.go","oldText":"one\ntwo\n","newText":"one\nTWO\n"}
	]`)
	text, diff := toolContent(raw)
	if text != "Applied 1 edit" {
		t.Fatalf("text = %q", text)
	}
	if diff == nil {
		t.Fatal("a diff block must not be flattened into text")
	}
	if diff.Path != "a.go" {
		t.Fatalf("path = %q", diff.Path)
	}
	if got := kinds(diff.Lines); len(got) != 3 || got[1] != chrome.DiffDel || got[2] != chrome.DiffAdd {
		t.Fatalf("diff lines = %v (%+v)", got, diff.Lines)
	}
	if strings.Contains(text, "TWO") {
		t.Fatalf("the diff leaked back into the collapsed text: %q", text)
	}
}

func TestToolContentMultiFilePathMarkersAndOrder(t *testing.T) {
	t.Run("A_B_A_marks_return_to_first_file", func(t *testing.T) {
		raw := []byte(`[
			{"type":"content","content":{"type":"text","text":"step 1"}},
			{"type":"diff","path":"a.go","newText":"A1"},
			{"type":"content","content":{"type":"text","text":"step 2"}},
			{"type":"diff","path":"b.go","oldText":"B_old","newText":"B_new"},
			{"type":"diff","path":"a.go","newText":"A2"}
		]`)
		text, diff := toolContent(raw)
		if text != "step 1\nstep 2" {
			t.Fatalf("text = %q", text)
		}
		if diff == nil || diff.Path != "a.go" || diff.Truncated || diff.ComparisonSkipped {
			t.Fatalf("diff header = %+v", diff)
		}
		want := []chrome.DiffLine{
			{Kind: chrome.DiffAdd, Text: "A1"},
			{Kind: chrome.DiffContext, Text: "b.go"},
			{Kind: chrome.DiffDel, Text: "B_old"},
			{Kind: chrome.DiffAdd, Text: "B_new"},
			{Kind: chrome.DiffContext, Text: "a.go"},
			{Kind: chrome.DiffAdd, Text: "A2"},
		}
		if len(diff.Lines) != len(want) {
			t.Fatalf("lines = %+v, want %+v", diff.Lines, want)
		}
		for i := range want {
			if diff.Lines[i] != want[i] {
				t.Fatalf("line[%d] = %+v, want %+v", i, diff.Lines[i], want[i])
			}
		}
	})

	t.Run("A_B_B_does_not_repeat_marker", func(t *testing.T) {
		raw := []byte(`[
			{"type":"diff","path":"a.go","newText":"A1"},
			{"type":"diff","path":"b.go","newText":"B1"},
			{"type":"diff","path":"b.go","newText":"B2"}
		]`)
		_, diff := toolContent(raw)
		want := []chrome.DiffLine{
			{Kind: chrome.DiffAdd, Text: "A1"},
			{Kind: chrome.DiffContext, Text: "b.go"},
			{Kind: chrome.DiffAdd, Text: "B1"},
			{Kind: chrome.DiffAdd, Text: "B2"},
		}
		if diff == nil || diff.Path != "a.go" || len(diff.Lines) != len(want) {
			t.Fatalf("diff = %+v, want %+v", diff, want)
		}
		for i := range want {
			if diff.Lines[i] != want[i] {
				t.Fatalf("line[%d] = %+v, want %+v", i, diff.Lines[i], want[i])
			}
		}
	})

	t.Run("single_file_repeated_has_no_marker", func(t *testing.T) {
		raw := []byte(`[
			{"type":"diff","path":"a.go","newText":"A1"},
			{"type":"diff","path":"a.go","newText":"A2"}
		]`)
		_, diff := toolContent(raw)
		if diff == nil || diff.Path != "a.go" || len(diff.Lines) != 2 || diff.Lines[0].Text != "A1" || diff.Lines[1].Text != "A2" {
			t.Fatalf("single file diff = %+v", diff)
		}
	})

	t.Run("empty_path_combinations", func(t *testing.T) {
		// Only empty path.
		_, d0 := toolContent([]byte(`[{"type":"diff","path":"","newText":"U1"}]`))
		if d0 == nil || d0.Path != "" || len(d0.Lines) != 1 || d0.Lines[0].Text != "U1" {
			t.Fatalf("empty only = %+v", d0)
		}
		// Empty -> a.go sets header and marks where a.go begins.
		_, d1 := toolContent([]byte(`[{"type":"diff","path":"","newText":"U1"},{"type":"diff","path":"a.go","newText":"A1"}]`))
		if d1 == nil || d1.Path != "a.go" || len(d1.Lines) != 3 || d1.Lines[0].Text != "U1" || d1.Lines[1] != (chrome.DiffLine{Kind: chrome.DiffContext, Text: "a.go"}) || d1.Lines[2].Text != "A1" {
			t.Fatalf("empty->a.go = %+v", d1)
		}
		// a.go -> empty -> a.go re-marks a.go after pathless block.
		_, d2 := toolContent([]byte(`[{"type":"diff","path":"a.go","newText":"A1"},{"type":"diff","path":"","newText":"U"},{"type":"diff","path":"a.go","newText":"A2"}]`))
		if d2 == nil || d2.Path != "a.go" || len(d2.Lines) != 4 || d2.Lines[1].Text != "U" || d2.Lines[2] != (chrome.DiffLine{Kind: chrome.DiffContext, Text: "a.go"}) || d2.Lines[3].Text != "A2" {
			t.Fatalf("a.go->empty->a.go = %+v", d2)
		}
	})
}

func TestToolContentDiffBudgetsAndPreview(t *testing.T) {
	t.Run("eight_blocks_fit_ninth_truncates", func(t *testing.T) {
		var b strings.Builder
		b.WriteByte('[')
		for i := range 8 {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"type":"diff","path":"a.go","newText":"L"}`)
		}
		b.WriteByte(']')
		_, d8 := toolContent([]byte(b.String()))
		if d8 == nil || d8.Truncated || len(d8.Lines) != 8 {
			t.Fatalf("8 blocks: %+v", d8)
		}
		raw9 := b.String()[:b.Len()-1] + `,{"type":"diff","path":"b.go","newText":"L9"}]`
		_, d9 := toolContent([]byte(raw9))
		if d9 == nil || !d9.Truncated || len(d9.Lines) != 8 {
			t.Fatalf("9 blocks: truncated=%v len=%d", d9.Truncated, len(d9.Lines))
		}
	})

	t.Run("4000_line_budget_with_one_slot_remaining_on_path_switch", func(t *testing.T) {
		// 3998 lines in a.go + marker "b.go" + 1 line in b.go = 4000 exact, not truncated.
		text3998 := strings.Repeat("a\n", maxDiffLines-2)
		rawExact := `[{"type":"diff","path":"a.go","newText":"` + strings.ReplaceAll(text3998, "\n", `\n`) + `"},{"type":"diff","path":"b.go","newText":"B"}]`
		_, dExact := toolContent([]byte(rawExact))
		if dExact == nil || dExact.Truncated || len(dExact.Lines) != maxDiffLines || dExact.Lines[maxDiffLines-2] != (chrome.DiffLine{Kind: chrome.DiffContext, Text: "b.go"}) || dExact.Lines[maxDiffLines-1].Text != "B" {
			t.Fatalf("exact 4000 with marker: truncated=%v len=%d", dExact.Truncated, len(dExact.Lines))
		}

		// 3999 lines in a.go + path switch to b.go (only 1 slot left) must mark Truncated,
		// avoid an orphan marker, and preserve block order by not letting a later a.go jump ahead.
		text3999 := strings.Repeat("a\n", maxDiffLines-1)
		rawOneSlot := `[{"type":"diff","path":"a.go","newText":"` + strings.ReplaceAll(text3999, "\n", `\n`) + `"},{"type":"diff","path":"b.go","newText":"B"},{"type":"diff","path":"a.go","newText":"A2"}]`
		_, dOne := toolContent([]byte(rawOneSlot))
		if dOne == nil || !dOne.Truncated || len(dOne.Lines) != maxDiffLines-1 {
			t.Fatalf("one slot remaining on switch: truncated=%v len=%d", dOne.Truncated, len(dOne.Lines))
		}
		if dOne.Lines[len(dOne.Lines)-1].Text == "b.go" || dOne.Lines[len(dOne.Lines)-1].Text == "A2" {
			t.Fatalf("orphan marker or out-of-order block emitted: last=%+v", dOne.Lines[len(dOne.Lines)-1])
		}

		// 3999 lines in a.go + same-path a.go (no marker needed) fits in 4000 without truncation.
		rawSame := `[{"type":"diff","path":"a.go","newText":"` + strings.ReplaceAll(text3999, "\n", `\n`) + `"},{"type":"diff","path":"a.go","newText":"A2"}]`
		_, dSame := toolContent([]byte(rawSame))
		if dSame == nil || dSame.Truncated || len(dSame.Lines) != maxDiffLines || dSame.Lines[maxDiffLines-1].Text != "A2" {
			t.Fatalf("same path 4000: truncated=%v len=%d", dSame.Truncated, len(dSame.Lines))
		}
	})

	t.Run("comparison_skipped_sets_preview_flag", func(t *testing.T) {
		huge := strings.Repeat("x\n", maxDiffLines+5)
		raw := `[{"type":"diff","path":"a.go","newText":"A1"},{"type":"diff","path":"big.go","oldText":"` + strings.ReplaceAll(huge, "\n", `\n`) + `","newText":"` + strings.ReplaceAll(huge+"y\n", "\n", `\n`) + `"}]`
		_, d := toolContent([]byte(raw))
		if d == nil || !d.ComparisonSkipped || !d.Truncated {
			t.Fatalf("expected ComparisonSkipped and Truncated, got %+v", d)
		}
	})
}

func legacyToolContentText(texts []string) string {
	var out strings.Builder
	for _, s := range texts {
		out.WriteString(s)
		out.WriteByte('\n')
	}
	return truncateText(strings.TrimSpace(out.String()), maxToolContentTextBytes)
}

func marshalTextBlocks(t *testing.T, texts ...string) []byte {
	t.Helper()
	blocks := make([]map[string]any, len(texts))
	for i, s := range texts {
		blocks[i] = map[string]any{
			"type":    "content",
			"content": map[string]string{"type": "text", "text": s},
		}
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestToolContentBoundedTextEquivalenceAndEdgeCases(t *testing.T) {
	const limit = maxToolContentTextBytes
	cases := []struct {
		name   string
		blocks []string
	}{
		{"all_whitespace_single", []string{"  \t\r\n    "}},
		{"all_whitespace_multi", []string{"   ", "\t\n", " "}},
		{"super_long_trailing_whitespace", []string{"a" + strings.Repeat(" ", limit+64*1024)}},
		{"super_long_trailing_whitespace_multi", []string{"a", strings.Repeat(" \t", limit), "\n  "}},
		{"super_long_leading_whitespace", []string{strings.Repeat(" ", limit+64*1024) + "hello"}},
		{"super_long_middle_whitespace_truncates", []string{"a" + strings.Repeat(" ", limit+64*1024), "b"}},
		{"exact_limit_ascii", []string{strings.Repeat("a", limit)}},
		{"exact_limit_with_trailing_spaces", []string{strings.Repeat("a", limit) + "   \n\t"}},
		{"exact_limit_plus_second_block", []string{strings.Repeat("a", limit), "x"}},
		{"empty_block_between_text", []string{"a", "", "b"}},
		{"utf8_3byte_before_limit", []string{strings.Repeat("a", limit-3) + "中" + "   "}},
		{"utf8_3byte_straddling_limit_minus_2", []string{strings.Repeat("a", limit-2) + "中"}},
		{"utf8_3byte_straddling_limit_minus_1", []string{strings.Repeat("a", limit-1) + "中"}},
		{"utf8_3byte_after_limit", []string{strings.Repeat("a", limit) + "中"}},
		{"utf8_4byte_straddling_limit_minus_3", []string{strings.Repeat("a", limit-3) + "😀"}},
		{"utf8_4byte_straddling_limit_minus_2", []string{strings.Repeat("a", limit-2) + "😀"}},
		{"utf8_4byte_straddling_limit_minus_1", []string{strings.Repeat("a", limit-1) + "😀"}},
		{"multi_block_over_limit_utf8", []string{strings.Repeat("a", limit-10), "12345678中🎉", strings.Repeat("z", 1024)}},
		{"single_block_huge_payload", []string{strings.Repeat("a", 512*1024)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := marshalTextBlocks(t, tc.blocks...)
			got, diff := toolContent(raw)
			want := legacyToolContentText(tc.blocks)
			if diff != nil {
				t.Fatalf("unexpected diff: %+v", diff)
			}
			if got != want {
				t.Fatalf("mismatch (len got=%d want=%d):\n got tail=%q\nwant tail=%q",
					len(got), len(want),
					got[max(0, len(got)-40):], want[max(0, len(want)-40):])
			}
		})
	}

	t.Run("mixed_huge_text_still_processes_trailing_diff", func(t *testing.T) {
		blocks := []map[string]any{
			{"type": "content", "content": map[string]string{"type": "text", "text": strings.Repeat("a", 256*1024)}},
			{"type": "diff", "path": "a.go", "oldText": "old\n", "newText": "new\n"},
			{"type": "content", "content": map[string]string{"type": "text", "text": strings.Repeat("b", 256*1024)}},
			{"type": "diff", "path": "b.go", "oldText": "", "newText": "added\n"},
		}
		raw, err := json.Marshal(blocks)
		if err != nil {
			t.Fatal(err)
		}
		gotText, gotDiff := toolContent(raw)
		wantText := truncateText(strings.Repeat("a", 256*1024), limit)
		if gotText != wantText {
			t.Fatalf("text mismatch: len got=%d want=%d", len(gotText), len(wantText))
		}
		if gotDiff == nil || gotDiff.Path != "a.go" {
			t.Fatalf("expected trailing diffs to be preserved, got %+v", gotDiff)
		}
		foundB := false
		for _, l := range gotDiff.Lines {
			if l.Kind == chrome.DiffContext && l.Text == "b.go" {
				foundB = true
			}
		}
		if !foundB {
			t.Fatalf("expected b.go diff marker after huge text blocks, got %+v", gotDiff.Lines)
		}
	})
}

func TestChatToolEventShellResultAndCloseRace(t *testing.T) {
	t.Run("shell_envelope_still_parsed_outside_lock", func(t *testing.T) {
		c := &chatSession{sessionID: "s", byID: map[string]int{}}
		envelope := `{"session_id":"sh1","backend":"pty","output_truncated":true,"output_delta":"line1\nline2"}`
		contentRaw := marshalTextBlocks(t, envelope)
		p := acp.Packet{
			Method: "session/update",
			Params: []byte(`{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"sh1","name":"shell","title":"Run tests","status":"completed","rawInput":{"command":"go test ./..."},"content":` + string(contentRaw) + `}}`),
		}
		c.event(p)
		snap := c.snapshot()
		if len(snap.Messages) != 1 {
			t.Fatalf("expected 1 message, got %d", len(snap.Messages))
		}
		m := snap.Messages[0]
		if m.Command != "go test ./..." || m.Shell == nil || !m.Shell.Truncated {
			t.Fatalf("shell metadata lost: cmd=%q shell=%+v", m.Command, m.Shell)
		}
		if m.Text != "line1\nline2" {
			t.Fatalf("unexpected shell text: %q", m.Text)
		}
	})

	t.Run("close_race_with_large_tool_updates", func(t *testing.T) {
		hugeRaw := marshalTextBlocks(t, strings.Repeat("x", 512*1024))
		p := acp.Packet{
			Method: "session/update",
			Params: []byte(`{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","content":` + string(hugeRaw) + `}}`),
		}
		for range 16 {
			c := newTestChatSession("s")
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				c.event(p)
			}()
			go func() {
				defer wg.Done()
				c.Close()
			}()
			wg.Wait()
			// An event arriving after Close must never append or mutate rows.
			before := len(c.snapshot().Messages)
			c.event(p)
			after := len(c.snapshot().Messages)
			if after != before {
				t.Fatalf("event after Close mutated messages: before=%d after=%d", before, after)
			}
		}
	})
}

func newTestChatSession(sessionID string) *chatSession {
	return &chatSession{
		sessionID:   sessionID,
		byID:        map[string]int{},
		cancel:      func() {},
		processDone: make(chan struct{}),
		closedDone:  make(chan struct{}),
	}
}
