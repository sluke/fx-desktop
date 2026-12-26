package workspace

import (
	"strings"
	"unicode/utf8"
)

// Change is one working-tree change as the workspace read it. Kind is the
// reduced porcelain mark ("M", "A", "D", "R" or "?"); the presenter decides how
// to draw it.
type Change struct {
	Path string
	Kind string // "M", "A", "D", "R" or "?"
	Adds int
	Dels int
}

// ChangeTotals is the sum of the available numstat counts in a snapshot.
type ChangeTotals struct {
	Adds, Dels int
}

// Line kinds. They are semantic — a line was added, removed or kept — not
// colors; the UI maps them.
const (
	DiffContext = "context"
	DiffAdd     = "add"
	DiffDel     = "del"
)

// DiffLine is one classified line of a diff.
type DiffLine struct {
	Kind string
	Text string
}

// Limits for the local comparison. fx hands us a whole-file {Path, OldText,
// NewText} for an edit, not a unified diff, so turning it into +/- colouring
// needs a local comparison. A longest-common-subsequence over lines is enough
// for that, and its quadratic table is why everything here is capped: a
// 5k-line file must degrade to "show the new text" rather than allocate a
// 5k×5k table on the event goroutine.
const (
	// MaxDiffCells bounds the LCS table (old×new lines).
	MaxDiffCells = 400_000
	// MaxDiffLines bounds either side before we give up on comparing at all.
	MaxDiffLines = 4000
	// MaxUnifiedDiffLines bounds how much of one file's unified diff is read
	// into memory.
	MaxUnifiedDiffLines = 4000
	// maxCompareTextBytes bounds text passed to line splitting before compare.
	maxCompareTextBytes = 4 << 20
)

// CompareTexts classifies each line of oldText/newText as context, added or
// removed. It never fails: when the inputs are too large to compare it
// degrades to reporting the new text as added, which is honest about having
// skipped the comparison.
// TextDiff is a bounded line classification. Truncated means the input was
// not fully scanned. ComparisonSkipped means the lines are a preview, not an
// LCS of the two sides.
type TextDiff struct {
	Lines             []DiffLine
	Truncated         bool
	ComparisonSkipped bool
}

func CompareTexts(oldText, newText string) TextDiff {
	old, oldCut := scanLinesBudget(oldText, maxCompareTextBytes/2, MaxDiffLines)
	next, newCut := scanLinesBudget(newText, maxCompareTextBytes/2, MaxDiffLines)
	if oldCut || newCut || len(old) > MaxDiffLines || len(next) > MaxDiffLines {
		return TextDiff{Lines: previewUncompared(old, next), Truncated: true, ComparisonSkipped: true}
	}
	// Lines the two sides share at the start and at the end are context
	// whatever lies between them, and finding them is linear. Only the middle
	// needs the quadratic table, so the cell cap applies to the middle. Applied
	// to the whole file it gave up on any edit to a file of more than 632
	// lines — a one-line change was shown as the whole file added.
	head := 0
	for head < len(old) && head < len(next) && old[head] == next[head] {
		head++
	}
	tail := 0
	for tail < len(old)-head && tail < len(next)-head && old[len(old)-1-tail] == next[len(next)-1-tail] {
		tail++
	}
	midOld, midNext := old[head:len(old)-tail], next[head:len(next)-tail]
	if len(midOld)*len(midNext) > MaxDiffCells {
		return TextDiff{Lines: previewUncompared(old, next), Truncated: true, ComparisonSkipped: true}
	}
	midDiff := lcsDiff(midOld, midNext)
	if head == 0 && tail == 0 {
		return TextDiff{Lines: midDiff}
	}
	lines := make([]DiffLine, 0, head+len(midDiff)+tail)
	for _, line := range old[:head] {
		lines = append(lines, DiffLine{Kind: DiffContext, Text: line})
	}
	lines = append(lines, midDiff...)
	for _, line := range old[len(old)-tail:] {
		lines = append(lines, DiffLine{Kind: DiffContext, Text: line})
	}
	return TextDiff{Lines: lines}
}

func previewUncompared(old, next []string) []DiffLine {
	src := next
	kind := DiffAdd
	if len(src) == 0 {
		src = old
		kind = DiffDel
	}
	if len(src) > MaxDiffLines {
		src = src[:MaxDiffLines]
	}
	out := make([]DiffLine, 0, len(src))
	for _, line := range src {
		out = append(out, DiffLine{Kind: kind, Text: line})
	}
	return out
}

