package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/conversation"
	"fx-desktop/internal/testutil"
	"github.com/egoist/mygo/ui"
)

func auditPermission(id, title, optID, optName string) *conversation.Permission {
	return &conversation.Permission{
		ID: id, Title: title,
		Options: []conversation.PermissionOption{{ID: optID, Name: optName, Kind: optID}},
	}
}

type permissionReply struct {
	requestID string
	optionID  string
}

func readPermissionReply(dec *json.Decoder) (permissionReply, error) {
	var p acp.Packet
	if err := dec.Decode(&p); err != nil {
		return permissionReply{}, err
	}
	var envelope struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(p.Result, &envelope); err != nil {
		return permissionReply{}, err
	}
	if envelope.Outcome.Outcome != "selected" {
		return permissionReply{}, errors.New("permission outcome was not selected")
	}
	var id string
	if err := json.Unmarshal(p.ID, &id); err != nil {
		id = string(p.ID)
	}
	return permissionReply{requestID: id, optionID: envelope.Outcome.OptionID}, nil
}

func TestAuditNextPermissionReplacement(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	set := func(id, title string) {
		s.chat.mu.Lock()
		s.chat.permission = &chrome.ChatPermission{ID: id, Title: title}
		s.chat.mu.Unlock()
		s.invalidate()
		ts.Frame()
		ts.Frame()
	}
	set("first", "First approval probe")
	if !ts.HasText("First approval probe") {
		t.Fatal("initial approval not drawn")
	}
	set("second", "Second approval probe")
	if !ts.HasText("Second approval probe") || ts.HasText("First approval probe") {
		t.Fatalf("approval was not replaced: first=%t second=%t", ts.HasText("First approval probe"), ts.HasText("Second approval probe"))
	}
}

func TestAuditNextPermissionQueueChooseAdvances(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	client, dec, _, stop := acp.NewPipe(nil)
	t.Cleanup(stop)
	first := auditPermission(strconv.Quote("perm-first"), "First queued approval", "allow_once", "Allow once")
	second := auditPermission(strconv.Quote("perm-second"), "Second queued approval", "reject_once", "Reject once")
	s.chat.mu.Lock()
	s.chat.ready = true
	s.chat.client = client
	s.chat.permission = first
	s.chat.permissionQueue = []*conversation.Permission{second}
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("First queued approval") {
		t.Fatal("first approval not shown")
	}
	replyWait := make(chan permissionReply, 1)
	go func() {
		reply, err := readPermissionReply(dec)
		if err != nil {
			t.Errorf("permission reply: %v", err)
			return
		}
		replyWait <- reply
	}()
	if err := ts.Click("Allow once"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	ts.Frame()
	var got1 permissionReply
	select {
	case got1 = <-replyWait:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out on first permission reply")
	}
	if got1.requestID != "perm-first" || got1.optionID != "allow_once" {
		t.Fatalf("first response = %+v", got1)
	}
	if !ts.HasText("Second queued approval") || ts.HasText("First queued approval") {
		t.Fatalf("queue did not advance: first=%t second=%t", ts.HasText("First queued approval"), ts.HasText("Second queued approval"))
	}
	replyWait2 := make(chan permissionReply, 1)
	go func() {
		reply, err := readPermissionReply(dec)
		if err != nil {
			t.Errorf("permission reply: %v", err)
			return
		}
		replyWait2 <- reply
	}()
	if err := ts.Click("Reject once"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	ts.Frame()
	var got2 permissionReply
	select {
	case got2 = <-replyWait2:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out on second permission reply")
	}
	if got2.requestID != "perm-second" || got2.optionID != "reject_once" {
		t.Fatalf("second response = %+v", got2)
	}
	if ts.HasText("Second queued approval") {
		t.Fatal("approval card still visible after queue drained")
	}
}

func TestAuditNextPermissionReplacementPreservesSelection(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	s.chat.mu.Lock()
	s.chat.permission = &chrome.ChatPermission{ID: "first", Title: "Hold selection"}
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	s.chat.mu.Lock()
	s.chat.permission = &chrome.ChatPermission{ID: "second", Title: "Hold selection"}
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	ts.Type("X")
	if got := s.chatUI.Draft; got != "abcdXf" {
		t.Fatalf("draft after permission swap = %q; want abcdXf", got)
	}
}

func TestAuditNextProblemTextUpdates(t *testing.T) {
	s, ts := auditMountedChat(t, 10)
	s.chat.mu.Lock()
	s.chat.problem = "first problem"
	s.chat.ready = false
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("first problem") {
		t.Fatal("initial problem not shown")
	}
	s.chat.mu.Lock()
	s.chat.problem = "second problem"
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("second problem") || ts.HasText("first problem") {
		t.Fatalf("problem text did not update: first=%t second=%t", ts.HasText("first problem"), ts.HasText("second problem"))
	}
}

func TestAuditNextInspectorSuppressedWhenNarrow(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	ts.Resize(720, 480)
	ts.Frame()
	if ts.HasText("Context & Memory") {
		t.Fatal("files pane must not render when the window is too narrow")
	}
	if s.shell.InspectorOpen && ts.HasText("Context & Memory") {
		t.Fatal("inspector flag set but pane should stay hidden at 720px")
	}
}

func TestAuditNextAttachmentPublish(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	s.chat.mu.Lock()
	s.chat.images = true
	s.chat.mu.Unlock()
	s.invalidate()
	ts.Frame()
	ts.Frame()
	s.chatUI.Attachments = []chrome.Attachment{{ID: 1, Name: "audit-photo.png"}}
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("audit-photo.png") {
		t.Fatal("published attachment chip did not appear")
	}
	s.chatUI.Attachments = nil
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if ts.HasText("audit-photo.png") {
		t.Fatal("removed attachment chip is still shown")
	}
}

func TestAuditNextInspectorToggle(t *testing.T) {
	s, ts := auditMountedChat(t, 20)
	ts.Resize(1280, 800)
	ts.Frame()
	if _, ok := ts.Find("Refresh files"); !ok {
		t.Fatalf("initial files pane not found: %v", ts.Texts())
	}
	if err := ts.Click("Toggle Files"); err != nil {
		t.Fatal(err)
	}
	ts.Frame()
	ts.Frame()
	if s.shell.InspectorOpen {
		t.Fatal("toggle action did not update state")
	}
	if _, ok := ts.Find("Refresh files"); ok {
		t.Fatal("files pane still rendered after closing")
	}
}

func TestAuditNextAcceptedMentionClearsEditor(t *testing.T) {
	testutil.IsolateHome(t)
	chat := chatFixture(t)
	if err := os.WriteFile(filepath.Join(chat.project, "main.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, loop := loopWindow(t, chat)
	s.chatUI.Draft = "read @main.go"
	ts := ui.NewTester(s.mountView, 1000, 720)
	ts.Frame()
	if s.sendDraft("read @main.go", nil) {
		t.Fatal("expected a prepared submission")
	}
	loop.await(t)
	loop.drain()
	if s.chatUI.Draft != "" {
		t.Fatalf("fixture did not clear model draft: %q", s.chatUI.Draft)
	}
	ts.Frame()
	ts.Frame()
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Key(0, ui.KeyEnd)
	ts.Type("X")
	if got := s.chatUI.Draft; got != "X" {
		t.Fatalf("editor restored sent text: %q", got)
	}
}