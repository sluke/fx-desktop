package chrome

import (
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/workspace"
)

// MentionFile is one file the @ picker can offer. Path is what a mention
// writes into the message — the project path, the way fx's own picker writes
// it; Name and Dir are what a row shows.
type MentionFile = workspace.File

// mentionLimit is how many rows the picker shows. fx's own picker shows up to
// ten when the terminal has room; this one keeps a shorter list, so opening it
// never buries the message being written.
const mentionLimit = 8

// A mention is @path, where path names a file in the project. The rule for
// reading one lives in the workspace package, once, because the picker and
// the sender must see the same message the same way: otherwise a name the
// picker wrote would arrive at fx as prose.

// MentionPaths lists the paths a message names with @path, in the order they
// appear and without repeats.
func MentionPaths(text string) []string { return workspace.MentionPaths(text) }

// mentionAt reads the @ mention the caret is in: the query typed after the @,
// and the rune range the entire mention occupies.
// ok is false when the caret is not in one, so the picker appears only where a
// mention could be written, and replaces only what was written.
func mentionAt(text string, caret int) (query string, start, end int, ok bool) {
	return workspace.MentionAt(text, caret)
}

// mentionLookup is one answer of mentionAt, kept with the question it
// answers.
type mentionLookup struct {
	valid      bool
	draft      string
	caret      int
	query      string
	start, end int
	ok         bool
}

// mentionAtCaret is mentionAt for the frame loop. A frame in which neither
// the draft nor the caret moved reuses the last answer; comparing the draft
// is a pointer check when it is the same string, and a byte comparison
// without allocation otherwise. Any edit or caret move asks again, so the
// answer is never older than the text it describes.
func mentionAtCaret(state *ConversationState, caret int) (query string, start, end int, ok bool) {
	seen := &state.mentionSeen
	if seen.valid && seen.caret == caret && seen.draft == state.Draft {
		return seen.query, seen.start, seen.end, seen.ok
	}
	query, start, end, ok = mentionAt(state.Draft, caret)
	*seen = mentionLookup{valid: true, draft: state.Draft, caret: caret, query: query, start: start, end: end, ok: ok}
	return query, start, end, ok
}

// mentionText is what a mention writes. FormatMention is the same spelling
// MentionPaths reads back, including a quoted form for names that a space or
// punctuation would otherwise cut short.
func mentionText(path string) string { return workspace.FormatMention(path) }

// mentionInsertion replaces the mention at [start, end) with path, leaving the
// rest of the draft alone.
func mentionInsertion(text string, start, end int, path string) string {
	draft, _ := mentionInsertionWithCaret(text, start, end, path)
	return draft
}

// mentionInsertionWithCaret maps rune bounds [start, end) to UTF-8 byte
// boundaries in one pass, formats path once, builds the updated draft in a
// single allocation when the preserved slices are valid UTF-8, and returns the
// updated draft and new rune caret position.
func mentionInsertionWithCaret(text string, start, end int, path string) (string, int) {
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	startByte, endByte, clampedStart, prefixInvalid := runeBoundsToBytes(text, start, end)
	inserted := mentionText(path)
	caret := clampedStart + utf8.RuneCountInString(inserted)

	prefix := text[:startByte]
	suffix := text[endByte:]
	if !prefixInvalid && utf8.ValidString(suffix) {
		return prefix + inserted + suffix, caret
	}

	buf := make([]byte, 0, len(prefix)+len(inserted)+len(suffix))
	buf = appendSanitizedUTF8(buf, prefix)
	buf = append(buf, inserted...)
	buf = appendSanitizedUTF8(buf, suffix)
	return string(buf), caret
}

