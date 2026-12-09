package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
)

func promptTextsFromPacket(t *testing.T, p acp.Packet) (string, []string) {
	t.Helper()
	var params struct {
		Prompt []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Resource *struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"prompt"`
	}
	if err := json.Unmarshal(p.Params, &params); err != nil {
		t.Fatalf("unmarshal prompt params: %v (%s)", err, p.Params)
	}
	var text string
	var resources []string
	for _, b := range params.Prompt {
		switch b.Type {
		case "text":
			text = b.Text
		case "resource":
			if b.Resource != nil {
				resources = append(resources, b.Resource.Text)
			}
		}
	}
	return text, resources
}

func TestChatPausedQueueAfterStopRequiresExplicitResume(t *testing.T) {
	client, requests, replies, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	chat := &chatSession{client: client, ctx: ctx, ready: true, sessionID: "s", byID: map[string]int{}}

	read := func() acp.Packet {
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
			t.Fatal("timed out waiting for wire packet")
			return acp.Packet{}
		}
	}
	reply := func(p acp.Packet, reason string, inTok, outTok int) {
		t.Helper()
		res := map[string]any{"stopReason": reason}
		if inTok > 0 || outTok > 0 {
			res["usage"] = map[string]int{"inputTokens": inTok, "outputTokens": outTok}
		}
		if err := replies.Encode(map[string]any{"jsonrpc": "2.0", "id": p.ID, "result": res}); err != nil {
			t.Fatal(err)
		}
	}

	if !chat.submit("A", nil, nil) {
		t.Fatal("A refused")
	}
	a := read()
	if got, _ := promptTextsFromPacket(t, a); got != "A" {
		t.Fatalf("first prompt = %q, want A", got)
	}

	b1Mentions := []promptMention{{Abs: "/proj/main.go", Text: "package main\n"}}
	if !chat.submit("B1 @main.go", nil, b1Mentions) {
		t.Fatal("B1 refused")
	}
	if !chat.submit("B2", nil, nil) {
		t.Fatal("B2 refused")
	}
	if st := chat.status(); st.Queued != 2 || st.PausedQueued != 0 {
		t.Fatalf("while running: queued=%d paused=%d, want 2/0", st.Queued, st.PausedQueued)
	}

	chat.stopTurn()
	if stop := read(); stop.Method != "session/cancel" {
		t.Fatalf("got %q instead of session/cancel", stop.Method)
	}
	reply(a, "cancelled", 0, 0)
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })

	snap := chat.snapshot()
	if snap.Queued != 0 || snap.PausedQueued != 2 {
		t.Fatalf("after stop: queued=%d paused=%d, want 0/2", snap.Queued, snap.PausedQueued)
	}
	for _, want := range []string{"B1 @main.go", "B2"} {
		found := false
		for _, m := range snap.Messages {
			if m.Role == "user" && m.Text == want {
				found = true
				if m.Status != "paused" {
					t.Fatalf("message %q status = %q, want paused", want, m.Status)
				}
			}
		}
		if !found {
			t.Fatalf("missing message %q in transcript", want)
		}
	}

	// Independent turn C runs and finishes cleanly; B1/B2 must remain paused.
	if !chat.submit("C", nil, nil) {
		t.Fatal("C refused")
	}
	cPkt := read()
	if got, _ := promptTextsFromPacket(t, cPkt); got != "C" {
		t.Fatalf("C prompt = %q, want C", got)
	}
	reply(cPkt, "end_turn", 10, 5)
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })

	// Watch the wire briefly to verify nothing was auto-sent after C.
	unexpected := make(chan acp.Packet, 1)
	doneWatch := make(chan struct{})
	go func() {
		defer close(doneWatch)
		var p acp.Packet
		if err := requests.Decode(&p); err == nil {
			unexpected <- p
		}
	}()
	select {
	case p := <-unexpected:
		text, _ := promptTextsFromPacket(t, p)
		t.Fatalf("unexpected prompt %q sent automatically after C", text)
	case <-time.After(40 * time.Millisecond):
	}
	if st := chat.status(); st.PausedQueued != 2 || st.InputTokens != 10 || st.OutputTokens != 5 {
		t.Fatalf("after C: status=%+v, want paused=2 usage=10/5", st)
	}

	// Explicit resume sends B1 (with prepared @ mention) then B2 in FIFO order.
	if !chat.resumeQueued() {
		t.Fatal("resumeQueued refused")
	}
	// Duplicate resume while busy must be refused.
	if chat.resumeQueued() {
		t.Fatal("resumeQueued accepted a second time while busy")
	}

	var b1Pkt acp.Packet
	select {
	case b1Pkt = <-unexpected:
	case <-ctx.Done():
		t.Fatal("B1 did not arrive after resumeQueued")
	}
	<-doneWatch
	b1Text, b1Res := promptTextsFromPacket(t, b1Pkt)
	if b1Text != "B1 @main.go" || !slices.Equal(b1Res, []string{"package main\n"}) {
		t.Fatalf("resumed B1 = (%q, %v), want text + prepared @ mention", b1Text, b1Res)
	}
	reply(b1Pkt, "end_turn", 20, 7)

	b2Pkt := read()
	if got, _ := promptTextsFromPacket(t, b2Pkt); got != "B2" {
		t.Fatalf("second resumed prompt = %q, want B2", got)
	}
	reply(b2Pkt, "end_turn", 30, 8)
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })

	final := chat.snapshot()
	if final.Queued != 0 || final.PausedQueued != 0 {
		t.Fatalf("after resume finished: queued=%d paused=%d, want 0/0", final.Queued, final.PausedQueued)
	}
	if final.InputTokens != 60 || final.OutputTokens != 20 {
		t.Fatalf("usage = %d/%d, want 60/20", final.InputTokens, final.OutputTokens)
	}
	var users []string
	for _, m := range final.Messages {
		if m.Role == "user" {
			users = append(users, m.Text)
			if m.Status != "" {
				t.Fatalf("sent user message %q still has status %q", m.Text, m.Status)
			}
		}
	}
	// No duplicate transcript rows: each message appears exactly once.
	wantUsers := []string{"A", "B1 @main.go", "B2", "C"}
	if !slices.Equal(users, wantUsers) {
		t.Fatalf("user transcript = %q, want %q", users, wantUsers)
	}
}

func TestChatPausedQueueAfterRPCErrorPreservesProblemAndDiscardsUnsentOnly(t *testing.T) {
	client, requests, replies, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	chat := &chatSession{client: client, ctx: ctx, ready: true, sessionID: "s", byID: map[string]int{}}

	read := func() acp.Packet {
		t.Helper()
		var p acp.Packet
		if err := requests.Decode(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if !chat.submit("A", nil, nil) {
		t.Fatal("A refused")
	}
	a := read()
	mentions := []promptMention{{Abs: "/proj/secret.txt", Text: "large mention body"}}
	if !chat.submit("B", nil, mentions) {
		t.Fatal("B refused")
	}
	if err := replies.Encode(map[string]any{
		"jsonrpc": "2.0", "id": a.ID,
		"error": map[string]any{"code": -32000, "message": "upstream boom"},
	}); err != nil {
		t.Fatal(err)
	}
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })

	snap := chat.snapshot()
	if !strings.Contains(snap.Problem, "upstream boom") {
		t.Fatalf("problem = %q, want upstream boom", snap.Problem)
	}
	if snap.PausedQueued != 1 || snap.Queued != 0 {
		t.Fatalf("after RPC error: paused=%d queued=%d, want 1/0", snap.PausedQueued, snap.Queued)
	}

	// Discard clears only unsent paused items, frees mention body, and keeps Problem visible.
	if dropped := chat.discardQueued(); dropped != 1 {
		t.Fatalf("discardQueued = %d, want 1", dropped)
	}
	if mentions[0].Text != "" || mentions[0].Abs != "" {
		t.Fatalf("discardQueued did not release mention contents: %+v", mentions[0])
	}
	snap = chat.snapshot()
	if snap.PausedQueued != 0 {
		t.Fatalf("paused after discard = %d, want 0", snap.PausedQueued)
	}
	if !strings.Contains(snap.Problem, "upstream boom") {
		t.Fatalf("discard cleared original error: problem=%q", snap.Problem)
	}
	for _, m := range snap.Messages {
		if m.Text == "A" && m.Status != "" {
			t.Fatalf("sent message A modified by discard: status=%q", m.Status)
		}
		if m.Text == "B" && m.Status != "discarded" {
			t.Fatalf("unsent message B status = %q, want discarded", m.Status)
		}
	}

	// Now verify C runs normally and a second discard while busy leaves C and its active queue untouched.
	if !chat.submit("C", nil, nil) {
		t.Fatal("C refused")
	}
	cPkt := read()
	if !chat.submit("D", nil, nil) {
		t.Fatal("D refused")
	}
	if dropped := chat.discardQueued(); dropped != 0 {
		t.Fatalf("discardQueued touched active queue: dropped=%d", dropped)
	}
	if err := replies.Encode(map[string]any{"jsonrpc": "2.0", "id": cPkt.ID, "result": map[string]string{"stopReason": "end_turn"}}); err != nil {
		t.Fatal(err)
	}
	dPkt := read()
	if got, _ := promptTextsFromPacket(t, dPkt); got != "D" {
		t.Fatalf("active queued D = %q, want D", got)
	}
	if err := replies.Encode(map[string]any{"jsonrpc": "2.0", "id": dPkt.ID, "result": map[string]string{"stopReason": "end_turn"}}); err != nil {
		t.Fatal(err)
	}
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })
}

func TestChatResumeQueuedEnforcesPromptSizeLimit(t *testing.T) {
	client, _, _, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	chat := &chatSession{client: client, ctx: ctx, ready: true, sessionID: "s", byID: map[string]int{}}
	idx := chat.appendLocked("user", "", "oversized")
	chat.messages[idx].Done = true
	chat.messages[idx].Status = "paused"
	chat.pausedQueued = []queuedPrompt{{
		messageID: chat.messages[idx].ID,
		text:      "oversized",
		mentions:  []promptMention{{Abs: "/proj/huge.txt", Text: strings.Repeat("x", chrome.MaxPromptBytes+1)}},
	}}

	if chat.resumeQueued() {
		t.Fatal("resumeQueued allowed an oversized prompt")
	}
	snap := chat.snapshot()
	if snap.Busy || snap.PausedQueued != 1 {
		t.Fatalf("oversized resume changed state: busy=%v paused=%d", snap.Busy, snap.PausedQueued)
	}
	if !strings.Contains(snap.Problem, "over the") {
		t.Fatalf("oversized resume problem = %q, want size-limit explanation", snap.Problem)
	}
	if len(snap.Messages) != 1 {
		t.Fatalf("oversized resume duplicated transcript: len=%d", len(snap.Messages))
	}
}

func TestChatCloseReleasesPausedQueueAndPreventsLateSend(t *testing.T) {
	client, _, _, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithCancel(context.Background())
	chat := &chatSession{
		client:      client,
		ctx:         ctx,
		cancel:      cancel,
		ready:       true,
		sessionID:   "s",
		closedDone:  make(chan struct{}),
		processDone: make(chan struct{}),
		byID:        map[string]int{},
	}
	mentions := []promptMention{{Abs: "/proj/a.txt", Text: "sensitive file body"}}
	chat.pausedQueued = []queuedPrompt{{messageID: 1, text: "B", mentions: mentions}}

	chat.Close()
	if mentions[0].Text != "" || mentions[0].Abs != "" {
		t.Fatalf("Close did not release paused mention contents: %+v", mentions[0])
	}
	if chat.resumeQueued() {
		t.Fatal("resumeQueued succeeded after Close")
	}
	if st := chat.status(); st.PausedQueued != 0 || st.Queued != 0 {
		t.Fatalf("queues remained after Close: %+v", st)
	}
}

func TestChatStopSendResumeRace(t *testing.T) {
	client, requests, replies, closePipe := acp.NewPipe(nil)
	defer closePipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	chat := &chatSession{client: client, ctx: ctx, ready: true, sessionID: "s", byID: map[string]int{}}

	var wireMu sync.Mutex
	seen := map[string]int{}
	go func() {
		for {
			var p acp.Packet
			if err := requests.Decode(&p); err != nil {
				return
			}
			if p.Method == "session/prompt" {
				text, _ := promptTextsFromPacket(t, p)
				wireMu.Lock()
				seen[text]++
				wireMu.Unlock()
				_ = replies.Encode(map[string]any{
					"jsonrpc": "2.0", "id": p.ID,
					"result": map[string]string{"stopReason": "end_turn"},
				})
			}
		}
	}()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 10 {
				msg := strings.Repeat("m", 1) + string(rune('a'+i)) + string(rune('0'+j))
				chat.submit(msg, nil, nil)
				if j%3 == 0 {
					chat.stopTurn()
				}
				if j%4 == 0 {
					chat.resumeQueued()
				}
				if j%5 == 0 {
					chat.discardQueued()
				}
				_ = chat.status()
			}
		}(i)
	}
	wg.Wait()
	awaitChat(t, chat, func(s chatSnapshot) bool { return !s.Busy })

	wireMu.Lock()
	defer wireMu.Unlock()
	for text, count := range seen {
		if count > 1 {
			t.Fatalf("message %q sent %d times on wire, want at most once", text, count)
		}
	}
}
