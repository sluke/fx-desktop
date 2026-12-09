package fxbin

import (
	"os"
	"strings"
	"unicode"
)

// Identity is one fx executable the app actually resolved, plus the version
// line that file produced. Size and modification time belong to the identity:
// replacing the file in place is a different binary even when the path string
// does not change, and anything cached for the previous file has to be dropped.
type Identity struct {
	Path        string
	Raw         string
	Label       string
	Major       int
	Minor       int
	Patch       int
	Suffix      string
	Known       bool
	Exact       bool
	Size        int64
	ModUnixNano int64
}

// VersionLabel normalises a version line to the form the shell shows:
// "fx v0.0.19". The CLI may answer "0.0.19", "v0.0.19" or "fx v0.0.19".
func VersionLabel(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	low := strings.ToLower(v)
	switch {
	case strings.HasPrefix(low, "fx v"), strings.HasPrefix(low, "fx "):
		return v
	case strings.HasPrefix(low, "v"):
		return "fx " + v
	default:
		return "fx v" + v
	}
}

// ParseIdentity reads a version line. Exact is true only for a release number
// with nothing after it. A dev build, a git suffix or an unparseable banner
// stays inexact so callers do not switch CLI flags on a guess.
func ParseIdentity(raw string) Identity {
	id := Identity{Raw: strings.TrimSpace(raw), Label: VersionLabel(raw)}
	body := id.Raw
	if len(body) >= 3 && strings.EqualFold(body[:3], "fx ") {
		body = strings.TrimSpace(body[3:])
	}
	body = strings.TrimPrefix(body, "v")
	body = strings.TrimPrefix(body, "V")
	major, rest, ok := leadingInt(body)
	if !ok || !strings.HasPrefix(rest, ".") {
		return id
	}
	minor, rest, ok := leadingInt(rest[1:])
	if !ok || !strings.HasPrefix(rest, ".") {
		return id
	}
	patch, rest, ok := leadingInt(rest[1:])
	if !ok {
		return id
	}
	id.Known = true
	id.Major, id.Minor, id.Patch = major, minor, patch
	id.Suffix = rest
	id.Exact = rest == ""
	return id
}

func leadingInt(s string) (int, string, bool) {
	if s == "" || !unicode.IsDigit(rune(s[0])) {
		return 0, s, false
	}
	n := 0
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n = n*10 + int(s[i]-'0')
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	return n, s[i:], true
}

// WithFile stamps path and the file the version line came from.
func (id Identity) WithFile(path string, info os.FileInfo) Identity {
	id.Path = path
	if info != nil {
		id.Size = info.Size()
		id.ModUnixNano = info.ModTime().UnixNano()
	}
	return id
}

// AtLeast reports whether this is an exact release at least as new as
// major.minor.patch. Inexact and unknown builds are not: the caller keeps
// the unknown-capability path and lets fx answer for itself.
func (id Identity) AtLeast(major, minor, patch int) bool {
	if !id.Exact {
		return false
	}
	if id.Major != major {
		return id.Major > major
	}
	if id.Minor != minor {
		return id.Minor > minor
	}
	return id.Patch >= patch
}

// Same reports whether both identities describe one unchanged file.
func (id Identity) Same(other Identity) bool {
	return id.Path == other.Path && id.Raw == other.Raw && id.Size == other.Size && id.ModUnixNano == other.ModUnixNano
}
