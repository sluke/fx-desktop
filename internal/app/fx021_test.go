package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/conversation"
	"fx-desktop/internal/fxbin"
	"fx-desktop/internal/fxconfig"
	"fx-desktop/internal/testutil"
)

func TestFx021DraftRoundTripAndClear(t *testing.T) {
	dir := t.TempDir()
	path := draftPath(dir, "profile", "project", "saved")
	if path == draftPath(dir, "profile", "project", "") || path == draftPath(dir, "other", "project", "saved") {
		t.Fatal("shared draft slot")
	}
	s := &ProjectWindow{drafts: &draftSlot{path: path}}
	s.chatUI.Draft = "stale"
	s.saveDraft(false)
	s.chatUI.Draft = "  draft @file\n一"
	s.chatUI.Attachments = []chrome.Attachment{{ID: 9, Name: "image", Data: []byte("test")}}
	s.saveDraft(false)
	<-s.finishDraft()
	d, err := readDraft(path)
	if err != nil || d.Text != s.chatUI.Draft || len(d.Images) != 1 || string(d.Images[0].Data) != "test" {
		t.Fatalf("draft=%+v %v", d, err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		t.Fatal("draft is not private")
	}
	if err := writeDraft(path, composerDraft{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("sent draft survived")
	}
}

func TestFx021ProfileSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"theme":"fx","providers":{"local":{"protocol":"openai-chat-completions","auth":{"type":"command"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local.key"), []byte("not-a-real-token"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"http://localhost:1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "https://example.org", "http://user@127.0.0.1:1", "http://[::1]:5/x"} {
		if validGatewayURL(address) {
			t.Error(address)
		}
	}
	for _, key := range []string{"../local.key", "missing.key", "local.key/..", "local"} {
		if err := setProfileEndpoint(path, "gateway-endpoint", "", "http://[::1]:3000", key); err == nil {
			t.Fatal(key)
		}
	}
	for _, action := range []string{"gateway-endpoint", "provider-key-file"} {
		if err := setProfileEndpoint(path, action, "local", "http://127.0.0.1:3000", "local.key"); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || strings.Count(string(b), "local.key") != 2 || strings.Contains(string(b), "not-a-real-token") || !strings.Contains(string(b), "openai-chat-completions") {
		t.Fatalf("%s %v", b, err)
	}
	if err := setProfileEndpoint(path, "gateway-default", "", "", ""); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), "gateway_endpoint") || !strings.Contains(string(b), "theme") {
		t.Fatal(string(b))
	}
	for _, value := range []string{"always", "on_demand", "direct", "toolbox"} {
		if _, err := fxconfig.SetArgs("tool_placement.ask_user_question", value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fxconfig.SetArgs("tool_placement.arbitrary", "always"); err == nil {
		t.Fatal("accepted unknown tool")
	}
}

func TestFx021UsageAndAsk(t *testing.T) {
	var result promptResult
	if err := json.Unmarshal([]byte(`{"usage":{"inputTokens":15,"outputTokens":4,"cachedReadTokens":0,"cacheReadTokens":5,"cachedWriteTokens":1,"thoughtTokens":3}}`), &result); err != nil {
		t.Fatal(err)
	}
	if got := result.Usage.label(); !strings.Contains(got, "0 cache read · 1 cache write · 3 thought") {
		t.Fatal(got)
	}
	var missing promptResult
	if missing.Usage.label() != "" {
		t.Fatal("invented usage")
	}
	evt := `{"type":"result","output":"ok","tool_calls":[{"name":"read_file","call_id":"c1","status":"success","arguments":{"path":"fixture.txt"},"started_at":"start","ended_at":"end","duration_ms":0,"result":{"text":"preview","truncated":true,"bytes":9999}}]}`
	for _, o := range []askOutcome{resolveAskOutcome(fxStreams{stdout: evt}), resolveAskStream(fxStreams{stdout: evt + "\n"}, true)} {
		text := askToolDetails(o.result.ToolCalls)
		for _, want := range []string{"c1", "read_file", "fixture.txt", "duration_ms · 0", "start", "end", "preview", "truncated", "9999"} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %s in %q", want, text)
			}
		}
	}
	var usage FxUsage
	if err := json.Unmarshal([]byte(`{"source":"google","status":"ok","google":{"remaining_percent":0,"reset_time":"2027-01-01T00:00:00Z","models":[{"model":"m","share_percent":33}]}}`), &usage); err != nil {
		t.Fatal(err)
	}
	parts := fmt.Sprint(detailsSections(nil, nil, &usage, nil))
	if !strings.Contains(parts, "0%") || !strings.Contains(parts, "Resets") || !strings.Contains(parts, "33%") || strings.Contains(parts, "Spend") {
		t.Fatal(parts)
	}
	usage.Status = "unavailable"
	if strings.Contains(fmt.Sprint(detailsSections(nil, nil, &usage, nil)), "0%") {
		t.Fatal("unavailable shown as depleted")
	}
}

func TestFx021LoginResumesSameConnection(t *testing.T) {
	t.Setenv("FX_DESKTOP_ACP_TEST_LOGIN", "1")
	c := startChatFixture(t, nil)
	first := awaitChat(t, c, func(s chatSnapshot) bool { return s.login != nil }).login
	first.result <- false
	waitForCondition(t, 5*time.Second, func() bool {
		next := c.snapshot().login
		return next != nil && next != first
	})
	c.snapshot().login.result <- true
	waitForCondition(t, 5*time.Second, func() bool { return c.snapshot().Ready })
	if s := c.snapshot(); s.login != nil || s.Problem != "" || s.SessionID != "fixture-session" {
		t.Fatalf("failed to resume after login: %+v", s)
	}
}

func TestFx021RequestGuards(t *testing.T) {
	var tools chrome.ManagementState
	tools.ToolPlacement = "read_file=always\nshell=on_demand"
	for _, action := range []string{"launch", "launch-terminal"} {
		argv, _, err := managementCommand(action, tools)
		if err != nil {
			t.Fatal(err)
		}
		globals, _ := splitLaunchArgs(argv)
		if strings.Join(globals, " ") != "--tool-placement read_file=always --tool-placement shell=on_demand" {
			t.Fatal(globals)
		}
	}
	c := newChatSession("", "", nil, nil)
	defer c.Close()
	c.sessionID = "a"
	c.event(acp.Packet{Method: "elicitation/create", ID: json.RawMessage("1"), Params: json.RawMessage(`{"sessionId":"b","mode":"form","requestedSchema":{"type":"object","required":["x"],"properties":{"x":{"type":"string"}}}}`)})
	if c.permission != nil {
		t.Fatal("accepted another session's form")
	}
	if len(terminalMethods([]terminalMethod{{Type: "terminal", Name: "sign in", Args: []string{"login", "--unsafe"}}})) != 0 {
		t.Fatal("unexpected auth command")
	}
	f := &failedPrompt{text: "unsent"}
	c.failed = f
	s := &ProjectWindow{chat: c}
	s.chatUI.Draft = "new draft"
	s.editFailed(c, f)
	if s.chatUI.Draft != "new draft" || c.failed != f {
		t.Fatal("lost newer draft")
	}
	s.chatUI.Draft = ""
	s.editFailed(c, f)
	if s.chatUI.Draft != "unsent" || c.failed != nil {
		t.Fatal("edit did not recover failed prompt")
	}
}

// Exercise the installed fx binary, never an account. A synthetic Gateway
// asks a question, waits for the GUI, then sees its in-turn clarification.
func TestRealFx021QuestionModeForkAndRename(t *testing.T) {
	fx, ok := findRealFx020(t)
	if !ok {
		t.Skip("fx unavailable")
	}
	version, _ := exec.Command(fx, "--version").Output()
	if !fxbin.ParseIdentity(strings.TrimSpace(string(version))).AtLeast(0, 0, 21) {
		t.Skip("requires fx 0.0.21")
	}
	var calls atomic.Int32
	var clarified, refuse, switched atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"openai/gpt-5","type":"language","tags":["tool-use"]}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/chat/completions" {
			switched.Store(r.Header.Get("Authorization") == "Bearer local-fixture-token" && strings.Contains(string(b), "please retry"))
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"id":"second","object":"chat.completion.chunk","model":"fixture-model","choices":[{"index":0,"delta":{"role":"assistant","content":"Switched answer"},"finish_reason":null}]}

data: {"id":"second","object":"chat.completion.chunk","model":"fixture-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`)
			return
		}
		if refuse.Swap(false) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			fmt.Fprint(w, `{"error":{"message":"Insufficient credits","type":"insufficient_credits"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			fmt.Fprintln(w, `data: {"type":"tool-call","toolCallId":"tool1","toolName":"ask_user_question","input":{"questions":[{"question":"Color?","options":[{"label":"Red"},{"label":"Blue"}]},{"question":"Size?","options":[{"label":"Small"},{"label":"Large"}]}]}}`+"\n"+`
data: {"type":"finish","finishReason":{"unified":"tool-calls"},"usage":{"inputTokens":{"total":20,"cacheRead":5},"outputTokens":{"total":7,"reasoning":3}}}`)
		} else {
			clarified.Store(strings.Contains(string(b), "Violet") && strings.Contains(string(b), "Small"))
			fmt.Fprintln(w, `data: {"type":"text-delta","id":"test","delta":"Synthetic answer"}

data: {"type":"finish","finishReason":{"unified":"stop"},"usage":{"inputTokens":{"total":20,"cacheRead":5},"outputTokens":{"total":7,"reasoning":3}}}`)
		}
		fmt.Fprint(w, "\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	root, project, profile := t.TempDir(), t.TempDir(), t.TempDir()
	for k, v := range map[string]string{"HOME": root, "FX_HOME": profile, "XDG_CONFIG_HOME": root, "FX_DISABLE_KEYCHAIN": "1", "FX_AUTO_UPGRADE": "0", "FX_MODEL": "openai/gpt-5", "FX_PROVIDER": "gateway", "AI_GATEWAY_API_KEY": "synthetic", "FX_GATEWAY_BASE_URL": server.URL, "FX_GATEWAY_CHAT_URL": server.URL + "/v4/ai/language-model", "FX_TEST_GATEWAY_MODELS_URL": server.URL + "/models", "FX_TEST_GATEWAY_CREDITS_URL": server.URL + "/credits"} {
		t.Setenv(k, v)
	}
	settings := fmt.Sprintf(`{"session_titles":false,"auto_upgrade":false,"models":{"fixture":"fixture-model"},"providers":{"fixture":{"protocol":"openai-chat-completions","base_url":"%s/v1","auth":{"type":"bearer","file":"fixture.key"}}}}`, server.URL)
	if err := os.WriteFile(filepath.Join(profile, "fixture.key"), []byte("local-fixture-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	c := newChatSession(fx, project, []string{"--tool-placement", "read_file=always", "--tool-placement", "shell=on_demand"}, nil)
	defer func() {
		c.Close()
		select {
		case <-c.closedDone:
		case <-time.After(5 * time.Second):
			t.Error("close timeout")
		}
	}()
	go c.connect()
	awaitChat(t, c, func(s chatSnapshot) bool { return s.Ready })
	if !c.submit("synthetic prompt", nil, nil) {
		t.Fatal("prompt refused")
	}
	s := awaitChat(t, c, func(s chatSnapshot) bool { return s.Permission != nil })
	if len(s.Permission.Questions) != 2 || !c.requestFork() {
		t.Fatal("questions or deferred fork missing")
	}
	c.setConfig("mode", "ask")
	awaitChat(t, c, func(s chatSnapshot) bool { return s.Mode == "ask" && !s.ConfigChanging })
	c.answerForm(s.Permission.ID, map[string]conversation.FormAnswer{"answer_1": {Text: "Violet", Custom: true}, "answer_2": {Text: "Small"}})
	s = awaitChat(t, c, func(s chatSnapshot) bool { return !s.Busy })
	if !clarified.Load() || s.fork.ID == "" || !strings.Contains(s.lastUsage, "6 thought") {
		t.Fatalf("clarified=%v fork=%+v usage=%q", clarified.Load(), s.fork, s.lastUsage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, err := managementReadJSON(ctx, fx, project, "session", "--id", s.fork.ID, "--json")
	if err != nil || !strings.Contains(text, "Synthetic answer") {
		t.Fatalf("fork missing reply: %v %s", err, text)
	}
	n := len(s.Messages)
	if !c.submit("/rename", nil, nil) {
		t.Fatal("automatic rename refused")
	}
	s = awaitChat(t, c, func(s chatSnapshot) bool { return !s.Busy })
	if s.SessionTitle != "Synthetic answer" || len(s.Messages) != n {
		t.Fatalf("generated title=%q messages=%d", s.SessionTitle, len(s.Messages))
	}
	if !c.submit("/rename Branch source", nil, nil) {
		t.Fatal("rename refused")
	}
	s = awaitChat(t, c, func(s chatSnapshot) bool { return !s.Busy })
	if s.SessionTitle != "Branch source" || len(s.Messages) != n {
		t.Fatalf("title=%q messages=%d", s.SessionTitle, len(s.Messages))
	}
	refuse.Store(true)
	if !c.submit("please retry", nil, nil) {
		t.Fatal("credit probe rejected")
	}
	s = awaitChat(t, c, func(s chatSnapshot) bool { return !s.Busy })
	if s.failed == nil || s.failed.text != "please retry" {
		t.Fatalf("no retry on 402: %+v", s)
	}
	c.setConfig("provider", "fixture")
	waitForCondition(t, 5*time.Second, func() bool { return !c.status().ConfigChanging })
	if p, ok := findConfigOption(c.snapshot().Configs, "provider"); !ok || p.CurrentValue != "fixture" {
		t.Fatalf("provider=%+v, %s", p, c.status().Problem)
	}
	c.retryFailed(s.failed, false)
	s = awaitChat(t, c, func(s chatSnapshot) bool { return !s.Busy })
	if s.failed != nil || s.Problem != "" || !switched.Load() || !strings.Contains(s.Messages[len(s.Messages)-1].Text, "Switched answer") {
		t.Fatalf("retry did not recover: switched=%t problem=%s last=%q", switched.Load(), s.Problem, s.Messages[len(s.Messages)-1].Text)
	}

}

func TestFx021DraftRestartAndSwitch(t *testing.T) {
	root := testutil.IsolateHome(t)
	project := filepath.Join(root, "work")
	c := newChatSession("", project, nil, nil)
	defer c.Close()
	c.sessionID = "saved"
	callbacks := make(chan func(), 4)
	s := &ProjectWindow{chat: c, project: project, coord: &Coordinator{}, loop: func(f func()) { callbacks <- f }}
	s.openDraft(true, nil)
	s.chatUI.Draft = "unsent"
	s.draftEdited()
	<-s.finishDraft()
	s.chatUI = chrome.ConversationState{}
	s.openDraft(true, nil)
	restore := func() {
		t.Helper()
		for {
			select {
			case f := <-callbacks:
				f()
				if s.chatUI.Draft == "unsent" {
					return
				}
			case <-time.After(3 * time.Second):
				t.Fatal("draft not restored")
			}
		}
	}
	restore()
	path := s.drafts.path
	previous := s.swapDraft()
	<-previous
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("startup draft leaked to new chat")
	}
	next := newChatSession("", project, []string{"--resume", "saved"}, nil)
	defer next.Close()
	s.chat = next
	s.chatUI = chrome.ConversationState{}
	s.openDraft(true, previous)
	restore()
	s.chatUI.Draft = ""
	s.draftEdited()
	<-s.finishDraft()
}
