package chrome

import (
	"testing"
)

// The stop square and the send arrow sit side by side in the composer. One
// of them drawn as a text glyph would sit on the baseline and the pair
// would not line up.
func TestComposerStopAndSendButtonsLineUp(t *testing.T) {
	state := ConversationState{Draft: "follow up"}
	h := ConversationHost{Ready: true, Busy: true}
	ts, publish := testPublishedConversation(&state, &h, float32(1000), float32(620))
	ts.Frame()
	stop, ok := ts.Find("Stop response")
	if !ok {
		t.Fatal("the stop button is missing")
	}
	send, ok := ts.Find("Send message")
	if !ok {
		t.Fatal("the send button is missing")
	}
	if stop.W != send.W || stop.H != send.H {
		t.Fatalf("the two buttons differ in size: %+v vs %+v", stop, send)
	}
	if stop.Y != send.Y {
		t.Fatalf("the two buttons do not line up: %.2f vs %.2f", stop.Y, send.Y)
	}
	h.Thought = "working"
	publish()
	mustHave(t, ts, "Stop response")
	mustNotHave(t, ts, "Send message")
}

func TestComposerRowDynamicKeyStableForTranscriptOnly(t *testing.T) {
	state := ConversationState{Draft: "hello"}
	base := ConversationHost{
		Ready: true, Configs: fixtureConfigs(), Modes: fixtureModes(), Mode: "ask",
		Messages: []ChatMessage{{ID: 1, Role: "user", Text: "first", Done: true}},
	}
	key := composerRowDynamicKey(base, &state)
	other := base
	other.Messages = append(other.Messages, ChatMessage{ID: 2, Role: "assistant", Text: "reply", Done: true})
	if got := composerRowDynamicKey(other, &state); got != key {
		t.Fatalf("composer row key changed for transcript-only publish:\n%q\n%q", key, got)
	}
}