func runeBoundsToBytes(text string, start, end int) (startByte, endByte, clampedStart int, prefixInvalid bool) {
	n := len(text)
	i, rIdx := 0, 0
	for rIdx < start && i < n {
		if text[i] < utf8.RuneSelf {
			i++
			rIdx++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && size == 1 {
			prefixInvalid = true
		}
		i += size
		rIdx++
	}
	startByte = i
	clampedStart = rIdx
	for rIdx < end && i < n {
		if text[i] < utf8.RuneSelf {
			i++
			rIdx++
			continue
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
		rIdx++
	}
	endByte = i
	return startByte, endByte, clampedStart, prefixInvalid
}

func appendSanitizedUTF8(dst []byte, s string) []byte {
	if utf8.ValidString(s) {
		return append(dst, s...)
	}
	last := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if i > last {
				dst = append(dst, s[last:i]...)
			}
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
			last = i
			continue
		}
		i += size
	}
	if last < len(s) {
		dst = append(dst, s[last:]...)
	}
	return dst
}

// rankMentionFiles orders the files that match a query the way fx's picker
// does: the name itself, then a name that starts with the query, then a path
// that does, then anything that contains it, then the letters in order. Files
// that match none of those are left out. Ties keep the order the app listed
// them in, which is a stable order of its own.
//
// When query is empty (bare @), recent project files come first, then project
// instruction files (AGENTS.md and CLAUDE.md, root before nested), then normal
// files in snapshot order.
//
// It is one pass with one bounded bucket per rank, not a sort: a project can
// hold a hundred thousand files, and the picker asks again on every frame it
// is open. Each bucket holds at most limit files because earlier ranks fill
// the answer first; a file beyond that could never be shown (§4.10.3).
func rankMentionFiles(files []MentionFile, query string, limit int) []MentionFile {
	return rankMentionFilesWithRecent(files, nil, query, limit)
}

func rankMentionFilesWithRecent(files []MentionFile, recent []string, query string, limit int) []MentionFile {
	if limit <= 0 || len(files) == 0 {
		return nil
	}
	q := strings.ToLower(workspace.MentionLabel(strings.TrimSpace(query)))
	if q == "" {
		return rankBareMentionFiles(files, recent, limit)
	}

	qASCII := isASCIIString(q)
	anchorByte := mentionAnchorByte(q)
	var letterBuf [16]string
	var letterStrs []string
	if !qASCII {
		letterStrs = splitUTF8Runes(q, letterBuf[:0])
	}

	var buckets [6][]MentionFile
	maxRank := 5
	for i := range files {
		f := &files[i]
		name, path := f.LowerName, f.LowerPath
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if path == "" {
			path = strings.ToLower(workspace.MentionLabel(f.Path))
		}
		// Every match contains every byte of the query, including the
		// bytes of multibyte runes. Check just one byte here. The ranking
		// below still verifies whole runes for scattered matches.
		if strings.IndexByte(path, anchorByte) < 0 &&
			(strings.HasSuffix(path, name) || strings.IndexByte(name, anchorByte) < 0) {
			continue
		}

		rank := -1
		switch {
		case name == q:
			rank = 0
		case maxRank >= 1 && strings.HasPrefix(name, q):
			rank = 1
		case maxRank >= 2 && strings.HasPrefix(path, q):
			rank = 2
		case maxRank >= 3 && strings.Contains(name, q):
			rank = 3
		case maxRank >= 4 && strings.Contains(path, q):
			rank = 4
		case maxRank >= 5:
			var matched bool
			if qASCII {
				matched = scatteredASCII(path, q)
				if !matched && !strings.HasSuffix(path, name) {
					matched = scatteredASCII(name, q)
				}
			} else {
				matched = scatteredUTF8(path, letterStrs)
				if !matched && !strings.HasSuffix(path, name) {
					matched = scatteredUTF8(name, letterStrs)
				}
			}
			if matched {
				rank = 5
			}
		}
		if rank >= 0 && len(buckets[rank]) < limit {
			buckets[rank] = append(buckets[rank], *f)
			if rank == 0 && len(buckets[0]) >= limit {
				break
			}
			total := 0
			for r := 0; r <= maxRank; r++ {
				total += len(buckets[r])
				if total >= limit {
					// Input order breaks ties. Later rows can only
					// displace this result with a strictly better rank.
					maxRank = r - 1
					break
				}
			}
		}
	}
	out := make([]MentionFile, 0, limit)
	for _, bucket := range buckets {
		for _, file := range bucket {
			if len(out) == limit {
				return out
			}
			out = append(out, file)
		}
	}
	// A moved or mistyped directory should not hide an otherwise
	// discoverable filename. Only search the existing indexed snapshot.
	if len(out) == 0 {
		if slash := strings.LastIndexByte(q, '/'); slash >= 0 && slash+1 < len(q) {
			return rankMentionFiles(files, q[slash+1:], limit)
		}
	}
	return out
}

