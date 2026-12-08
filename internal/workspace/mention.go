// Package workspace owns the project's own facts: the files it holds, the
// references a message names, the changes git reports and the line
// classification a diff needs. It knows nothing about windows, palettes or
// MyGo; the app maps its data into the UI's presentation types.
package workspace

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// File is one file the @ picker can offer. Path is what a mention writes into
// the message — the project path, the way fx's own picker writes it; Name and
// Dir are what a row shows.
type File struct {
	Path string
	Name string
	Dir  string
	// LowerName and LowerPath are Name and Path folded once, when the project
	// is listed, so a frame does not fold the whole project again.
	LowerName string
	LowerPath string
}

// Mention is one file a message names with @path: the workspace path as
// written, the absolute path fx is told, and the bytes it is given. The
// content rides in the block because that is where fx reads it from.
type Mention struct {
	Path string
	Abs  string
	Text string
}

// Mentions are held to fx's own sizes, so a file a message attaches is no
// larger than the project instructions fx reads itself: 64 KiB for one file,
// 128 KiB for all of them together. A file over that is refused where it names
// the message, rather than sent as a mention that carries a truncation nobody
// asked for.
const (
	MaxMentionBytes      = 64 * 1024
	MaxMentionTotalBytes = 128 * 1024
)

// MentionBreak reports whether a rune leaves an @ opening a word: the space
// between words, or the punctuation a sentence wraps a name in.
func MentionBreak(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("([{\"'"+wideOpeners+widePunctuation, r)
}

// Full-width punctuation ends and opens a mention the way its ASCII form
// does. CJK prose puts no space around it, so "@main.go，谢谢" used to name a
// file called "main.go，谢谢": nothing was attached and nothing was refused.
// A file whose name really contains one of these is written quoted by
// FormatMention, like any other name with punctuation in it.
const (
	wideOpeners     = "（【「『《〈“‘"
	wideClosers     = "）】」』》〉”’"
	widePunctuation = "，。、；：！？"
)

// MentionEnd reports whether a rune ends the path a mention names.
func MentionEnd(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(",;:)]}\"'"+wideClosers+widePunctuation, r)
}

// TrimMention drops the punctuation a sentence leaves on the end of a name:
// "@main.go," names main.go. Only the end is touched, so a name with dots in
// it keeps them.
func TrimMention(path string) string { return strings.TrimRight(path, ".,;:!?") }

// FormatMention writes a path the way MentionPaths reads it back. A name made
// of ordinary path characters stays `@main.go`. A name that contains a space,
// punctuation, a quote or a backslash is quoted. Inside the quotes,
// invalid UTF-8 bytes are escaped as \xHH. The trailing space ends the token.
// This is the GUI's own contract for round-tripping a path through a draft; it
// does not claim the fx TUI accepts the same spelling.
func FormatMention(path string) string {
	if path != "" && !mentionNeedsQuotes(path) {
		return "@" + path + " "
	}
	var b strings.Builder
	b.WriteString(`@"`)
	writeMentionPath(&b, path)
	b.WriteString(`" `)
	return b.String()
}

// MentionLabel makes a filename safe to show and search in the picker while
// File.Path retains the original bytes for insertion and file I/O.
func MentionLabel(path string) string {
	if utf8.ValidString(path) {
		return path
	}
	var b strings.Builder
	writeMentionPath(&b, path)
	return b.String()
}

func writeMentionPath(b *strings.Builder, path string) {
	const hex = "0123456789abcdef"
	for len(path) > 0 {
		r, size := utf8.DecodeRuneInString(path)
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteString("\\x")
			b.WriteByte(hex[path[0]>>4])
			b.WriteByte(hex[path[0]&15])
		case r == '\\' || r == '"':
			b.WriteByte('\\')
			b.WriteString(path[:size])
		default:
			b.WriteString(path[:size])
		}
		path = path[size:]
	}
}

func mentionNeedsQuotes(path string) bool {
	if !utf8.ValidString(path) || TrimMention(path) != path {
		return true
	}
	for _, r := range path {
		if r == '"' || r == '\\' || r == '@' || MentionEnd(r) {
			return true
		}
	}
	return false
}

