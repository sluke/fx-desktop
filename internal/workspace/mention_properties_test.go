package workspace

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzMentionRoundTrip(f *testing.F) {
	f.Add("main.go", "docs/with space.md")
	f.Add("名称，带标点。", "it's\\quoted\"")
	f.Add("a.", "a")
	f.Add(" @file ", " @file ")
	f.Add("bad\xff name", "bad� name")
	f.Add("\x80\xff", "\\x80\\xff")
	f.Add("prefix/\xe2\x98", "prefix/☃")
	f.Fuzz(func(t *testing.T, first, second string) {
		for _, path := range []string{first, second} {
			if path == "" || len(path) > 1024 || strings.IndexByte(path, 0) >= 0 {
				t.Skip()
			}
			formatted := FormatMention(path)
			if !utf8.ValidString(formatted) {
				t.Fatalf("formatted mention is invalid UTF-8: %q", formatted)
			}
			token := strings.TrimSuffix(formatted, " ")
			caret := utf8.RuneCountInString(token)
			query, start, end, ok := MentionAt(formatted, caret)
			if !ok || query != path || start != 0 || end != caret {
				t.Fatalf("caret at token end: got (%q,%d,%d,%v) for %q", query, start, end, ok, path)
			}
			if strings.HasPrefix(token, `@"`) && len(MentionPaths(token[:len(token)-1])) != 0 {
				t.Fatal("an unfinished quote attached a file")
			}
		}
		want := []string{first}
		if first != second {
			want = append(want, second)
		}
		draft := "Read " + FormatMention(first) + FormatMention(second) + FormatMention(first) + "please."
		if got := MentionPaths(draft); !slices.Equal(got, want) {
			t.Fatalf("got %q from %q, want %q", got, draft, want)
		}
	})
}