// scanLinesBudget reads at most maxLines lines using at most maxBytes of s
// without splitting the full string. A final newline is the separator after
// the last line, not the start of another one, so "a\n" and "a" scan the
// same; a blank line before it is still a line ("a\n\n" scans "a", "").
func scanLinesBudget(s string, maxBytes, maxLines int) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	if maxBytes <= 0 || maxLines <= 0 {
		return nil, true
	}
	body := strings.TrimSuffix(s, "\n")
	var lines []string
	used := 0
	i := 0
	for {
		if len(lines) >= maxLines {
			return lines, true
		}
		remain := maxBytes - used
		if remain <= 0 {
			return lines, true
		}
		end := i + remain
		if end > len(body) {
			end = len(body)
		}
		nl := strings.IndexByte(body[i:end], '\n')
		if nl < 0 {
			if end < len(body) {
				// The budget cut this line; keep only complete runes.
				lines = append(lines, validUTF8Prefix(body[i:end]))
				return lines, true
			}
			lines = append(lines, body[i:end])
			return lines, false
		}
		nl += i
		lines = append(lines, body[i:nl])
		used += nl - i + 1
		i = nl + 1
	}
}

// validUTF8Prefix trims an incomplete trailing UTF-8 sequence left when a byte
// budget splits a multi-byte rune. It inspects at most 4 trailing bytes in O(1)
// time and leaves invalid bytes earlier in the string untouched.
func validUTF8Prefix(s string) string {
	n := len(s)
	if n == 0 {
		return s
	}
	start := n - 1
	for start > 0 && n-start < utf8.UTFMax && (s[start]&0xc0) == 0x80 {
		start--
	}
	r, size := utf8.DecodeRuneInString(s[start:])
	if r == utf8.RuneError && size == 1 && !utf8.FullRuneInString(s[start:]) {
		return s[:start]
	}
	return s
}

// hashLines computes fast FNV-64a fingerprints for each line so diff matching
// rejects mismatched lines in a single integer comparison instead of touching
// both string bodies.
func hashLines(lines []string) []uint64 {
	hashes := make([]uint64, len(lines))
	for i, s := range lines {
		var h uint64 = 14695981039346656037
		for j := 0; j < len(s); j++ {
			h ^= uint64(s[j])
			h *= 1099511628211
		}
		hashes[i] = h
	}
	return hashes
}

// myersMaxDepth bounds the Myers search in lcsDiff. A shortest script needs
// at least |n−m| edits, so when the line-count difference alone exceeds
// this depth the search cannot succeed and its trace would be allocated
// only to be discarded on the way to the DP fallback.
const myersMaxDepth = 512

// lcsDiff computes an optimal shortest edit script over lines. It first tries
// Myers' O((N+M)D) algorithm with hashed line comparisons, which is much faster
// and allocates far less memory than the quadratic DP table for typical edits.
// If the edit distance exceeds the bounded trace budget (a large near-total
// rewrite), it falls back to the flat uint16 LCS table.
func lcsDiff(a, b []string) []DiffLine {
	n, m := len(a), len(b)
	if n == 0 {
		out := make([]DiffLine, m)
		for j, line := range b {
			out[j] = DiffLine{Kind: DiffAdd, Text: line}
		}
		return out
	}
	if m == 0 {
		out := make([]DiffLine, n)
		for i, line := range a {
			out[i] = DiffLine{Kind: DiffDel, Text: line}
		}
		return out
	}
	ha := hashLines(a)
	hb := hashLines(b)
	// Skip the doomed search when the minimum possible edit distance
	// (|n−m|) already exceeds the depth cap. Otherwise probe Myers at a
	// shallow depth first: sparse edits (the common case) finish there
	// with a small trace. Reaching beyond the probe depth means a large
	// edit — check for a total rewrite before paying for the full search
	// and its trace: if the sides share no line, every deletion followed
	// by every addition is already optimal and the DP table would only
	// prove it quadratically. Equal lines hash equal, so hash-disjoint
	// guarantees string-disjoint; a mere hash collision sends us onward
	// to Myers/DP, never to a wrong script.
	if diff := n - m; diff <= myersMaxDepth && -diff <= myersMaxDepth {
		maxD := min(n+m, myersMaxDepth)
		probeD := min(maxD, 64)
		if out, ok := myersDiff(a, b, ha, hb, probeD); ok {
			return out
		}
		if probeD < maxD {
			if linesDisjoint(ha, hb) {
				return disjointScript(a, b)
			}
			if out, ok := myersDiff(a, b, ha, hb, maxD); ok {
				return out
			}
		}
	} else if linesDisjoint(ha, hb) {
		return disjointScript(a, b)
	}
	return lcsDiffDP(a, b, ha, hb)
}