// MentionPaths lists the paths a message names with @path, in the order they
// appear and without repeats. The picker and the sender must read a message the
// same way, so the rule lives here, once. A simple mention ends at whitespace
// or punctuation. A quoted mention is `@"..."`, and only a closed quote is a
// path: an unclosed quote is still being typed and must not fall back to the
// file named by its prefix. The same path named twice is read once.
func MentionPaths(text string) []string {
	if strings.IndexByte(text, '@') < 0 {
		return nil
	}
	runes := []rune(text)
	var paths []string
	seen := map[string]bool{}
	for i := 0; i < len(runes); {
		path, next, ok := mentionSpan(runes, i)
		if next <= i {
			i++
			continue
		}
		i = next
		if !ok || path == "" || seen[path] {
			continue
		}
		seen[path] = true
		paths = append(paths, path)
	}
	return paths
}

// MentionAt reads the mention the caret is inside, using rune offsets. The
// returned range covers the whole token, while the query ends at the caret.
// A quoted mention decodes escapes into the query.
func MentionAt(text string, caret int) (query string, start, end int, ok bool) {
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
			closeAt, closed := quotedEnd(runes, i+2)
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
				return unescapeMention(runes[i+2 : contentEnd]), i, replaceEnd, true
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
		// A caret sitting on the delimiter still belongs to the mention: the
		// path is everything before that rune, and the delimiter stays in
		// the draft. A caret past the delimiter is the next word.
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

// mentionSpan parses the mention that starts at i, when one does. next is the
// rune index to resume from. ok is false for an unclosed quote.
func mentionSpan(runes []rune, i int) (path string, next int, ok bool) {
	if i >= len(runes) || runes[i] != '@' || (i > 0 && !MentionBreak(runes[i-1])) {
		return "", i + 1, false
	}
	if i+1 < len(runes) && runes[i+1] == '"' {
		closeAt, closed := quotedEnd(runes, i+2)
		if !closed {
			return "", len(runes), false
		}
		return unescapeMention(runes[i+2 : closeAt]), closeAt + 1, true
	}
	end := i + 1
	for end < len(runes) && !MentionEnd(runes[end]) {
		end++
	}
	return TrimMention(string(runes[i+1 : end])), end, true
}

// quotedEnd scans the body of a quoted mention starting at the first content
// rune. closeAt is the index of the closing quote when closed is true.
func quotedEnd(runes []rune, start int) (closeAt int, closed bool) {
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

func unescapeMention(runes []rune) string {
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

// ResolvePath resolves a mention to a file in the project. An absolute path,
// a Windows drive-relative path or reserved device name, or one that climbs
// out of the project, is not a mention: the file is read and given to fx, so
// it has to be one of this project's own.
func ResolvePath(project, token string) (string, bool) {
	if token == "" || strings.IndexByte(token, 0) >= 0 {
		return "", false
	}
	p := filepath.FromSlash(token)
	if !filepath.IsLocal(p) {
		return "", false
	}
	clean := filepath.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(project, clean), true
}

// isWindowsLocalPath checks Windows-specific lexical containment rules
// (drive-relative paths like "C:foo", rooted paths like "\foo", ".." escapes,
// and reserved DOS device names like CON/COM1/LPT1/NUL) so cross-platform
// tests can verify Windows containment rules on any host OS.
func isWindowsLocalPath(token string) bool {
	if token == "" || strings.IndexByte(token, 0) >= 0 {
		return false
	}
	// Reject leading slash/backslash or drive prefix (e.g. C:, C:\, C:..\foo).
	if token[0] == '/' || token[0] == '\\' {
		return false
	}
	if len(token) >= 2 && token[1] == ':' && ((token[0] >= 'a' && token[0] <= 'z') || (token[0] >= 'A' && token[0] <= 'Z')) {
		return false
	}
	depth := 0
	for _, seg := range strings.FieldsFunc(token, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			depth--
			if depth < 0 {
				return false
			}
			continue
		}
		if isWindowsReservedDevice(seg) {
			return false
		}
		depth++
	}
	return depth > 0
}

func isWindowsReservedDevice(seg string) bool {
	// Trim trailing dots/spaces and check base name before the first dot.
	base := strings.TrimRight(seg, ". ")
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	upper := strings.ToUpper(base)
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}

// MentionDir is a file's folder as a row shows it: the folder, and nothing for
// a file at the top of the project.
func MentionDir(path string) string {
	dir := filepath.ToSlash(filepath.Dir(path))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// HumanSize renders a byte count for a sentence about a limit.
func HumanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
