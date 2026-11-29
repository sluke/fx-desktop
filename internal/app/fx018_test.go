package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxlive"
)

func TestFx018ForkResultAndLiveFields(t *testing.T) {
	workspace := t.TempDir()
	payload, err := json.Marshal(map[string]any{
		"kind": "session_fork", "source_id": "source-session",
		"fork_id": "fork-session", "workspace_root": workspace, "files_complete": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	fork, err := parseSessionFork(string(payload), "source-session")
	if err != nil || fork.ID != "fork-session" || fork.Workspace != workspace || fork.FilesComplete == nil || *fork.FilesComplete {
		t.Fatalf("fork = %+v, %v", fork, err)
	}
	for _, invalid := range []string{
		strings.Replace(string(payload), "fork-session", "source-session", 1),
		strings.Replace(string(payload), "fork-session", "bad/ref", 1),
		strings.Replace(string(payload), "source-session", "other-session", 1),
	} {
		if _, err := parseSessionFork(invalid, "source-session"); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	report, err := fxlive.Parse([]byte(`{"kind":"live_sessions","sessions":[{"id":"source-session","pid":4242,"saved_model":"openai/gpt-5","agents":[{"id":"c1","name":"helper","address":"source-session/helper","state":"waiting_for_user"},{"id":"c2","name":"wrong","address":"another/wrong"}]},{"id":"other","pid":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := liveAgents(report.Agents)
	if len(rows) != 4 || rows[0].PID == nil || *rows[0].PID != 4242 || rows[0].Model != "openai/gpt-5" ||
		rows[1].CLIRef != "source-session/helper" || rows[1].State != "waiting_for_user" || !rows[2].Ambiguous || rows[2].CLIRef != "" || rows[3].PID != nil {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestFx018AskUsageKeepsAgentCountsSeparate(t *testing.T) {
	payload := `{"output":"Synthetic reply","final_output":"Synthetic reply","usage":{"input_tokens":3,"output_tokens":5},"subagents":[{"name":"helper","id":"h1","usage":{"input_tokens":0,"output_tokens":null,"cache_read_tokens":9007199254740993}},{"name":"reader","id":"r1","usage":null}],"recovery":{"state":"recovered","attempt":2,"cause":"provider_unavailable"}}`
	out := resolveAskOutcome(fxStreams{stdout: payload})
	answer, meta, issue := out.presentation()
	agents := askSubagentUsage(out.result.Subagents)
	if answer != "Synthetic reply" || issue != "" || !strings.Contains(meta, "in 3, out 5") ||
		!strings.Contains(meta, "provider unavailable") || strings.Contains(meta, "helper") {
		t.Fatalf("answer = %q, meta = %q, issue = %q", answer, meta, issue)
	}
	if len(agents) != 2 || agents[0] != (chrome.DetailFact{Label: "helper", Value: "in 0, cache read 9007199254740993"}) ||
		agents[1].Value != "Usage unavailable" {
		t.Fatalf("agents = %+v", agents)
	}
	approved, err := askArgs(chrome.AskRequest{Prompt: "hello", Access: "ask"})
	if err != nil || !strings.Contains(strings.Join(approved, " "), "--ask --prompt-permissions") {
		t.Fatalf("interactive args = %v, %v", approved, err)
	}
}

func TestFx018ToolCallReuseAndStructuredShellResult(t *testing.T) {
	chat := newChatSession("", "", nil, nil)
	chat.sessionID = "root"
	event := func(update string) {
		chat.event(acp.Packet{
			Method: "session/update",
			Params: json.RawMessage(`{"sessionId":"root","update":` + update + `}`),
		})
	}
	event(`{"sessionUpdate":"tool_call","toolCallId":"reuse","name":"shell","title":"First","status":"pending"}`)
	event(`{"sessionUpdate":"tool_call_update","toolCallId":"reuse","status":"completed","content":[{"type":"content","content":{"type":"text","text":"newest lines"}}],"command_result":{"kind":"command","command":"printf hello","signal":15,"timed_out":true,"duration_ms":7,"truncated":true}}`)
	event(`{"sessionUpdate":"tool_call","toolCallId":"reuse","name":"shell","title":"Second","status":"pending"}`)
	event(`{"sessionUpdate":"tool_call_update","toolCallId":"reuse","status":"cancelled"}`)
	event(`{"sessionUpdate":"tool_call","title":"Unnamed 1"}`)
	event(`{"sessionUpdate":"tool_call","title":"Unnamed 2"}`)
	event(`{"sessionUpdate":"tool_call_update","status":"completed"}`)
	if len(chat.messages) != 4 {
		t.Fatalf("messages = %+v", chat.messages)
	}
	first, second := chat.messages[0], chat.messages[1]
	if first.Title != "First" || first.Text != "newest lines" || first.Command != "printf hello" ||
		first.Shell == nil || !first.Shell.Truncated || !first.Shell.TimedOut || first.Shell.Signal != "15" || first.Shell.DurationMS != 7 {
		t.Fatalf("first row = %+v", first)
	}
	if second.Title != "Second" || second.Status != "cancelled" || !second.Done || first.ID == second.ID {
		t.Fatalf("second row = %+v", second)
	}
	chat.turnGen = 1
	event(`{"sessionUpdate":"session_info_update","_meta":{"fx":{"modelResponseRecovery":{"state":"retrying","attempt":2,"cause":"rate_limited"}}}}`)
	if !strings.Contains(chat.recovery, "rate limited") {
		t.Fatalf("recovery = %q", chat.recovery)
	}
	event(`{"sessionUpdate":"session_info_update","_meta":{"fx":{"modelResponseRecovery":null}}}`)
	if chat.recovery != "" {
		t.Fatalf("recovery was not cleared: %q", chat.recovery)
	}
}

func TestFx018SettingsPreserveOtherFieldsAndScope(t *testing.T) {
	root, project := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "settings.json")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string, want ...string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var compact strings.Builder
		for _, c := range string(data) {
			if c != ' ' && c != '\n' {
				compact.WriteRune(c)
			}
		}
		for _, item := range want {
			if !strings.Contains(compact.String(), item) {
				t.Errorf("%s is missing %s", compact.String(), item)
			}
		}
	}
	write(path, `{"experimental":{"unknown":7},"statusLine":{"context":true,"session":true},"status_line":{"context":false},"workspaces":{"/w":{"notifications":{"turn_end":false},"x":1}}}`)
	if copied, err := migrateLegacyDisplayAt(path); copied != 2 || err != nil {
		t.Fatalf("copied %d, %v", copied, err)
	}
	if copied, err := migrateLegacyDisplayAt(path); copied != 0 || err != nil {
		t.Fatalf("repeat copied %d, %v", copied, err)
	}
	if err := setWorkspaceCaptureAt(path, true); err != nil {
		t.Fatal(err)
	}
	read(path, `"workspace_capture":true`, `"unknown":7`, `"status_line":{"context":false,"session":true}`, `"sound":{"turn_end":false}`, `"x":1`)
	global, local := filepath.Join(root, "mcp.json"), filepath.Join(project, ".mcp.json")
	write(global, `{"mcpServers":{"name":{"command":"/bin/false","env":{"VAL":"$${VAR}"},"other":true}}}`)
	write(local, `{"mcpServers":{"name":{"url":"https://example.invalid"}}}`)
	if err := setMCPSharingAt(root, project, "project", "name", false); err == nil {
		t.Fatal("accepted sharing a non-stdio entry")
	}
	if err := setMCPSharingAt(root, project, "global", "name", false); err != nil {
		t.Fatal(err)
	}
	read(global, `"shared":false`, `"VAL":"$${VAR}"`, `"other":true`)
	read(local, `"url":"https://example.invalid"`)
}

func TestFx018ManagementArguments(t *testing.T) {
	form := chrome.ManagementState{}
	form.SessionID, form.Name, form.MCPScope = "root", "server", "project"
	form.Profile, form.Instances, form.CompletionShell = "reviewer", "3", "zsh"
	form.MCPNoBrowser = true
	cases := map[string]string{
		"session-fork": "session fork --id root --json", "doctor-deep": "doctor --json --deep",
		"doctor-fix": "doctor --json --fix", "mcp-remove": "mcp remove --project server",
		"mcp-login": "mcp login --no-browser server", "completion": "completion zsh",
		"launch-terminal": "--profile reviewer --instances 3",
	}
	for action, want := range cases {
		args, confirm, err := managementCommand(action, form)
		if err != nil || strings.Join(args, " ") != want || confirm != (action == "doctor-fix" || action == "mcp-remove") {
			t.Errorf("%s: args=%v confirm=%v err=%v", action, args, confirm, err)
		}
	}
	form.SessionID = "root/child"
	if _, _, err := managementCommand("session-fork", form); err == nil {
		t.Fatal("fork accepted a child ref")
	}
	if managementJobTimeout("session-fork") < time.Minute {
		t.Fatal("fork cannot finish under slow storage")
	}
}

func TestFx018RulesKeepShorthandWildcardDecisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"permission":{"*":"deny","web_fetch":"ask"},"unrelated":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := allowlistApplyAt(path, t.TempDir(), "add-ask", "user", "command", "", "go test"); err != nil {
		t.Fatal(err)
	}
	rules, err := allowlistRulesAt(path, "")
	if err != nil || len(rules) != 3 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	want := map[string]string{"*": "deny", "web_fetch": "ask", "bash": "ask"}
	for _, rule := range rules {
		if rule.Decision != want[rule.Category] {
			t.Errorf("decision for %s = %q, want %q", rule.Category, rule.Decision, want[rule.Category])
		}
	}
	root, _, err := readSettingsRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	permission, err := decodeSettingsObject(root["permission"])
	if err != nil || string(permission["*"]) != `"deny"` || string(permission["web_fetch"]) != `"ask"` || string(root["unrelated"]) != "true" {
		t.Fatalf("settings = %s, %v", root["permission"], err)
	}
}