// rankBareMentionFiles orders candidates when the user types a bare @ with no
// query yet: bounded recent project files first (only those present in the
// live git-respecting snapshot), then instruction files (AGENTS.md and
// CLAUDE.md, root before nested), then remaining project files in snapshot
// order.
func rankBareMentionFiles(files []MentionFile, recent []string, limit int) []MentionFile {
	var (
		recentMap     map[string]int
		recentFound   []MentionFile
		recentHas     []bool
		minRecentLen  = int(^uint(0) >> 1)
		maxRecentLen  = 0
		foundTopSlots = 0
		topTarget     = 0
	)
	if len(recent) > 0 {
		recentMap = make(map[string]int, len(recent))
		idx := 0
		for _, p := range recent {
			if p == "" {
				continue
			}
			if _, dup := recentMap[p]; dup {
				continue
			}
			recentMap[p] = idx
			if len(p) < minRecentLen {
				minRecentLen = len(p)
			}
			if len(p) > maxRecentLen {
				maxRecentLen = len(p)
			}
			idx++
		}
		if idx > 0 {
			recentFound = make([]MentionFile, idx)
			recentHas = make([]bool, idx)
			topTarget = min(idx, limit)
		} else {
			recentMap = nil
		}
	}

	var rootInstr []MentionFile
	var nestedInstr []MentionFile
	normal := make([]MentionFile, 0, min(limit, len(files)))

	for i := range files {
		f := &files[i]
		if recentMap != nil && len(f.Path) >= minRecentLen && len(f.Path) <= maxRecentLen {
			if slot, ok := recentMap[f.Path]; ok && !recentHas[slot] {
				recentFound[slot] = *f
				recentHas[slot] = true
				if slot < topTarget {
					foundTopSlots++
				}
				if foundTopSlots >= limit {
					// All limit slots of the highest-priority recent prefix are filled.
					break
				}
				continue
			}
		}
		if isInstructionMentionFile(f) {
			if isRootMentionFile(f) {
				if len(rootInstr) < limit {
					rootInstr = append(rootInstr, *f)
				}
			} else if len(nestedInstr) < limit {
				nestedInstr = append(nestedInstr, *f)
			}
			continue
		}
		if len(normal) < limit {
			normal = append(normal, *f)
		}
	}

	out := make([]MentionFile, 0, min(limit, len(files)))
	for i, ok := range recentHas {
		if !ok {
			continue
		}
		out = append(out, recentFound[i])
		if len(out) == limit {
			return out
		}
	}
	for _, f := range rootInstr {
		out = append(out, f)
		if len(out) == limit {
			return out
		}
	}
	for _, f := range nestedInstr {
		out = append(out, f)
		if len(out) == limit {
			return out
		}
	}
	for _, f := range normal {
		out = append(out, f)
		if len(out) == limit {
			return out
		}
	}
	return out
}

func isInstructionMentionFile(f *MentionFile) bool {
	name := f.LowerName
	if name == "" {
		if f.Name != "" {
			if len(f.Name) != 9 {
				return false
			}
			name = strings.ToLower(f.Name)
		} else {
			base := f.Path
			if slash := strings.LastIndexByte(base, '/'); slash >= 0 {
				base = base[slash+1:]
			}
			if len(base) != 9 {
				return false
			}
			name = strings.ToLower(base)
		}
	}
	return len(name) == 9 && (name == "agents.md" || name == "claude.md")
}