// disjointScript is the optimal script for sides with no common line.
func disjointScript(a, b []string) []DiffLine {
	out := make([]DiffLine, 0, len(a)+len(b))
	for _, line := range a {
		out = append(out, DiffLine{Kind: DiffDel, Text: line})
	}
	for _, line := range b {
		out = append(out, DiffLine{Kind: DiffAdd, Text: line})
	}
	return out
}

// linesDisjoint reports whether no hash appears on both sides.
func linesDisjoint(ha, hb []uint64) bool {
	small, big := ha, hb
	if len(ha) > len(hb) {
		small, big = hb, ha
	}
	set := make(map[uint64]struct{}, len(small))
	for _, h := range small {
		set[h] = struct{}{}
	}
	for _, h := range big {
		if _, ok := set[h]; ok {
			return false
		}
	}
	return true
}

func myersDiff(a, b []string, ha, hb []uint64, maxD int) ([]DiffLine, bool) {
	n, m := len(a), len(b)
	offset := maxD
	v := make([]int32, 2*maxD+1)
	initCap := 64
	if maxD < 16 {
		initCap = (maxD + 1) * (maxD + 2) / 2
	}
	trace := make([]int32, 0, initCap)

	foundD := -1
	for d := 0; d <= maxD; d++ {
		if need := len(trace) + d + 1; need > cap(trace) {
			newCap := cap(trace) * 2
			if newCap < need {
				newCap = need
			}
			grown := make([]int32, len(trace), newCap)
			copy(grown, trace)
			trace = grown
		}
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = int(v[offset+k+1])
			} else {
				x = int(v[offset+k-1]) + 1
			}
			y := x - k
			for x < n && y < m && ha[x] == hb[y] && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = int32(x)
			trace = append(trace, int32(x))
			if x == n && y == m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, false
	}

	out := make([]DiffLine, 0, (n+m+foundD)/2)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		k := x - y
		prevBase := (d - 1) * d / 2
		var prevK int
		if k == -d || (k != d && trace[prevBase+(k-1+d-1)/2] < trace[prevBase+(k+1+d-1)/2]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := int(trace[prevBase+(prevK+d-1)/2])
		prevY := prevX - prevK
		midX, midY := prevX, prevY
		if prevK == k+1 {
			midY++
		} else {
			midX++
		}
		for x > midX && y > midY {
			x--
			y--
			out = append(out, DiffLine{Kind: DiffContext, Text: a[x]})
		}
		if prevK == k+1 {
			y--
			out = append(out, DiffLine{Kind: DiffAdd, Text: b[y]})
		} else {
			x--
			out = append(out, DiffLine{Kind: DiffDel, Text: a[x]})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		out = append(out, DiffLine{Kind: DiffContext, Text: a[x]})
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, true
}

func lcsDiffDP(a, b []string, ha, hb []uint64) []DiffLine {
	n, m := len(a), len(b)
	stride := m + 1
	// table[i*stride+j] = length of the LCS of a[i:] and b[j:].
	// MaxDiffLines is 4000 (< 65535), so uint16 holds every LCS length in one
	// flat allocation instead of n+1 separate int row slices.
	table := make([]uint16, (n+1)*stride)
	for i := n - 1; i >= 0; i-- {
		row := i * stride
		next := row + stride
		ai := a[i]
		hai := ha[i]
		for j := m - 1; j >= 0; j-- {
			switch {
			case hai == hb[j] && ai == b[j]:
				table[row+j] = table[next+j+1] + 1
			case table[next+j] >= table[row+j+1]:
				table[row+j] = table[next+j]
			default:
				table[row+j] = table[row+j+1]
			}
		}
	}

	out := make([]DiffLine, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		row := i * stride
		switch {
		case ha[i] == hb[j] && a[i] == b[j]:
			out = append(out, DiffLine{Kind: DiffContext, Text: a[i]})
			i++
			j++
		case table[row+stride+j] >= table[row+j+1]:
			out = append(out, DiffLine{Kind: DiffDel, Text: a[i]})
			i++
		default:
			out = append(out, DiffLine{Kind: DiffAdd, Text: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, DiffLine{Kind: DiffDel, Text: a[i]})
	}
	for ; j < m; j++ {
		out = append(out, DiffLine{Kind: DiffAdd, Text: b[j]})
	}
	return out
}

// ClassifyUnifiedDiff turns a unified diff into classified lines. Header and
// hunk lines are kept as context so the reader can see where a change sits;
// they are not content, but dropping them silently would misrepresent the
// file.
func ClassifyUnifiedDiff(text string) ([]DiffLine, int) {
	if text == "" {
		return nil, 0
	}
	// Count separators without allocating a slice for input beyond the display cap.
	total := 1 + strings.Count(strings.TrimSuffix(text, "\n"), "\n")
	visible := min(total, MaxUnifiedDiffLines)
	out := make([]DiffLine, 0, visible)
	// oldLeft and newLeft are the lines the current hunk still owes, read
	// from its @@ header. Inside a hunk the first character alone decides the
	// kind: a removed line whose text starts with "--" (an SQL comment, a
	// Markdown rule) reads "---…" and is still a deletion, not a file header.
	oldLeft, newLeft := 0, 0
	body := strings.TrimSuffix(text, "\n")
	for rem := body; len(out) < visible; {
		var line string
		nl := strings.IndexByte(rem, '\n')
		if nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			line = rem
			rem = ""
		}
		for len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		var kind string
		switch {
		case oldLeft > 0 || newLeft > 0:
			if len(line) > 0 {
				switch line[0] {
				case '+':
					kind = DiffAdd
					newLeft--
				case '-':
					kind = DiffDel
					oldLeft--
				case '\\':
					// "\ No newline at end of file" belongs to neither side.
					kind = DiffContext
				default:
					kind = DiffContext
					oldLeft--
					newLeft--
				}
			} else {
				kind = DiffContext
				oldLeft--
				newLeft--
			}
			if oldLeft < 0 || newLeft < 0 {
				// The body disagrees with its header; stop trusting counts.
				oldLeft, newLeft = 0, 0
			}
		case len(line) >= 3 && line[0] == '@' && line[1] == '@' && line[2] == ' ':
			kind = DiffContext
			oldLeft, newLeft = hunkLineCounts(line)
		default:
			kind = UnifiedLineKind(line)
		}
		out = append(out, DiffLine{Kind: kind, Text: line})
		if nl < 0 {
			break
		}
	}
	return out, total - visible
}

// hunkLineCounts reads "@@ -a,b +c,d @@": b old lines and d new lines follow.
// A count left out is 1. A header that is not this two-sided form (a merge's
// "@@@") yields zero counts, and its lines fall back to UnifiedLineKind.
func hunkLineCounts(header string) (oldLines, newLines int) {
	nextField := func(s string) (field, rest string, ok bool) {
		i := 0
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return "", "", false
		}
		j := i
		for j < len(s) && s[j] != ' ' && s[j] != '\t' {
			j++
		}
		return s[i:j], s[j:], true
	}
	f0, rest, ok := nextField(header)
	if !ok || f0 != "@@" {
		return 0, 0
	}
	f1, rest, ok := nextField(rest)
	if !ok || len(f1) == 0 || f1[0] != '-' {
		return 0, 0
	}
	f2, rest, ok := nextField(rest)
	if !ok || len(f2) == 0 || f2[0] != '+' {
		return 0, 0
	}
	f3, _, ok := nextField(rest)
	if !ok || f3 != "@@" {
		return 0, 0
	}
	count := func(span string) (int, bool) {
		_, lines, found := strings.Cut(span[1:], ",")
		if !found {
			return 1, true
		}
		if lines == "" {
			return 0, false
		}
		n := 0
		for i := 0; i < len(lines); i++ {
			c := lines[i]
			// The bound only keeps the sum from overflowing. A hunk longer
			// than the display cap is still a hunk.
			if c < '0' || c > '9' || n > 1<<28 {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, true
	}
	a, okA := count(f1)
	b, okB := count(f2)
	if !okA || !okB {
		return 0, 0
	}
	return a, b
}

// UnifiedLineKind classifies one unified-diff line by its first character. The
// three-dash and three-plus file headers are not additions or deletions, so
// they are checked before the one-character rules. It sees one line and so
// cannot tell a header from hunk content that happens to start the same way;
// ClassifyUnifiedDiff tracks the hunk and decides that.
func UnifiedLineKind(line string) string {
	switch {
	case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		return DiffContext
	case strings.HasPrefix(line, "+"):
		return DiffAdd
	case strings.HasPrefix(line, "-"):
		return DiffDel
	default:
		return DiffContext
	}
}
