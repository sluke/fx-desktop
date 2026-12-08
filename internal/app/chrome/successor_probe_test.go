package chrome

import (
	"fmt"
	"testing"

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