func isRootMentionFile(f *MentionFile) bool {
	if f.Dir != "" {
		return false
	}
	return strings.IndexByte(f.Path, '/') < 0
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func splitUTF8Runes(s string, dst []string) []string {
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			dst = append(dst, s[i:i+1])
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		dst = append(dst, s[i:i+size])
		i += size
	}
	return dst
}

// mentionByteRarity scores how selective a byte is in source file paths.
// Higher score means rarer and therefore a stronger SIMD pre-filter anchor.
func mentionByteRarity(b byte) uint8 {
	switch {
	case b == '/' || b == 'e' || b == 'a' || b == 'i' || b == 'o' || b == 't' || b == 'n' || b == 's' || b == 'r':
		return 1
	case b == 'l' || b == 'c' || b == 'd' || b == 'p' || b == 'g' || b == 'm' || b == 'u' || b == '.':
		return 2
	case b == 'f' || b == 'h' || b == 'b' || b == 'w' || b == 'y' || b == 'k' || b == 'v' || b == '-' || b == '_':
		return 3
	case b >= utf8.RuneSelf:
		// UTF-8 lead bytes are shared by large ranges of characters.
		if utf8.RuneStart(b) {
			return 2
		}
		return 3
	case b >= '0' && b <= '9':
		return 4
	case b == 'j' || b == 'q' || b == 'x' || b == 'z':
		return 5
	default:
		return 6
	}
}

func mentionAnchorByte(s string) byte {
	best := s[0]
	bestScore := mentionByteRarity(best)
	for i := 1; i < len(s); i++ {
		score := mentionByteRarity(s[i])
		if score > bestScore {
			best = s[i]
			bestScore = score
		}
	}
	return best
}

func scatteredASCII(text, query string) bool {
	pos := 0
	for i := 0; i < len(query); i++ {
		idx := strings.IndexByte(text[pos:], query[i])
		if idx < 0 {
			return false
		}
		pos += idx + 1
	}
	return true
}

func scatteredUTF8(text string, letters []string) bool {
	pos := 0
	for _, seg := range letters {
		if len(seg) == 1 {
			idx := strings.IndexByte(text[pos:], seg[0])
			if idx < 0 {
				return false
			}
			pos += idx + 1
			continue
		}
		idx := strings.Index(text[pos:], seg)
		if idx < 0 {
			return false
		}
		pos += idx + len(seg)
	}
	return true
}

// scattered reports whether the query's letters appear in order, which is how
// fx's picker keeps a half-remembered path reachable.
func scattered(text string, letters []rune) bool {
	if len(letters) == 0 {
		return true
	}
	i := 0
	for _, r := range text {
		if r == letters[i] {
			i++
			if i == len(letters) {
				return true
			}
		}
	}
	return false
}

// activeMention is the file the picker would take now.
type mentionRankKey struct {
	epoch       uint64
	recentEpoch uint64
	recentLen   int
	recentHead  string
	root        string
	query       string
	limit       int
}

// rankedMentions is the shared ranking for the keyboard path and the picker.
// A repeated query against the same snapshot returns the previous rows and
// does not walk the file list again.
func rankedMentions(state *ConversationState, h ConversationHost) []MentionFile {
	recentHead := ""
	if len(h.MentionRecent) > 0 {
		recentHead = h.MentionRecent[0]
	}
	key := mentionRankKey{
		epoch:       h.MentionEpoch,
		recentEpoch: h.MentionRecentEpoch,
		recentLen:   len(h.MentionRecent),
		recentHead:  recentHead,
		root:        h.MentionRoot,
		query:       strings.ToLower(strings.TrimSpace(state.MentionQuery)),
		limit:       mentionLimit,
	}
	if state.mentionRankOK && state.mentionRankKey == key {
		return state.mentionRankRows
	}
	rows := rankMentionFilesWithRecent(h.MentionFiles, h.MentionRecent, state.MentionQuery, mentionLimit)
	state.mentionRankKey = key
	state.mentionRankRows = rows
	state.mentionRankOK = true
	return rows
}

