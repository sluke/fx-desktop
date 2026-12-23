package chrome

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestShellDeduplicationAndZeroProse(t *testing.T) {
	h, _ := testHost()
	h.Conversation = true
	state := &ConversationState{}
	h.Main = func() {
		Conversation(state, ConversationHost{Send: func(string, []Attachment) bool { return true }})
	}
	ts := ui.NewTester(func() { Frame(h) }, 1440, 900)

	newBtn, ok := ts.Find("New Session")
	if !ok {
		t.Fatal("New Session action missing from icon rail")
	}
	if newBtn.X+newBtn.W > float32(iconRailWide)+1 {
		t.Fatalf("New Session button at %+v should live only in icon rail (width %d)", newBtn, iconRailWide)
	}

	mustNotHave(t, ts, h.Subtitle, "AGENT WORKSPACE")
}

func TestConsoleDrawerScopedToCenterColumn(t *testing.T) {
	h, sh := testHost()
	h.Conversation = true
	sh.InspectorOpen = true
	sh.ConsoleOpen = true
	h.Files = FileBrowserData{Root: "/proj"}
	h.Actions.RefreshFiles = noop
	h.Main = func() {
		ui.Text("center-work")
	}
	ts := ui.NewTester(func() { Frame(h) }, 1440, 900)

	consoleNote, ok := ts.Find("No runs")
	if !ok {
		t.Fatalf("console drawer missing\nhave: %v", ts.Texts())
	}
	sidebarNote, ok := ts.Find("Sessions")
	if !ok {
		t.Fatal("sidebar missing")
	}
	inspectorHead, ok := ts.Find("Refresh files")
	if !ok {
		t.Fatal("inspector missing")
	}
	if consoleNote.X <= sidebarNote.X+sidebarNote.W {
		t.Fatalf("console drawer %+v overlaps left sidebar %+v", consoleNote, sidebarNote)
	}
	if consoleNote.X+consoleNote.W > inspectorHead.X {
		t.Fatalf("console drawer %+v overlaps right inspector %+v", consoleNote, inspectorHead)
	}
}

func TestAskDialogAdvancedDisclosure(t *testing.T) {
	h, sh := testHost()
	sh.AskOpen = true
	sh.AskPrompt = "check layout"
	h.Actions.AskAdvanced = func(AskRequest) {}
	ts := ui.NewTester(func() { Frame(h) }, 1280, 900)

	mustHave(t, ts, "Model", "Effort", "Access")
	mustNotHave(t, ts, "Timeout (s)", "Provider order", "Context limits")

	if err := ts.Click("Toggle advanced options"); err != nil {
		t.Fatalf("click advanced disclosure: %v", err)
	}
	ts.Frame()

	mustHave(t, ts, "Fast mode", "Ultra mode", "Provider", "Provider order", "Timeout (s)", "Wait (min)", "Context limits")
}

func TestHistoryScopeSegmentedControl(t *testing.T) {
	h, sh := testHost()
	h.Actions.OpenHistory = noop
	sh.History = HistoryState{Open: true}
	var gotAction string
	h.History = HistoryHost{Run: func(a string) { gotAction = a }}
	ts := ui.NewTester(func() { Frame(h) }, 1280, 800)

	localBtn, ok := ts.Find("This workspace")
	if !ok {
		t.Fatal("This workspace segment missing")
	}
	allBtn, ok := ts.Find("All workspaces")
	if !ok {
		t.Fatal("All workspaces segment missing")
	}
	if localBtn.Y != allBtn.Y {
		t.Fatalf("scope segments should sit on one horizontal row: local=%+v all=%+v", localBtn, allBtn)
	}
	if err := ts.Click("All workspaces"); err != nil {
		t.Fatalf("click All workspaces: %v", err)
	}
	ts.Frame()
	if !sh.History.All || gotAction != "search" {
		t.Fatalf("scope click gave All=%v action=%q, want true / search", sh.History.All, gotAction)
	}
}
