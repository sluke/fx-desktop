package workspace

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

// referenceMentionAt is the original []rune implementation kept in tests as a
// differential oracle for the streaming UTF-8 MentionAt implementation.
func referenceMentionAt(text string, caret int) (query string, start, end int, ok bool) {
	if strings.IndexByte(text, '@') < 0 {
		return "", 0, 0, false
	}
	runes := []rune(text)
	if caret < 0 {
		caret = 0
	}
	if caret > len(runes) {
		caret = len(runes)
	}
	for i := 0; i < len(runes); {
		if runes[i] != '@' || (i > 0 && !MentionBreak(runes[i-1])) {
			i++
			continue
		}
		if i+1 < len(runes) && runes[i+1] == '"' {
			closeAt, closed := referenceQuotedEnd(runes, i+2)
			spanEnd := len(runes)
			if closed {
				spanEnd = closeAt
			}
			replaceEnd := spanEnd
			if closed {
				replaceEnd++
			}
			if caret > i && caret <= replaceEnd {
				contentEnd := caret
				if contentEnd < i+2 {
					contentEnd = i + 2
				}
				if contentEnd > spanEnd {
					contentEnd = spanEnd
				}
				return referenceUnescapeMention(runes[i+2 : contentEnd]), i, replaceEnd, true
			}
			if closed {
				i = closeAt + 1
			} else {
				i = len(runes)
			}
			continue
		}
		contentEnd := i + 1
		for contentEnd < len(runes) && !MentionEnd(runes[contentEnd]) {
			contentEnd++
		}
		if caret > i && caret <= contentEnd {
			return string(runes[i+1 : caret]), i, contentEnd, true
		}
		if contentEnd < len(runes) {
			i = contentEnd
		} else {
			i = len(runes)
		}
	}
	return "", 0, 0, false
}

func referenceMentionPaths(text string) []string {
	if strings.IndexByte(text, '@') < 0 {
		return nil
	}
	runes := []rune(text)
	var paths []string
	seen := map[string]bool{}
	for i := 0; i < len(runes); {
		if runes[i] != '@' || (i > 0 && !MentionBreak(runes[i-1])) {
			i++
			continue
		}
		var path string
		ok := true
		if i+1 < len(runes) && runes[i+1] == '"' {
			closeAt, closed := referenceQuotedEnd(runes, i+2)
			if !closed {
				i = len(runes)
				ok = false
			} else {
				path = referenceUnescapeMention(runes[i+2 : closeAt])
				i = closeAt + 1
			}
		} else {
			end := i + 1
			for end < len(runes) && !MentionEnd(runes[end]) {
				end++
			}
			path = TrimMention(string(runes[i+1 : end]))
			i = end
		}
		if !ok || path == "" || seen[path] {
			continue
		}
		seen[path] = true
		paths = append(paths, path)
	}
	return paths
}

func referenceQuotedEnd(runes []rune, start int) (int, bool) {
	for j := start; j < len(runes); j++ {
		if runes[j] == '\\' && j+1 < len(runes) {
			j++
			continue
		}
		if runes[j] == '"' {
			return j, true
		}
	}
	return len(runes), false
}

func referenceUnescapeMention(runes []rune) string {
	var b strings.Builder
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) {
			i++
			if runes[i] == 'x' && i+2 < len(runes) {
				value, err := strconv.ParseUint(string(runes[i+1:i+3]), 16, 8)
				if err == nil && value >= utf8.RuneSelf {
					b.WriteByte(byte(value))
					i += 2
					continue
				}
			}
			b.WriteRune(runes[i])
			continue
		}
		b.WriteRune(runes[i])
	}
	return b.String()
}

func TestMentionStreamingMatchesReferenceParser(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{name: "empty", text: ""},
		{name: "plain ascii", text: "no mention here at all"},
		{name: "bare at", text: "@"},
		{name: "at space", text: "@ "},
		{name: "double at", text: "@@foo.go"},
		{name: "simple", text: "look at @main.go now"},
		{name: "trailing mention", text: "look at @main.go"},
		{name: "email and mention", text: "mail a@b.com then @main.go"},
		{name: "chained at inside token", text: "check @a.go@b.go end"},
		{name: "delimiters", text: "(@a.go) [@b.go] {@c.go} <@d.go>,@e.go;@f.go:@g.go!@h.go?@i.go"},
		{name: "cjk and fullwidth punctuation", text: "请看@中文/主程序.go，还有（@测试.go）和「@docs/说明.md」；最后@末尾.go"},
		{name: "cjk directly before at", text: "中文@notmention 和 @real.go"},
		{name: "emoji before and inside", text: "🚀 @dir/🔥_test.go 👨‍👩‍👧‍👦 @a.go🎉@b.go"},
		{name: "quoted simple", text: `read @"dir with spaces/main.go" then @other.go`},
		{name: "quoted empty", text: `read @"" next`},
		{name: "quoted lone open", text: `read @"`},
		{name: "quoted unclosed with later at", text: `read @"unclosed @later.go`},
		{name: "quoted contains at", text: `read @"foo @bar.go" and @baz.go`},
		{name: "quoted escapes", text: `read @"a\"b\\c\中\x80\xff\xFF\x7f\x0a\xzz\x中\xa" end`},
		{name: "quoted trailing backslash unclosed", text: `read @"abc\`},
		{name: "quoted trailing escaped quote unclosed", text: `read @"abc\"`},
		{name: "invalid utf8 before at", text: "\xff@main.go and \xe4\xb8@second.go"},
		{name: "invalid utf8 inside unquoted", text: "see @bad\xffname.go then @ok.go"},
		{name: "invalid utf8 inside quoted", text: "see @\"bad\xff\\xffname.go\" then @ok.go"},
		{name: "pasted multi-mention log", text: "line1\n错误：@internal/app/chat.go，详情见 @\"my docs/设计 (1).md\"。\ncc user@example.com\n🔥 @README.md @README.md"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPaths := MentionPaths(tc.text)
			wantPaths := referenceMentionPaths(tc.text)
			if !slices.Equal(gotPaths, wantPaths) {
				t.Fatalf("MentionPaths(%q) = %#v, want %#v", tc.text, gotPaths, wantPaths)
			}

			n := utf8.RuneCountInString(tc.text)
			carets := make([]int, 0, n+6)
			carets = append(carets, -10, -1)
			for c := 0; c <= n; c++ {
				carets = append(carets, c)
			}
			carets = append(carets, n+1, n+10, len(tc.text)+100)

			for _, caret := range carets {
				gq, gs, ge, gok := MentionAt(tc.text, caret)
				wq, ws, we, wok := referenceMentionAt(tc.text, caret)
				if gq != wq || gs != ws || ge != we || gok != wok {
					t.Fatalf("MentionAt(%q, %d) = (%q, %d, %d, %v), want (%q, %d, %d, %v)",
						tc.text, caret, gq, gs, ge, gok, wq, ws, we, wok)
				}
			}
		})
	}
}

