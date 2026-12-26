package chrome

import (
	"testing"

	"fx-desktop/internal/conversation"
	"github.com/egoist/mygo/ui"
)

func TestFx021FormAndRetryControls(t *testing.T) {
	state := ConversationState{Draft: "keep this"}
	var answers map[string]conversation.FormAnswer
	h := ConversationHost{Ready: true, Busy: true, Permission: &ChatPermission{ID: "q", Questions: []conversation.Question{{Key: "answer_1", Title: "Choose a color", Choices: []string{"Red", "Blue", "Other"}, Custom: "Other"}}}, AnswerForm: func(id string, a map[string]conversation.FormAnswer) {
		if id != "q" {
			t.Fatal(id)
		}
		answers = a
	}}
	ts, publish := testPublishedConversation(&state, &h, 720, 480)
	mustHave(t, ts, "Choose a color", "Submit answers", "Decline")
	if err := ts.Click("Other"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	if err := ts.Click("Answer Choose a color"); err != nil {
		t.Fatal(err)
	}
	ts.Type("Violet")
	if err := ts.Click("Submit answers"); err != nil {
		t.Fatal(err)
	}
	if answers["answer_1"] != (conversation.FormAnswer{Text: "Violet", Custom: true}) || state.Draft != "keep this" {
		t.Fatalf("answers=%v draft=%s", answers, state.Draft)
	}
	h.Permission = nil
	h.Busy = false
	h.Problem = "Request failed"
	h.EditFailed = noop
	count := 0
	h.RetryFailed = func() { count++ }
	h.SwitchProvider = noop
	publish()
	mustHave(t, ts, "Retry", "Edit", "Provider")
	if err := ts.Click("Retry"); err != nil || count != 1 {
		t.Fatal(err, count)
	}
	h.ConfigChanging = true
	publish()
	_ = ts.Click("Retry")
	if count != 1 {
		t.Fatal("retried during provider change")
	}
}

func TestFx021QuickAskToolDetails(t *testing.T) {
	h, sh := testHost()
	sh.AskOpen = true
	sh.AskOutput = "Reply"
	h.Actions.AskAdvanced = func(AskRequest) {}
	ts, publish := testPublishedHost(&h, 1024, 768)
	sh.AskToolDetails = "read_file · fixture"
	publish()
	for range 12 {
		ts.Scroll(ui.Point{X: 512, Y: 360}, 0, 220)
		ts.Frame()
	}
	if err := ts.Click("Tool calls"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	mustHave(t, ts, "read_file · fixture")
	if !skillMatches(SkillInfo{Name: "分析", Description: "Market research"}, "research 分析") {
		t.Fatal("word search failed")
	}
}

func TestFx021LiveToolGroups(t *testing.T) {
	h := ConversationHost{Ready: true, TranscriptSeq: 1, Messages: []ChatMessage{{ID: 1, Role: "tool", ToolName: "read_file", Title: "First read", Status: "completed", Done: true}}}
	ts, publish := testPublishedConversation(&ConversationState{}, &h, 800, 600)
	h.Messages = append(h.Messages, ChatMessage{ID: 2, Role: "tool", ToolName: "read_file", Status: "pending", Title: "Second read"}, ChatMessage{ID: 3, Role: "assistant", Text: "Next response", Done: true})
	h.TranscriptSeq++
	publish()
	mustHave(t, ts, "File reads (2)", "1 pending", "Next response")
	if err := ts.Click("File reads (2)"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	mustHave(t, ts, "First read", "Second read")
	h.Messages[1].Status = "failed"
	h.Messages[1].Done = true
	publish()
	mustHave(t, ts, "1 failed")
}