func activeMention(state *ConversationState, h ConversationHost) (MentionFile, bool) {
	rows := rankedMentions(state, h)
	if len(rows) == 0 {
		return MentionFile{}, false
	}
	return rows[min(max(state.MentionActive, 0), len(rows)-1)], true
}

// dismissMention closes the picker: it belongs to the message being written,
// so it goes when the mention under the caret does.
func dismissMention(state *ConversationState) {
	state.MentionOpen = false
	state.MentionActive = 0
	state.mentionRankOK = false
	state.mentionRankRows = nil
	state.mentionRankKey = mentionRankKey{}
}

// acceptMention writes the chosen file into the draft where the mention was.
// The caret follows on the next pass, after the field has taken the text: a
// caret can only be moved while the pass that builds the field runs, and the
// field keeps the caret it holds when it publishes a new value.
//
// The insertion is an edit of the draft like any other: it is announced
// through h.DraftEdited so a submission in flight keeps the field it did not
// take (§B5).
func acceptMention(state *ConversationState, h ConversationHost, file MentionFile) {
	var caret int
	state.Draft, caret = mentionInsertionWithCaret(state.Draft, state.MentionStart, state.MentionEnd, file.Path)
	if h.MentionAccepted != nil {
		h.MentionAccepted(file.Path)
	}
	if h.DraftEdited != nil {
		h.DraftEdited()
	}
	state.MentionCaretAt, state.MentionCaretPending = caret, true
	dismissMention(state)
	state.MentionStart, state.MentionEnd, state.MentionQuery = 0, 0, ""
	// A row click takes the focus with it: the field takes it back, so the
	// message goes on where it was left.
	state.Input.Focus()
}

// mentionKey gives the picker the keys that move through and take its rows
// while it is open. It reports whether the key was the picker's, so Enter
// inserts the file it offers instead of sending a message that names one
// halfway.
func mentionKey(state *ConversationState, h ConversationHost, k ui.TextKey, accept func(MentionFile)) bool {
	if !state.MentionOpen || k.Mods != 0 {
		return false
	}
	switch k.Key {
	case ui.KeyUp:
		state.MentionActive = max(0, state.MentionActive-1)
		return true
	case ui.KeyDown:
		rows := rankedMentions(state, h)
		if len(rows) > 0 {
			state.MentionActive = min(state.MentionActive+1, len(rows)-1)
		}
		return true
	case ui.KeyEscape:
		// Turning a mention down holds until what is being written changes:
		// the next pass reads the field again, and would offer it back.
		state.MentionClosed = "@" + state.MentionQuery
		dismissMention(state)
		return true
	case ui.KeyEnter:
		file, ok := activeMention(state, h)
		if !ok {
			return false
		}
		accept(file)
		return true
	}
	return false
}

// followMention keeps the picker on the mention the field's caret is in. The
// caret can only be read while its own pass builds the field, so this runs
// there, right after the field is built and its text published.
func followMention(state *ConversationState, h ConversationHost, field *ui.TextAreaElement) {
	query, start, end, ok := mentionAtCaret(state, textCaret(field))
	if !ok || !h.CanMention {
		// Leaving the mention forgets a dismissal: it was about that token.
		state.MentionClosed = ""
		dismissMention(state)
		return
	}
	state.MentionQuery, state.MentionStart, state.MentionEnd = query, start, end
	if state.MentionClosed == "@"+query {
		// The mention the user turned down is not offered back by the next
		// pass reading the same field. It comes back when the words change.
		state.MentionOpen = false
		return
	}
	state.MentionClosed = ""
	if state.MentionOpen {
		return
	}
	state.MentionOpen, state.MentionActive = true, 0
	// The files are the project's, so the app is the one that reads them.
	// Asking only flags a read and schedules a frame of its own, which is what
	// makes it safe to ask here, in the pass that saw the picker open.
	if h.OpenMentions != nil {
		h.OpenMentions()
	}
}

