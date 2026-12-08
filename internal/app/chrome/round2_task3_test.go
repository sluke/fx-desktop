package chrome

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/history"
)

func TestRound2Task3ReviewSelectionKeepsIndexKeyStable(t *testing.T) {
	h := Host{
		Review: ReviewData{
			Open:      true,
			Workspace: WorkspaceRepo,
			GitGen:    3,
			Changes: []Change{
				{Path: "a.go", Kind: "M", Adds: 2},
				{Path: "b.go", Kind: "M", Adds: 5},
			},
			Selected: "a.go",
		},
	}
	k1 := reviewIndexKey(h)
	h.Review.Selected = "b.go"
	k2 := reviewIndexKey(h)
	if k1 != k2 {
		t.Fatalf("reviewIndexKey changed on file selection: %q -> %q", k1, k2)
	}

	empty := Host{Review: ReviewData{Workspace: WorkspaceRepo}}
	nonEmpty := Host{Review: ReviewData{Workspace: WorkspaceRepo, Changes: []Change{{Path: "a.go"}}}}
	if reviewDiffKey(empty) == reviewDiffKey(nonEmpty) {
		t.Fatal("reviewDiffKey must distinguish empty vs non-empty Changes when Selected is empty")
	}
}

func TestRound2Task3ConsoleExpandRestoreKeepsMainMounted(t *testing.T) {
	h, sh := testHost()
	mounts := 0
	h.Main = func() {
		mounts++
		ui.Text("MAIN-BODY")
	}
	h.Console = ConsoleData{
		Runs: []ConsoleRun{{ID: 1, Title: "fx doctor"}},
		Body: func() { ui.Text("CONSOLE-BODY") },
	}
	sh.ConsoleOpen = true
	sh.ConsoleRun = 1

	ts, _ := testPublishedHost(&h, 1280, 800)
	if mounts != 1 {
		t.Fatalf("initial mounts = %d, want 1", mounts)
	}
	if err := ts.Click("Expand console"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if !sh.ConsoleExpanded {
		t.Fatal("expected ConsoleExpanded = true")
	}
	if err := ts.Click("Restore console"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if sh.ConsoleExpanded {
		t.Fatal("expected ConsoleExpanded = false")
	}
	if mounts != 1 {
		t.Fatalf("main body remounted on console expand/restore: mounts = %d, want 1", mounts)
	}
}

func TestRound2Task3HistoryRadioUpdatesStateBeforeRunAndClearResetsDraft(t *testing.T) {
	h, sh := testHost()
	sh.History.Open = true
	sh.History.DraftQuery = "alpha"
	sh.History.Query = "alpha"
	sh.History.Entries = []history.Session{{ID: "s1", Title: "alpha session"}}
	var seenAll []bool
	var seenDraft []string
	h.Actions.OpenHistory = noop
	h.History = HistoryHost{
		Run: func(action string) {
			if action == "search" {
				seenAll = append(seenAll, sh.History.All)
				seenDraft = append(seenDraft, sh.History.DraftQuery)
			}
		},
	}

	ts, _ := testPublishedHost(&h, 1280, 800)
	if err := ts.Click("All workspaces"); err != nil {
		t.Fatal(err)
	}
	if len(seenAll) != 1 || !seenAll[0] {
		t.Fatalf("Radio OnChange saw state.All=%v, want [true]", seenAll)
	}
	if err := ts.Click("Clear history search"); err != nil {
		t.Fatal(err)
	}
	if sh.History.DraftQuery != "" || len(seenDraft) < 2 || seenDraft[len(seenDraft)-1] != "" {
		t.Fatalf("Clear did not reset DraftQuery before search: draft=%q history=%v", sh.History.DraftQuery, seenDraft)
	}
}

func TestRound2Task3JSONInlineQuotesAndPayloadCacheBounds(t *testing.T) {
	lines, ok := formatJSON(`{"tags":["a,b","c"]}`)
	if !ok {
		t.Fatal("expected JSON with comma inside quoted string to parse")
	}
	found := false
	for _, l := range lines {
		if l.key == `"tags"` && l.value == `["a,b", "c"]` {
			found = true
		}
	}
	if !found {
		t.Fatalf("inlineJSON mangled quoted comma: %+v", lines)
	}

	state := ConversationState{}
	// Non-JSON payload must not be cached.
	if _, _, ok := payloadLines(&state, ChatMessage{ID: 1, Text: "plain output"}); ok {
		t.Fatal("plain text should not parse as JSON")
	}
	if len(state.Payloads) != 0 {
		t.Fatalf("non-JSON payload was cached: len=%d", len(state.Payloads))
	}

	// Giant JSON payload retains at most maxToolOutputLines lines while counting omitted lines.
	var sb strings.Builder
	sb.WriteString("[")
	for i := 0; i < 200; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"k":%d}`, i)
	}
	sb.WriteString("]")
	capped, omitted, ok := payloadLines(&state, ChatMessage{ID: 2, Text: sb.String()})
	if !ok || len(capped) != maxToolOutputLines || omitted <= 0 {
		t.Fatalf("formatJSONCapped got len=%d omitted=%d ok=%v", len(capped), omitted, ok)
	}

	// Cache stays bounded at maxPayloadCacheEntries.
	for i := uint64(10); i < 10+maxPayloadCacheEntries+20; i++ {
		payloadLines(&state, ChatMessage{ID: i, Text: fmt.Sprintf(`{"n":%d}`, i)})
	}
	if len(state.Payloads) > maxPayloadCacheEntries {
		t.Fatalf("Payloads grew unbounded: %d > %d", len(state.Payloads), maxPayloadCacheEntries)
	}
}

func TestRound2Task3MentionKeyDownClampsToRows(t *testing.T) {
	state := &ConversationState{MentionOpen: true, MentionQuery: ""}
	h := ConversationHost{
		MentionEpoch: 1,
		MentionFiles: []MentionFile{
			{Name: "a.go", Path: "a.go"},
			{Name: "b.go", Path: "b.go"},
		},
	}
	for range 10 {
		if !mentionKey(state, h, ui.TextKey{Key: ui.KeyDown}, func(MentionFile) {}) {
			t.Fatal("expected KeyDown to be handled")
		}
	}
	if state.MentionActive != 1 {
		t.Fatalf("MentionActive = %d, want clamped to 1", state.MentionActive)
	}
}

func TestRound2Task3PermissionCardStoppingUpdatesReactively(t *testing.T) {
	state := &ConversationState{}
	clicks := 0
	h := ConversationHost{
		Ready: true,
		Permission: &ChatPermission{
			ID:      "perm-1",
			Title:   "Run command",
			Options: []PermissionOption{{ID: "allow", Name: "Allow once"}},
		},
		ChoosePermission: func(id, opt string) { clicks++ },
	}
	rev := ui.NewSignal(uint64(1))
	ts := ui.NewTester(func() {
		ConversationFrom(state, func() uint64 { return 1 }, rev.Get, func() ConversationHost { return h })
	}, 900, 600)
	ts.Frame()

	// Transition Stopping=true without changing Permission.ID.
	h.Stopping = true
	rev.Set(2)
	ts.Frame()
	_ = ts.Click("Allow once")
	if clicks != 0 {
		t.Fatalf("stopping permission button still dispatched click (%d)", clicks)
	}
}
