package app

import (
	"strings"
	"testing"

	"fx-desktop/internal/app/chrome"
)

func TestAskArgsSelectsStreamEventsForTheNonInteractivePath(t *testing.T) {
	req := chrome.AskRequest{Prompt: "hello", Access: "auto"}
	old, err := askArgsFor(req, false)
	if err != nil || !containsArg(old, "--json") || containsArg(old, "--stream-events") {
		t.Fatalf("old args = %v, %v", old, err)
	}
	next, err := askArgsFor(req, true)
	if err != nil || !containsArg(next, "--stream-events") || containsArg(next, "--json") {
		t.Fatalf("stream args = %v, %v", next, err)
	}
	req.Access = "ask"
	interactive, err := askArgsFor(req, true)
	if err != nil || !containsArg(interactive, "--json") || containsArg(interactive, "--stream-events") {
		t.Fatalf("interactive args = %v, %v", interactive, err)
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestAskStreamEventsKeepConfirmedFacts(t *testing.T) {
	stdout := strings.Join([]string{
		`{"type":"turn_start","session_id":"sess-1","model":"openai/gpt-5"}`,
		`{"type":"future_event","detail":"ignore me"}`,
		`{"type":"tool_start","tool_call_id":"t1","name":"read"}`,
		`not json`,
		`{"type":"tool_end","tool_call_id":"t1","name":"read"}`,
		`{"type":"tool_start","tool_call_id":"t2","name":"search"}`,
		`{"type":"result","output":"the answer","final_output":"the answer","exit_code":2,"model":"openai/gpt-5"}`,
	}, "\n") + "\n"
	out := resolveAskStream(fxStreams{stdout: stdout, stderr: `{"type":"result","output":"from stderr"}`}, false)
	output, meta, problem := out.presentation()
	if output != "the answer" {
		t.Fatalf("output = %q", output)
	}
	if !strings.Contains(meta, "session sess-1") || !strings.Contains(meta, "model openai/gpt-5") {
		t.Fatalf("meta = %q", meta)
	}
	if !strings.Contains(meta, "read done · search running") {
		t.Fatalf("tool progress = %q", meta)
	}
	if output == "from stderr" || strings.Contains(output, "from stderr") {
		t.Fatalf("stderr replaced the result: output=%q", output)
	}
	if !strings.Contains(problem, "malformed") || !strings.Contains(problem, "exit_code 2") {
		t.Fatalf("problem = %q", problem)
	}
	if strings.Contains(problem, "readable --json") {
		t.Fatalf("stream failure was described as a single JSON document: %q", problem)
	}
}

func TestAskStreamMissingResultPartialLineAndNoSave(t *testing.T) {
	early := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"kept\",\"model\":\"m\"}\n"}, true)
	_, meta, problem := early.presentation()
	if !strings.Contains(problem, "without a result") || !strings.Contains(problem, "not saved") || !strings.Contains(meta, "session kept") {
		t.Fatalf("early output meta=%q problem=%q", meta, problem)
	}
	partial := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"s\",\"model\":\"m\"}\n{\"type\":\"tool_start\""}, false)
	_, _, problem = partial.presentation()
	if !strings.Contains(problem, "partial line") || !strings.Contains(problem, "without a result") {
		t.Fatalf("partial problem = %q", problem)
	}
	cancelled := resolveAskStream(fxStreams{stdout: "{\"type\":\"turn_start\",\"session_id\":\"still-there\",\"model\":\"m\"}\n", canceled: true}, false)
	_, meta, problem = cancelled.presentation()
	if !strings.Contains(meta, "still-there") || !strings.Contains(problem, "cancelled") {
		t.Fatalf("cancel meta=%q problem=%q", meta, problem)
	}
}

func TestAskStreamMalformedNoteDoesNotGrowPerLine(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "not json")
	}
	lines = append(lines, `{"type":"result","final_output":"ok","exit_code":0}`)
	_, _, problem := resolveAskStream(fxStreams{stdout: strings.Join(lines, "\n") + "\n"}, false).presentation()
	if strings.Count(problem, "malformed") != 1 {
		t.Fatalf("malformed note grew with the bad lines: %q", problem)
	}
}
