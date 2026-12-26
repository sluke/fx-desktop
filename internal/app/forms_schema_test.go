package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/conversation"
)

// TestFormOneOfSchemaValidation verifies that malformed or over-constrained
// oneOf schemas are rejected rather than downgraded to free text or partially
// validated, while valid display metadata, enum, free text, Other, decline, and
// session isolation continue to work.
func TestFormOneOfSchemaValidation(t *testing.T) {
	for _, tc := range []struct{ name, options string }{
		{"empty", `[]`},
		{"null", `null`},
		{"object_not_array", `{"const":"red"}`},
		{"nested_constraint", `[{"const":"red","minLength":4},{"const":"blue"}]`},
		{"missing_const", `[{"title":"Red"}]`},
		{"empty_const", `[{"const":""}]`},
		{"null_const", `[{"const":null}]`},
		{"non_string_const", `[{"const":42}]`},
		{"duplicate_const", `[{"const":"red"},{"const":"red"}]`},
		{"null_element", `[null]`},
		{"wrong_item_type", `[{"const":"red","type":"number"}]`},
		{"non_string_title", `[{"const":"red","title":123}]`},
		{"too_many_options", `[{"const":"1"},{"const":"2"},{"const":"3"},{"const":"4"},{"const":"5"},{"const":"6"},{"const":"7"},{"const":"8"}]`},
	} {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			_, r := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string","oneOf":` + tc.options + `}}}`))
			if r != nil {
				t.Fatalf("invalid oneOf %s was accepted: %+v", tc.options, r.Questions)
			}
		})
	}

	t.Run("accept display metadata and Other", func(t *testing.T) {
		schema := `{"type":"object","required":["q"],"properties":{"q":{"type":"string","title":"Color?","description":"Pick one","oneOf":[{"const":"Red","title":"Red","description":"Warm","type":"string"},{"const":"Blue","title":"Blue"},{"const":"Other","title":"Other"}]}}}`
		sid, r := parseQuestions(formPacket(schema))
		if sid != "s" || r == nil || len(r.Questions) != 1 {
			t.Fatalf("valid oneOf rejected: sid=%q r=%+v", sid, r)
		}
		q := r.Questions[0]
		if len(q.Choices) != 3 || q.Custom != "Other" {
			t.Fatalf("unexpected question: %+v", q)
		}
		if out, extra, ok := formResult(r.Questions, map[string]string{"q": "Red"}); !ok || extra != "" || out["action"] != "accept" {
			t.Fatalf("valid choice refused: out=%v extra=%q ok=%t", out, extra, ok)
		}
		if out, extra, ok := formResult(r.Questions, map[string]string{"q": "Violet"}); !ok || !strings.Contains(extra, "Violet") || out["content"].(map[string]string)["q"] != "Other" {
			t.Fatalf("Other clarification broken: out=%v extra=%q ok=%t", out, extra, ok)
		}
		if out, extra, ok := formResult(r.Questions, nil); !ok || extra != "" || out["action"] != "decline" {
			t.Fatalf("decline broken: out=%v extra=%q ok=%t", out, extra, ok)
		}
	})

	t.Run("accept free text without choice constraint", func(t *testing.T) {
		_, r := parseQuestions(formPacket(`{"type":"object","required":["q"],"properties":{"q":{"type":"string","title":"Notes"}}}`))
		if r == nil || len(r.Questions) != 1 || len(r.Questions[0].Choices) != 0 {
			t.Fatalf("free text rejected: %+v", r)
		}
		if out, _, ok := formResult(r.Questions, map[string]string{"q": "free form"}); !ok || out["action"] != "accept" {
			t.Fatalf("free text answer rejected: %v %t", out, ok)
		}
	})
}

// TestFormPipeRejectsInvalidOneOfOnceAndAcceptsNextForm verifies end-to-end
// over an ACP pipe that an invalid oneOf request receives exactly one cancel
// response, cross-session forms are cancelled, and a subsequent valid form
// succeeds normally.
func TestFormPipeRejectsInvalidOneOfOnceAndAcceptsNextForm(t *testing.T) {
	client, requests, _, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	chat := &chatSession{client: client, ctx: ctx, ready: true, sessionID: "s", steering: true, byID: map[string]int{}}

	readWire := func() acp.Packet {
		t.Helper()
		ch := make(chan acp.Packet, 1)
		go func() {
			var p acp.Packet
			_ = requests.Decode(&p)
			ch <- p
		}()
		select {
		case p := <-ch:
			return p
		case <-ctx.Done():
			t.Fatal("timed out waiting for wire response")
			return acp.Packet{}
		}
	}

	// 1. Invalid nested constraint -> single cancel response.
	bad := acp.Packet{
		Method: "elicitation/create",
		ID:     json.RawMessage("10"),
		Params: json.RawMessage(`{"sessionId":"s","mode":"form","requestedSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"string","oneOf":[{"const":"red","minLength":4}]}}}}`),
	}
	chat.event(bad)
	resp1 := readWire()
	if string(resp1.ID) != "10" || !strings.Contains(string(resp1.Result), `"cancel"`) {
		t.Fatalf("invalid oneOf response = id:%s result:%s", resp1.ID, resp1.Result)
	}
	if chat.snapshot().Permission != nil {
		t.Fatal("invalid oneOf enqueued a permission")
	}

	// 2. Cross-session form -> single cancel response.
	wrongSession := acp.Packet{
		Method: "elicitation/create",
		ID:     json.RawMessage("11"),
		Params: json.RawMessage(`{"sessionId":"other","mode":"form","requestedSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"string","enum":["a","b"]}}}}`),
	}
	chat.event(wrongSession)
	resp2 := readWire()
	if string(resp2.ID) != "11" || !strings.Contains(string(resp2.Result), `"cancel"`) {
		t.Fatalf("cross-session response = id:%s result:%s", resp2.ID, resp2.Result)
	}

	// 3. Subsequent valid oneOf form -> accepted and answered normally.
	good := acp.Packet{
		Method: "elicitation/create",
		ID:     json.RawMessage("12"),
		Params: json.RawMessage(`{"sessionId":"s","mode":"form","requestedSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"string","title":"Pick","oneOf":[{"const":"red","title":"Red"},{"const":"blue","title":"Blue"}]}}}}`),
	}
	chat.event(good)
	snap := chat.snapshot()
	if snap.Permission == nil || snap.Permission.ID != "12" {
		t.Fatalf("valid follow-up form not enqueued: %+v", snap.Permission)
	}
	chat.answerForm("12", map[string]conversation.FormAnswer{"q": {Text: "blue"}})
	resp3 := readWire()
	if string(resp3.ID) != "12" || !strings.Contains(string(resp3.Result), `"accept"`) || !strings.Contains(string(resp3.Result), `"blue"`) {
		t.Fatalf("valid form response = id:%s result:%s", resp3.ID, resp3.Result)
	}
}
