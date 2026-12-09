package chrome

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	workspaceread "fx-desktop/internal/workspace/read"
)

// referenceMentionInsertion mirrors the historical []rune implementation so
// edge-case equivalence (clamping, invalid UTF-8 replacement, caret position)
// is verified byte-for-byte.
func referenceMentionInsertion(text string, start, end int, path string) (string, int) {
	runes := []rune(text)
	start = min(max(start, 0), len(runes))
	end = min(max(end, start), len(runes))
	token := mentionText(path)
	out := string(runes[:start]) + token + string(runes[end:])
	caret := start + len([]rune(token))
	return out, caret
}

func TestMentionInsertionMatchesReferenceAcrossEdgeCases(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		start, end int
		path       string
	}{
		{name: "cjk_middle", text: "请看 @设 还有后面的中文", start: 3, end: 5, path: "文档/设计说明.md"},
		{name: "emoji_4byte", text: "check 🚀 @ma and 🎉✨ end", start: 8, end: 11, path: "src/🚀_main.go"},
		{name: "quoted_spaces_and_quotes", text: `read @"old file.go" and @second`, start: 5, end: 19, path: `dir/my "quoted" \ file.go`},
		{name: "unclosed_quote", text: `open @"partial name`, start: 5, end: 19, path: `my file.go`},
		{name: "multiple_mentions_first", text: "@first and @second and @third", start: 0, end: 6, path: "a.go"},
		{name: "multiple_mentions_middle", text: "@first and @second and @third", start: 11, end: 18, path: "b.go"},
		{name: "multiple_mentions_last", text: "@first and @third", start: 11, end: 17, path: "c.go"},
		{name: "negative_start", text: "hello @x", start: -5, end: 2, path: "main.go"},
		{name: "end_before_start", text: "hello @x", start: 4, end: 1, path: "main.go"},
		{name: "start_past_end", text: "hello", start: 99, end: 120, path: "main.go"},
		{name: "end_past_end", text: "look @a", start: 5, end: 99, path: "b.go"},
		{name: "invalid_utf8_prefix", text: "bad\xff\xfe@ma tail", start: 5, end: 8, path: "main.go"},
		{name: "invalid_utf8_suffix", text: "ok @ma tail\x80\xffend", start: 3, end: 6, path: "main.go"},
		{name: "invalid_utf8_replaced", text: "ok @\xff\xfe tail", start: 3, end: 6, path: "main.go"},
		{name: "invalid_utf8_everywhere", text: "\xff中@a\x80文\xfe", start: 2, end: 4, path: "新 文件.go"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wantText, wantCaret := referenceMentionInsertion(tc.text, tc.start, tc.end, tc.path)
			gotText, gotCaret := mentionInsertionWithCaret(tc.text, tc.start, tc.end, tc.path)
			if gotText != wantText {
				t.Fatalf("text = %q, want %q", gotText, wantText)
			}
			if gotCaret != wantCaret {
				t.Fatalf("caret = %d, want %d", gotCaret, wantCaret)
			}
			if plain := mentionInsertion(tc.text, tc.start, tc.end, tc.path); plain != wantText {
				t.Fatalf("mentionInsertion = %q, want %q", plain, wantText)
			}
		})
	}
}

func TestAcceptMentionUpdatesDraftCaretFocusAndResolves(t *testing.T) {
	root := t.TempDir()
	files := []string{
		`文档/设计 说明.md`,
		`emoji_🚀_"quoted".go`,
	}
	for _, rel := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("payload:"+rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	state := ConversationState{}
	editedCount := 0
	h := ConversationHost{
		Ready:      true,
		CanMention: true,
		MentionFiles: []MentionFile{
			{Path: files[0], Name: filepath.Base(files[0]), Dir: "文档"},
			{Path: files[1], Name: filepath.Base(files[1])},
		},
		DraftEdited: func() { editedCount++ },
	}
	ts := ui.NewTester(func() { Conversation(&state, h) }, float32(900), float32(800))
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}

	// First mention with CJK + spaces, accepted via click (which tests focus restoration).
	ts.Type("请阅读 @设计")
	if !state.MentionOpen {
		t.Fatal("picker did not open for CJK mention")
	}
	beforeEdits := editedCount
	if err := ts.Click(filepath.Base(files[0])); err != nil {
		t.Fatal(err)
	}
	if editedCount <= beforeEdits {
		t.Fatal("acceptMention did not invoke DraftEdited")
	}
	if state.MentionOpen {
		t.Fatal("picker stayed open after acceptMention")
	}

	// Typing immediately after clicking proves focus and caret were restored.
	ts.Type("和 @emoji")
	if !state.MentionOpen {
		t.Fatal("picker did not open for second mention after focus restoration")
	}
	ts.Key(0, ui.KeyEnter)
	ts.Type("结束")

	want := "请阅读 " + mentionText(files[0]) + "和 " + mentionText(files[1]) + "结束"
	if state.Draft != want {
		t.Fatalf("draft = %q, want %q", state.Draft, want)
	}

	resolved, err := workspaceread.Resolve(context.Background(), root, state.Draft)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("resolved %d mentions, want 2: %+v", len(resolved), resolved)
	}
	for i, wantPath := range files {
		if resolved[i].Path != wantPath || resolved[i].Text != "payload:"+wantPath {
			t.Fatalf("resolved[%d] = %+v, want path=%q payload=%q", i, resolved[i], wantPath, "payload:"+wantPath)
		}
	}
}

func BenchmarkMentionInsertionLargeDraft(b *testing.B) {
	for _, kind := range []struct {
		name string
		unit string
	}{
		{name: "ASCII", unit: "draft text without mentions\n"},
		{name: "CJK", unit: "这是一段包含中文字符的长草稿文本\n"},
	} {
		for _, size := range []int{64 << 10, 1 << 20} {
			half := strings.Repeat(kind.unit, (size/2)/len(kind.unit))
			draft := half + "@con" + half
			start := len([]rune(half))
			end := start + len([]rune("@con"))
			b.Run(fmt.Sprintf("%s/%dKiB", kind.name, size>>10), func(b *testing.B) {
				b.ReportAllocs()
				var out string
				var caret int
				for i := 0; i < b.N; i++ {
					out, caret = mentionInsertionWithCaret(draft, start, end, "internal/app/chrome/console.go")
				}
				_, _ = out, caret
			})
		}
	}
}