func TestMentionReturnedStringsDoNotPinLargeDraft(t *testing.T) {
	draft := strings.Repeat("plain line\n", 95_000) + "@main.go and @\"space name.go\""
	draftStart := uintptr(unsafe.Pointer(unsafe.StringData(draft)))
	draftEnd := draftStart + uintptr(len(draft))

	assertNotPinned := func(label, s string) {
		t.Helper()
		if len(s) == 0 {
			return
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		if ptr >= draftStart && ptr < draftEnd {
			t.Fatalf("%s (%q) points inside large draft backing buffer", label, s)
		}
	}

	// Unquoted mention query.
	unquotedCaret := utf8.RuneCountInString(strings.Repeat("plain line\n", 95_000) + "@main.go")
	q, _, _, ok := MentionAt(draft, unquotedCaret)
	if !ok || q != "main.go" {
		t.Fatalf("unquoted MentionAt = (%q, %v), want (main.go, true)", q, ok)
	}
	assertNotPinned("unquoted MentionAt query", q)

	// Quoted mention query without escapes.
	quotedCaret := utf8.RuneCountInString(draft)
	q2, _, _, ok := MentionAt(draft, quotedCaret)
	if !ok || q2 != "space name.go" {
		t.Fatalf("quoted MentionAt = (%q, %v), want (space name.go, true)", q2, ok)
	}
	assertNotPinned("quoted MentionAt query", q2)

	// MentionPaths results.
	paths := MentionPaths(draft)
	if !slices.Equal(paths, []string{"main.go", "space name.go"}) {
		t.Fatalf("MentionPaths = %#v", paths)
	}
	for i, p := range paths {
		assertNotPinned(fmt.Sprintf("MentionPaths[%d]", i), p)
	}
}

func TestMentionZeroAllocFastPaths(t *testing.T) {
	draft := strings.Repeat("plain log line without mention\n", 33_000)
	caret := len(draft)

	if allocs := testing.AllocsPerRun(20, func() {
		_, _, _, _ = MentionAt(draft, caret)
	}); allocs != 0 {
		t.Fatalf("MentionAt without '@' allocated %.1f times, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(20, func() {
		_ = MentionPaths(draft)
	}); allocs != 0 {
		t.Fatalf("MentionPaths without '@' allocated %.1f times, want 0", allocs)
	}

	withAt := draft + "@main.go"
	if allocs := testing.AllocsPerRun(20, func() {
		_, _, _, _ = MentionAt(withAt, 0)
	}); allocs != 0 {
		t.Fatalf("MentionAt with caret=0 allocated %.1f times, want 0", allocs)
	}
}

func BenchmarkMentionAtLargeDraft(b *testing.B) {
	for _, tc := range []struct {
		name string
		unit string
	}{
		{name: "ASCII", unit: "plain line of text without mentions.\n"},
		{name: "CJK", unit: "这是一段用来测试长草稿的中文文本，末尾带有一个文件提及。\n"},
	} {
		for _, size := range []int{4 << 10, 64 << 10, 1 << 20} {
			draft := strings.Repeat(tc.unit, size/len(tc.unit)+1) + "@main.go"
			caret := utf8.RuneCountInString(draft)
			b.Run(fmt.Sprintf("%s/%dKiB", tc.name, size>>10), func(b *testing.B) {
				b.SetBytes(int64(len(draft)))
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					q, _, _, ok := MentionAt(draft, caret)
					if !ok || q != "main.go" {
						b.Fatalf("MentionAt = (%q, %v)", q, ok)
					}
				}
			})
		}
	}
}

func BenchmarkMentionPathsLargeDraft(b *testing.B) {
	draft := strings.Repeat("plain line of text without mentions.\n", (1<<20)/37+1) + "@main.go"
	b.SetBytes(int64(len(draft)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		paths := MentionPaths(draft)
		if len(paths) != 1 || paths[0] != "main.go" {
			b.Fatalf("MentionPaths = %#v", paths)
		}
	}
}
