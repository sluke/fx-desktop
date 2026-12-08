package chrome

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestRound2Task1ConversationSwapRemountsAndGuardsNilExpanded(t *testing.T) {
	state := ConversationState{}
	host := ConversationHost{
		Ready: true,
		Messages: []ChatMessage{
			{ID: 1, Role: "tool", Title: "shell", Text: "ok", Status: "done"},
		},
	}
	var convKey uint64 = 1
	rev := ui.NewSignal(uint64(1))
	ts := ui.NewTester(func() {
		ConversationFrom(&state, func() uint64 {
			rev.Get()
			return convKey
		}, rev.Get, func() ConversationHost { return host })
	}, 900, 640)
	ts.Frame()

	// Simulate New Session / Resume: zero ConversationState (nil Expanded) and bump convKey.
	state = ConversationState{}
	convKey++
	rev.Set(rev.Peek() + 1)
	ts.Frame()

	if state.Expanded == nil {
		t.Fatal("ConversationFrom did not remount and reinitialize Expanded after conversation key bump")
	}

	// Even if Expanded is nil directly, clicking a tool row must not panic.
	state.Expanded = nil
	if err := ts.Click("shell"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if !state.Expanded[1] {
		t.Fatal("clicking tool row with nil Expanded did not toggle expansion")
	}
}

func TestRound2Task1ThemeSwitchPreservesShellRefresh(t *testing.T) {
	sh := &ShellState{SidebarOpen: true}
	h := Host{
		Shell:      sh,
		Appearance: "light",
		Actions:    Actions{Ask: func(string) {}},
		Main:       func() { ui.Text("body") },
	}
	remountKey := ui.NewSignal(1)
	ts := ui.NewTester(func() {
		ui.DynamicOn(remountKey.Get, func(int) {
			FrameFrom(func() Host { return h })
		})
	}, 1000, 700)
	ts.Frame()

	// Remount FrameFrom via DynamicOn (just like fullscreen/root remounts):
	// new mountFrame installs sh.redraw before old mountFrame's ui.OnCleanup runs.
	h.Appearance = "dark"
	remountKey.Set(2)
	ts.Frame()

	if sh.redraw == nil {
		t.Fatal("sh.redraw was cleared by previous mountFrame cleanup after remount")
	}
	sh.AskOpen = true
	sh.requestRefresh()
	ts.Frame()
	if !ts.HasText("Quick ask") {
		t.Fatal("Quick ask dialog did not open via sh.requestRefresh() after remount")
	}
}

func TestRound2Task1ModalCloseReopenAndToolsCloseCallback(t *testing.T) {
	closedTools := 0
	sh := &ShellState{SidebarOpen: true}
	h := Host{
		Shell:      sh,
		Appearance: "light",
		Main:       func() { ui.Text("body") },
		Actions: Actions{
			Ask: func(string) {},
			ManageWorkspace: func() {
				sh.Tools.Open = true
				sh.requestRefresh()
			},
		},
		Management: ManagementHost{
			Close: func() { closedTools++ },
		},
	}
	ts, _ := testPublishedHost(&h, 1000, 700)
	ts.Frame()

	// Open Quick Ask, close via Cancel, then immediately reopen.
	sh.AskOpen = true
	sh.requestRefresh()
	ts.Frame()
	if !ts.HasText("Quick ask") {
		t.Fatal("Quick ask did not open initially")
	}
	if err := ts.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if sh.AskOpen {
		t.Fatal("AskOpen remained true after Cancel")
	}
	sh.AskOpen = true
	sh.requestRefresh()
	ts.Frame()
	if !ts.HasText("Quick ask") {
		t.Fatal("Quick ask could not reopen after Cancel")
	}
	if err := ts.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()

	// Open Workspace Tools and close via Escape; ManagementHost.Close must run.
	sh.Tools.Open = true
	sh.requestRefresh()
	ts.Frame()
	if !ts.HasText("Workspace tools") {
		t.Fatal("Workspace tools did not open")
	}
	ts.Key(0, ui.KeyEscape)
	ts.Frame()
	if sh.Tools.Open {
		t.Fatal("Tools.Open remained true after Escape")
	}
	if closedTools != 1 {
		t.Fatalf("ManagementHost.Close calls after Escape = %d, want 1", closedTools)
	}
}

func TestRound2Task1ManagementControlsWork(t *testing.T) {
	sh := &ShellState{
		SidebarOpen: false,
		Tools: ManagementState{
			Open:      true,
			Page:      "Rules",
			AllowKind: "tool",
			Skills: []SkillInfo{
				{Name: "alpha-skill", Description: "first", Source: "workspace"},
				{Name: "beta-skill", Description: "second", Source: "global"},
			},
			Live: []LiveAgent{
				{CLIRef: "sess-live-42", UIKey: "sess-live-42", Name: "Worker 42", State: "running"},
			},
		},
	}
	h := Host{
		Shell:      sh,
		Appearance: "light",
		Actions:    Actions{ManageWorkspace: func() {}},
		Main:       func() { ui.Text("body") },
	}
	ts, publish := testPublishedHost(&h, 1000, 760)
	ts.Frame()

	// Rules: switch AllowKind from "tool" to "command" and verify pattern field appears.
	if ts.HasText("Command, URL or domain") {
		t.Fatal("pattern field should not be shown when AllowKind is tool")
	}
	if err := ts.Click("Command"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if !ts.HasText("Command, URL or domain") {
		t.Fatal("switching AllowKind to command did not reveal pattern field")
	}

	// Skills: filter live.
	if err := ts.Click("Tools: Skills"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if !ts.HasText("alpha-skill") || !ts.HasText("beta-skill") {
		t.Fatal("expected both skills before filtering")
	}
	if err := ts.Click("Filter skills"); err != nil {
		t.Fatal(err)
	}
	ts.Type("beta")
	ts.Frame()
	if ts.HasText("alpha-skill") || !ts.HasText("beta-skill") {
		t.Fatal("Skills filter did not filter reactively")
	}

	// Sessions: clicking Select updates SessionID input.
	if err := ts.Click("Tools: Sessions"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if err := ts.Click("Select sess-live-42"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if sh.Tools.SessionID != "sess-live-42" {
		t.Fatalf("SessionID = %q, want sess-live-42", sh.Tools.SessionID)
	}
	if !ts.HasText("sess-live-42") {
		t.Fatal("Session id input did not reflect selected live session")
	}

	// GitHub: publishing GitHub output updates the dialog.
	if err := ts.Click("Tools: GitHub"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	sh.Tools.GitHub.Output = "PR #99 drafted"
	sh.Tools.GitHub.Generation++
	publish()
	ts.Frame()
	if !ts.HasText("PR #99 drafted") {
		t.Fatal("GitHub tab did not render updated GitHub.Output")
	}
}

func TestRound2Task1TerminalMainNotRemountedAndSessionBarUpdates(t *testing.T) {
	mounts := 0
	sh := &ShellState{SidebarOpen: false}
	h := Host{
		Shell:        sh,
		Appearance:   "light",
		Conversation: false,
		SessionBar:   SessionBar{Name: "Term A", Branch: "main", Running: true},
		Main: func() {
			mounts++
			ui.Text("terminal surface")
		},
	}
	ts, publish := testPublishedHost(&h, 1000, 700)
	ts.Frame()
	if mounts != 1 {
		t.Fatalf("initial terminal Main mounts = %d, want 1", mounts)
	}
	if !ts.HasText("Term A") {
		t.Fatal("initial SessionBar name not rendered")
	}

	// Background publish updating SessionBar must NOT remount Main, but MUST update SessionBar.
	h.SessionBar.Name = "Term B"
	publish()
	ts.Frame()
	if mounts != 1 {
		t.Fatalf("terminal Main remounted on background publish: mounts = %d, want 1", mounts)
	}
	if !ts.HasText("Term B") {
		t.Fatal("SessionBar did not update on publish")
	}
}

func TestRound2Task1StopNilGuardAndNegativeItoa(t *testing.T) {
	if got := itoa(-1); got != "-1" {
		t.Fatalf("itoa(-1) = %q, want \"-1\"", got)
	}
	if got := itoa(-15); got != "-15" {
		t.Fatalf("itoa(-15) = %q, want \"-15\"", got)
	}

	state := ConversationState{}
	host := ConversationHost{
		Ready: true,
		Busy:  true,
		Stop:  nil, // nil Stop must be disabled and never panic on click
	}
	ts, _ := testPublishedConversation(&state, &host, 900, 640)
	ts.Frame()
	_ = ts.Click("Stop")
	ts.Frame()
}
