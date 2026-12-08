package chrome

import (
	"fmt"
	"strings"
	"testing"

	"fx-desktop/internal/history"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSuccessorConfigClickUsesLatestOptionID(t *testing.T) {
	state := ConversationState{}
	var sent [][2]string
	host := ConversationHost{Ready: true, Configs: fixtureConfigs(), SetConfig: func(id, value string) {
		sent = append(sent, [2]string{id, value})
	}}
	ts, publish := testPublishedConversation(&state, &host, 1000, 700)
	ts.Frame()
	host.Configs = fixtureConfigs()
	host.Configs[2].ID = "permission-policy"
	publish()
	if err := ts.Click("Ask"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if state.ConfigOpen != "permission-policy" {
		t.Fatalf("picker ID after publishing renamed mode = %q, want permission-policy", state.ConfigOpen)
	}
	if err := ts.Click("Select Session Mode: Code"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0] != [2]string{"permission-policy", "code"} {
		t.Fatalf("setting commands = %v, want one current ID/value", sent)
	}
}

func TestSuccessorFilterKeepsFocusAcrossUnrelatedPublish(t *testing.T) {
	state := ConversationState{}
	model := fixtureConfigs()[1]
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("model-%d", i)
		model.Options = append(model.Options, ConfigChoice{Value: id, Name: id})
	}
	host := ConversationHost{Ready: true, Configs: []ConfigOption{model}, SetConfig: func(string, string) {}}
	ts, publish := testPublishedConversation(&state, &host, 1000, 760)
	ts.Frame()
	if err := ts.Click("glm-5.3-flash"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Click("Filter…"); err != nil {
		t.Fatal(err)
	}
	ts.Type("model")
	if state.ConfigQuery != "model" {
		t.Fatalf("initial query = %q", state.ConfigQuery)
	}
	host.Messages = []ChatMessage{{ID: 1, Role: "assistant", Text: "background publish"}}
	publish()
	ts.Type("-1")
	if state.ConfigQuery != "model-1" || state.Draft != "" {
		t.Fatalf("query = %q, draft = %q after publish; want model-1, empty", state.ConfigQuery, state.Draft)
	}
}

func TestSuccessorReviewWidthFollowsWindow(t *testing.T) {
	newHost := func() Host {
		host, sh := testHost()
		sh.ReviewOpen = true
		host.Review = ReviewData{Open: true, Workspace: WorkspaceRepo, Branch: "review-branch"}
		return host
	}
	reviewLeft := func(ts *ui.Tester) float32 {
		ts.Frame()
		ts.Frame()
		box, ok := ts.Find("Clean · review-branch")
		if !ok {
			t.Fatal("review drawer missing")
		}
		return box.X
	}
	wideHost := newHost()
	resized, _ := testPublishedHost(&wideHost, 1280, 800)
	reviewLeft(resized)
	resized.Resize(720, 480)
	got := reviewLeft(resized)
	narrowHost := newHost()
	narrow, _ := testPublishedHost(&narrowHost, 720, 480)
	want := reviewLeft(narrow)
	if got != want {
		t.Fatalf("review starts at x=%.0f after resize, want %.0f (direct mount at same size)", got, want)
	}
}

func TestStreamingMarkdownIncrementalAndCopyButton(t *testing.T) {
	state := ConversationState{}
	host := ConversationHost{
		Ready: true,
		Busy:  true,
		Messages: []ChatMessage{
			{ID: 1, Role: "user", Text: "Explain incremental rendering"},
			{ID: 2, Role: "assistant", Text: "## Intro\nFirst paragraph.", Done: false},
		},
	}
	ts, publish := testPublishedConversation(&state, &host, 1000, 700)
	ts.Frame()
	if !ts.HasText("First paragraph.") {
		t.Fatal("initial streaming markdown did not render")
	}
	if _, ok := ts.Find("Copy response"); ok {
		t.Fatal("Copy response appeared while assistant message was still streaming")
	}
	host.Messages[1].Text += "\n\n## Second\nAdded incrementally."
	publish()
	if !ts.HasText("Added incrementally.") {
		t.Fatal("incremental streaming update did not render")
	}
	host.Busy = false
	host.Messages[1].Done = true
	publish()
	if err := ts.Click("Copy response"); err != nil {
		t.Fatalf("Copy response missing after streaming ended: %v", err)
	}
}

func TestConversationHostCalledOncePerTick(t *testing.T) {
	state := ConversationState{}
	calls := 0
	host := ConversationHost{
		Ready:   true,
		Busy:    true,
		Configs: fixtureConfigs(),
		Messages: []ChatMessage{
			{ID: 1, Role: "user", Text: "hello"},
			{ID: 2, Role: "assistant", Text: "streaming", Done: false},
		},
	}
	rev := ui.NewSignal(uint64(0))
	ts := ui.NewTester(func() {
		ConversationFrom(&state, func() uint64 { return 1 }, rev.Get, func() ConversationHost {
			calls++
			return host
		})
	}, 1000, 700)
	ts.Frame()
	ts.Frame()
	calls = 0
	host.Messages[1].Text = "streaming delta 1"
	rev.Set(1)
	ts.Frame()
	if calls != 1 {
		t.Fatalf("host() called %d times on streaming tick, want 1", calls)
	}
}

func TestDialogsKeepFocusAcrossStreamingPublish(t *testing.T) {
	t.Run("History", func(t *testing.T) {
		h, sh := testHost()
		h.Actions.OpenHistory = noop
		sh.History = HistoryState{
			Open:   true,
			Paging: history.Paging{Loaded: true, Entries: []HistorySession{{ID: "s1", Title: "Alpha session"}}},
		}
		ts, publish := testPublishedHost(&h, 1280, 800)
		if err := ts.Click("Search history titles"); err != nil {
			t.Fatal(err)
		}
		ts.Type("alp")
		h.Agent.Status = "streaming 1"
		publish()
		ts.Type("ha")
		if got := sh.History.DraftQuery; got != "alpha" {
			t.Fatalf("history query = %q, want alpha", got)
		}
	})

	t.Run("Ask", func(t *testing.T) {
		h, sh := testHost()
		sh.AskOpen = true
		ts, publish := testPublishedHost(&h, 1280, 800)
		if err := ts.Click("Prompt"); err != nil {
			t.Fatal(err)
		}
		ts.Type("check ")
		h.Agent.Status = "streaming 1"
		publish()
		ts.Type("tests")
		if got := sh.AskPrompt; got != "check tests" {
			t.Fatalf("ask prompt = %q, want check tests", got)
		}
	})

	t.Run("Management", func(t *testing.T) {
		h, sh := testHost()
		h.Actions.ManageWorkspace = noop
		sh.Tools = ManagementState{Open: true, Page: "MCP", Transport: "stdio", Period: "month", Ultra: "default"}
		ts, publish := testPublishedHost(&h, 1280, 800)
		if err := ts.Click("Server name"); err != nil {
			t.Fatal(err)
		}
		ts.Type("my-")
		h.Agent.Status = "streaming 1"
		publish()
		ts.Type("srv")
		if got := sh.Tools.Name; got != "my-srv" {
			t.Fatalf("management server name = %q, want my-srv", got)
		}
	})
}

func TestDarkToEmeraldRepaintsFrameBody(t *testing.T) {
	h, _ := testHost()
	var mainBG s.Color
	h.Main = func() {
		mainBG = ui.Current().Theme().Background
		ui.Text("Work surface")
	}
	h.Appearance = "dark"
	_, publish := testPublishedHost(&h, 1280, 800)
	if mainBG != palette(ui.DarkTheme()).Window {
		t.Fatalf("initial dark bg = %v, want %v", mainBG, palette(ui.DarkTheme()).Window)
	}
	h.Appearance = "emerald"
	publish()
	if mainBG != emeraldPalette.Window {
		t.Fatalf("after dark->emerald bg = %v, want %v", mainBG, emeraldPalette.Window)
	}
	h.Appearance = "dark"
	publish()
	if mainBG != palette(ui.DarkTheme()).Window {
		t.Fatalf("after emerald->dark bg = %v, want %v", mainBG, palette(ui.DarkTheme()).Window)
	}
}

func TestToggleReviewPreservesComposerSelection(t *testing.T) {
	state := ConversationState{}
	chost := ConversationHost{Ready: true}
	h, sh := testHost()
	h.Conversation = true
	h.Review = ReviewData{Workspace: WorkspaceRepo, Branch: "main"}
	h.Main = func() {
		ConversationFrom(&state, func() uint64 { return 1 }, func() uint64 { return 0 }, func() ConversationHost { return chost })
	}
	ts, publish := testPublishedHost(&h, 1280, 800)
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	sh.ReviewOpen = true
	h.Review.Open = true
	publish()
	ts.Type("X")
	if got := state.Draft; got != "abcdXf" {
		t.Fatalf("draft after opening Review = %q, want abcdXf", got)
	}
}

func TestReviewCommitInputSurvivesUpdatesAndClearsOnCommit(t *testing.T) {
	h, sh := testHost()
	sh.ReviewOpen = true
	h.Review = ReviewData{
		Open:      true,
		Workspace: WorkspaceRepo,
		Branch:    "main",
		Changes:   []Change{{Path: "a.go", Kind: "M"}},
	}
	h.Actions.Commit = func() {}
	ts, publish := testPublishedHost(&h, 1280, 800)
	if err := ts.Click("Commit message"); err != nil {
		t.Fatal(err)
	}
	ts.Type("feat: ")
	// Change count and GitWriteBusy both mutate while typing.
	h.Review.Changes = append(h.Review.Changes, Change{Path: "b.go", Kind: "A"})
	sh.GitWriteBusy = true
	publish()
	sh.GitWriteBusy = false
	publish()
	ts.Type("keep focus")
	if got := sh.CommitMsg; got != "feat: keep focus" {
		t.Fatalf("commit message = %q, want feat: keep focus", got)
	}
	// Simulating host clearing CommitMsg after successful commit must sync back to the input.
	sh.CommitMsg = ""
	publish()
	ts.Type("next")
	if got := sh.CommitMsg; got != "next" {
		t.Fatalf("commit message after clear = %q, want next", got)
	}
}

func TestConfigPickerAndAdvancedPanelMutuallyExclusive(t *testing.T) {
	state := ConversationState{AdvancedOpen: true}
	host := ConversationHost{
		Ready:       true,
		Configs:     fixtureConfigs(),
		SetConfig:   func(string, string) {},
		SetAdvanced: func(string, bool, bool) {},
	}
	ts, _ := testPublishedConversation(&state, &host, 1000, 700)
	ts.Frame()
	if !ts.HasText("Reasoning and speed") {
		t.Fatal("advanced settings did not open")
	}
	if err := ts.Click("Ask"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if state.AdvancedOpen {
		t.Fatal("opening a config picker did not close AdvancedOpen")
	}
	if state.ConfigOpen == "" {
		t.Fatal("config picker did not open")
	}
}

func TestBusyComposerRevealsSendWhenDraftTyped(t *testing.T) {
	state := ConversationState{}
	host := ConversationHost{
		Ready: true,
		Busy:  true,
		Stop:  func() {},
		Send:  func(string, []Attachment) bool { return true },
	}
	ts, _ := testPublishedConversation(&state, &host, 1000, 700)
	ts.Frame()
	if ts.HasText("Send") {
		t.Fatal("Send button should be hidden while busy with empty draft")
	}
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("follow-up")
	ts.Frame()
	if !ts.HasText("Send") {
		t.Fatal("Send button did not appear when typing draft while busy")
	}
	for range len("follow-up") {
		ts.Key(0, ui.KeyBackspace)
	}
	ts.Frame()
	if ts.HasText("Send") {
		t.Fatal("Send button did not hide when draft was cleared back to empty")
	}
}

func BenchmarkStreamingMarkdownScaling(b *testing.B) {
	const sections = 40
	var sb strings.Builder
	for i := 0; i < sections; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nParagraph with **bold** and `code` and [link](https://example.com/%d).\n\n```go\nfunc f%d() int { return %d }\n```\n\n", i, i, i, i)
	}
	base := sb.String()
	state := ConversationState{}
	host := ConversationHost{
		Ready: true,
		Busy:  true,
		Messages: []ChatMessage{
			{ID: 1, Role: "user", Text: "Write a detailed guide"},
			{ID: 2, Role: "assistant", Text: base, Done: false},
		},
	}
	ts, publish := testPublishedConversation(&state, &host, 1000, 700)
	ts.Frame()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if i%2 == 0 {
			host.Messages[1].Text = base + " token-a"
		} else {
			host.Messages[1].Text = base + " token-b"
		}
		publish()
	}
}