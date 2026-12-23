// Package workspace owns the project's own facts: the files it holds, the
// references a message names, the changes git reports and the line
// classification a diff needs. It knows nothing about windows, palettes or
// MyGo; the app maps its data into the UI's presentation types.
package workspace

import (
	"fmt"
	"path/filepath"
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
	if r < utf8.RuneSelf {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f', '(', '[', '{', '"', '\'':
			return true
		default:
			return false
		}
	}
	return unicode.IsSpace(r) || strings.ContainsRune(wideOpeners+widePunctuation, r)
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
	if r < utf8.RuneSelf {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f', ',', ';', ':', ')', ']', '}', '"', '\'':
			return true
		default:
			return false
		}
	}
	return unicode.IsSpace(r) || strings.ContainsRune(wideClosers+widePunctuation, r)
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
	var paths []string
	var seen map[string]bool
	for b := 0; b < len(text); {
		rel := strings.IndexByte(text[b:], '@')
		if rel < 0 {
			break
		}
		b += rel
		if b > 0 {
			var prev rune
			if c := text[b-1]; c < utf8.RuneSelf {
				prev = rune(c)
			} else {
				prev, _ = utf8.DecodeLastRuneInString(text[:b])
			}
			if !MentionBreak(prev) {
				b++
				continue
			}
		}
		var path string
		if b+1 < len(text) && text[b+1] == '"' {
			closeByte, _, closed := quotedEndUTF8(text, b+2, 0)
			if !closed {
				break
			}
			path = unescapeMentionUTF8(text[b+2 : closeByte])
			b = closeByte + 1
		} else {
			start := b + 1
			end := start
			for end < len(text) {
				if c := text[end]; c < utf8.RuneSelf {
					if MentionEnd(rune(c)) {
						break
					}
					end++
					continue
				}
				r, size := utf8.DecodeRuneInString(text[end:])
				if MentionEnd(r) {
					break
				}
				end += size
			}
			path = TrimMention(cloneValidUTF8(text[start:end]))
			b = end
		}
		if path == "" {
			continue
		}
		if seen == nil {
			seen = map[string]bool{path: true}
			paths = append(paths, path)
			continue
		}
		if seen[path] {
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
//
// The scan streams UTF-8 directly instead of materializing []rune(text), and
// clones the returned query so caches and queues do not retain a large draft.
func MentionAt(text string, caret int) (query string, start, end int, ok bool) {
	if caret <= 0 || strings.IndexByte(text, '@') < 0 {
		return "", 0, 0, false
	}
	b, runeIdx := 0, 0
	for b < len(text) {
		rel := strings.IndexByte(text[b:], '@')
		if rel < 0 {
			return "", 0, 0, false
		}
		if rel > 0 {
			runeIdx += utf8.RuneCountInString(text[b : b+rel])
			b += rel
		}
		if runeIdx >= caret {
			return "", 0, 0, false
		}
		if b > 0 {
			var prev rune
			if c := text[b-1]; c < utf8.RuneSelf {
				prev = rune(c)
			} else {
				prev, _ = utf8.DecodeLastRuneInString(text[:b])
			}
			if !MentionBreak(prev) {
				b++
				runeIdx++
				continue
			}
		}
		if b+1 < len(text) && text[b+1] == '"' {
			contentByte, contentRune := b+2, runeIdx+2
			closeByte, closeRune, closed := quotedEndUTF8(text, contentByte, contentRune)
			replaceEndByte, replaceEndRune := closeByte, closeRune
			if closed {
				replaceEndByte++
				replaceEndRune++
			}
			effectiveCaret := caret
			if replaceEndByte == len(text) && effectiveCaret > replaceEndRune {
				effectiveCaret = replaceEndRune
			}
			if effectiveCaret > runeIdx && effectiveCaret <= replaceEndRune {
				contentEndRune := effectiveCaret
				if contentEndRune < contentRune {
					contentEndRune = contentRune
				}
				if contentEndRune > closeRune {
					contentEndRune = closeRune
				}
				queryEndByte := advanceRunesUTF8(text, contentByte, contentEndRune-contentRune)
				return unescapeMentionUTF8(text[contentByte:queryEndByte]), runeIdx, replaceEndRune, true
			}
			if !closed {
				return "", 0, 0, false
			}
			b = replaceEndByte
			runeIdx = replaceEndRune
			continue
		}
		contentStartByte := b + 1
		contentByte := contentStartByte
		contentRune := runeIdx + 1
		caretByte := -1
		if caret == contentRune {
			caretByte = contentByte
		}
		for contentByte < len(text) {
			if c := text[contentByte]; c < utf8.RuneSelf {
				if MentionEnd(rune(c)) {
					break
				}
				contentByte++
				contentRune++
				if caret == contentRune {
					caretByte = contentByte
				}
				continue
			}
			r, size := utf8.DecodeRuneInString(text[contentByte:])
			if MentionEnd(r) {
				break
			}
			contentByte += size
			contentRune++
			if caret == contentRune {
				caretByte = contentByte
			}
		}
		effectiveCaret := caret
		if contentByte == len(text) && effectiveCaret > contentRune {
			effectiveCaret = contentRune
			caretByte = contentByte
		}
		// A caret sitting on the delimiter still belongs to the mention: the
		// path is everything before that rune, and the delimiter stays in
		// the draft. A caret past the delimiter is the next word.
		if effectiveCaret > runeIdx && effectiveCaret <= contentRune {
			return cloneValidUTF8(text[contentStartByte:caretByte]), runeIdx, contentRune, true
		}
		b = contentByte
		runeIdx = contentRune
	}
	return "", 0, 0, false
}

// quotedEndUTF8 scans the body of a quoted mention starting at the first
// content byte/rune. closeByte/closeRune point at the closing quote when
// closed is true.
func quotedEndUTF8(text string, startByte, startRune int) (closeByte, closeRune int, closed bool) {
	b, rIdx := startByte, startRune
	for b < len(text) {
		if text[b] == '\\' {
			b++
			rIdx++
			if b < len(text) {
				_, size := utf8.DecodeRuneInString(text[b:])
				b += size
				rIdx++
			}
			continue
		}
		if text[b] == '"' {
			return b, rIdx, true
		}
		_, size := utf8.DecodeRuneInString(text[b:])
		b += size
		rIdx++
	}
	return b, rIdx, false
}

func advanceRunesUTF8(text string, startByte, count int) int {
	b := startByte
	for i := 0; i < count && b < len(text); i++ {
		_, size := utf8.DecodeRuneInString(text[b:])
		b += size
	}
	return b
}

func cloneValidUTF8(s string) string {
	if len(s) == 0 {
		return ""
	}
	if utf8.ValidString(s) {
		return strings.Clone(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		b.WriteRune(r)
		s = s[size:]
	}
	return b.String()
}

func unescapeMentionUTF8(s string) string {
	if len(s) == 0 {
		return ""
	}
	if strings.IndexByte(s, '\\') < 0 && utf8.ValidString(s) {
		return strings.Clone(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == 'x' && i+2 < len(s) {
				r1, n1 := utf8.DecodeRuneInString(s[i+1:])
				r2, n2 := utf8.DecodeRuneInString(s[i+1+n1:])
				if v1, ok1 := hexDigit(r1); ok1 {
					if v2, ok2 := hexDigit(r2); ok2 {
						value := (v1 << 4) | v2
						if value >= utf8.RuneSelf {
							b.WriteByte(value)
							i += 1 + n1 + n2
							continue
						}
					}
				}
			}
			r, size := utf8.DecodeRuneInString(s[i:])
			b.WriteRune(r)
			i += size
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

func hexDigit(r rune) (byte, bool) {
	switch {
	case r >= '0' && r <= '9':
		return byte(r - '0'), true
	case r >= 'a' && r <= 'f':
		return byte(r-'a') + 10, true
	case r >= 'A' && r <= 'F':
		return byte(r-'A') + 10, true
	default:
		return 0, false
	}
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