// textCaret is where the caret sits in a text input, in runes. The second
// offset is the caret; the first is the other end of a selection.
func textCaret(field *ui.TextAreaElement) int {
	_, end := field.TextSelection()
	return end
}

// mentionPicker offers the project files that match the mention being written.
// It opens inside the composer, under the field it completes: the mention is
// read from that field's caret, and a caret is only readable during the pass
// that builds the field.
func mentionPicker(state *ConversationState, h ConversationHost, p Palette, activeSig *ui.Signal[int], accept func(MentionFile)) {
	if !state.MentionOpen {
		return
	}
	rows := rankedMentions(state, h)
	active := 0
	if len(rows) > 0 {
		active = min(max(state.MentionActive, 0), len(rows)-1)
	}
	state.MentionActive = active
	if activeSig != nil && activeSig.Peek() != active {
		activeSig.Set(active)
	}

	ui.Column().Style(s.Width(s.Fill), s.Radius(RadiusControl), s.Background(p.Surface), s.BorderWidth(1), s.BorderColor(p.Hairline), s.Overflow(s.Clip)).
		Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Padding(Space4, Space5), s.Align(s.Center), s.Gap(Space4)).Children(func() {

				mono(ui.Text("Files")).Style(s.FontSize(TypeLabel), s.FontWeight(500), s.TextColor(p.InkStrong), s.SingleLine(true))
				ui.Box().Style(s.Grow(1))

				switch {
				case h.MentionLoading:

					ui.Text("Reading this project…").Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true))
				case h.MentionProblem != "":

					ui.Text(h.MentionProblem).Style(s.FontSize(TypeLabel), s.TextColor(p.Warn), s.SingleLine(true))
				case len(rows) > 0:
					// A count is data, not a keyboard legend: the marked
					// row below shows what Enter would take.

					mono(ui.Text(itoa(len(rows))+" files")).Style(s.FontSize(TypeBadge), s.TextColor(p.InkFaint), s.SingleLine(true))
				}
			})
			ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(220)).Children(func() {

				switch {
				case len(rows) > 0:
					for i, file := range rows {
						idx := i
						isActive := func() bool {
							if activeSig == nil {
								return idx == active
							}
							cur := min(max(activeSig.Get(), 0), len(rows)-1)
							return cur == idx
						}
						mentionRow(p, file, isActive, accept)
					}
				case h.MentionLoading:

					ui.Text("Reading this project…").Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Padding(Space6, Space5))
				case h.MentionProblem != "":

					ui.Text(h.MentionProblem).Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Padding(Space6, Space5))
				default:

					ui.Text("No file matches").Style(s.FontSize(TypeInput), s.TextColor(p.InkMuted), s.Padding(Space6, Space5))
				}
			})
		})
}

// mentionRow is one file. What the message will say is the path, so the row
// shows the name it is found by first and the folder it lives in second.
func mentionRow(p Palette, file MentionFile, active func() bool, accept func(MentionFile)) {
	row := ui.Row().Key("mention:"+file.Path).Style(s.Width(s.Fill), s.Padding(Space2, Space5), s.Align(s.Center), s.Gap(Space4)).
		OnClick(func() { accept(file) })
	// Only the highlighted mention is lifted; this picker has no hover state.
	// It still shares the sidebar's one selection surface (T50).
	row.Style(s.Background(func() s.Color {
		if active() {
			return p.SurfaceHi
		}
		return p.Surface
	}))
	row.Children(func() {

		ui.Text(file.Name).Style(s.FontSize(TypeInput), s.TextColor(p.Ink), s.SingleLine(true))
		if file.Dir != "" {

			ui.Text(file.Dir).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted), s.SingleLine(true))
		}
		ui.Box().Style(s.Grow(1))
		ui.Show(active, func() {
			// The return mark sits on the row Enter would take, so the
			// highlighted row explains the key without a footer sentence.

			ui.Icon(IconReturn).Label("Insert selected file").Style(s.FontSize(IconCompact), s.TextColor(p.Accent))
		})
	})
}
