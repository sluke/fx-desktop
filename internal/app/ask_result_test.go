package app

// Ask result-boundary tests. TestAskTruncationReachesUI was migrated from the
// r5 review probe TestReviewR5AskTruncationReachesUI.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
)

// A cut-off --json document is an incomplete result, not a smaller answer.
// The UI must say so instead of showing 2 MiB of JSON prefix as the answer.
func TestAskTruncationReachesUI(t *testing.T) {
	dir := t.TempDir()
	fx := filepath.Join(dir, "fx")
	payload, _ := json.Marshal(map[string]any{"output": strings.Repeat("x", (2<<20)+128), "exit_code": 0})
	if err := os.WriteFile(fx+".json", payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fx, []byte("#!/bin/sh\nexec /bin/cat \"$0.json\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{fxPath: fx}
	loop := &manualLoop{}
	s := &ProjectWindow{coord: c, project: dir, shell: chrome.DefaultShell(), loop: loop.dispatch}
	c.runAsk(s, chrome.AskRequest{Prompt: "fixture"})
	loop.await(t)
	loop.drain()
	if s.shell.AskBusy {
		t.Fatal("ask still busy")
	}
	if s.shell.AskProblem == "" {
		t.Fatalf("truncated JSON reported no problem; output bytes=%d prefix=%q", len(s.shell.AskOutput), s.shell.AskOutput[:min(35, len(s.shell.AskOutput))])
	}
	if strings.Contains(s.shell.AskOutput, `"output"`) {
		t.Fatalf("raw JSON prefix was presented as an answer: %q", s.shell.AskOutput[:min(80, len(s.shell.AskOutput))])
	}
	if !strings.Contains(s.shell.AskProblem, "incomplete") && !strings.Contains(s.shell.AskProblem, "cut off") {
		t.Fatalf("problem does not say the result is incomplete: %q", s.shell.AskProblem)
	}
}

// One boundary owns every stream fact. These cases are the pure
// "command result -> Ask domain result" contract (A5).
func TestResolveAskOutcomeCoversStreamMetadata(t *testing.T) {
	clean := `{"output":"the answer","final_output":"the answer","exit_code":0}`
	tests := []struct {
		name       string
		streams    fxStreams
		wantOutput string
		wantParts  []string
		noOutput   bool
	}{
		{name: "normal json", streams: fxStreams{stdout: clean}, wantOutput: "the answer"},
		{
			name:      "stdout truncated",
			streams:   fxStreams{stdout: `{"output":"xxxxxxxx`, stdoutTruncated: true},
			wantParts: []string{"cut off", "incomplete"}, noOutput: true,
		},
		{
			name:       "valid json then truncated extra output",
			streams:    fxStreams{stdout: clean + "\ntrailing junk", stdoutTruncated: true},
			wantOutput: "the answer", wantParts: []string{"extra output", "incomplete"},
		},
		{
			name: "exit zero malformed json", streams: fxStreams{stdout: "not json at all"},
			wantParts: []string{"readable --json"}, noOutput: true,
		},
		{
			name: "exit zero type drift", streams: fxStreams{stdout: `{"output":5}`},
			wantParts: []string{"readable --json"}, noOutput: true,
		},
		{
			name: "stderr truncated on exit zero", streams: fxStreams{stdout: clean, stderr: "warn", stderrTruncated: true},
			wantOutput: "the answer", wantParts: []string{"diagnostics were truncated"},
		},
		{
			name: "nonzero exit", streams: fxStreams{stdout: clean, exitCode: 1, err: errors.New("fx ask: exit status 1")},
			wantOutput: "the answer", wantParts: []string{"exit status 1"},
		},
		{
			name: "cancelled without json", streams: fxStreams{canceled: true, err: errors.New("fx ask: canceled")},
			wantParts: []string{"cancelled"}, noOutput: true,
		},
		{
			name: "timed out without json", streams: fxStreams{timedOut: true, err: errors.New("fx ask: deadline")},
			wantParts: []string{"timed out"}, noOutput: true,
		},
		{
			name:       "auth failure keeps partial answer",
			streams:    fxStreams{stdout: `{"output":"half","auth_failure":{"source":"fx login","reason":"expired","http_status":401}}`},
			wantOutput: "half", wantParts: []string{"fx login", "expired", "HTTP 401"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outcome := resolveAskOutcome(tt.streams)
			output, _, problem := outcome.presentation()
			if tt.noOutput && output != "" {
				t.Fatalf("untrusted output became the answer: %q", output)
			}
			if output != tt.wantOutput {
				t.Fatalf("output=%q, want %q", output, tt.wantOutput)
			}
			for _, want := range tt.wantParts {
				if !strings.Contains(problem, want) {
					t.Fatalf("problem=%q missing %q", problem, want)
				}
			}
			if tt.name == "normal json" && problem != "" {
				t.Fatalf("clean result reported a problem: %q", problem)
			}
		})
	}
}

// A result that exactly fills the capture is complete, not truncated. The
// whole answer has to reach the UI, with no cap note.
func TestAskExactlyAtCaptureLimitReachesUI(t *testing.T) {
	dir := t.TempDir()
	fx := filepath.Join(dir, "fx")
	const limit = 2 * 1024 * 1024
	answer := strings.Repeat("a", limit-27) // 11-byte prefix + 16-byte suffix
	document := `{"output":"` + answer + `","exit_code":0}`
	if len(document) != limit {
		t.Fatalf("fixture is %d bytes, want %d", len(document), limit)
	}
	if err := os.WriteFile(fx+".json", []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fx, []byte("#!/bin/sh\nexec /bin/cat \"$0.json\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{fxPath: fx}
	loop := &manualLoop{}
	s := &ProjectWindow{coord: c, project: dir, shell: chrome.DefaultShell(), loop: loop.dispatch}
	c.runAsk(s, chrome.AskRequest{Prompt: "fixture"})
	loop.await(t)
	loop.drain()
	if s.shell.AskBusy || s.shell.AskProblem != "" {
		t.Fatalf("exact-limit result was reported incomplete: problem=%q", s.shell.AskProblem)
	}
	if s.shell.AskOutput != answer {
		t.Fatalf("answer length=%d, want %d", len(s.shell.AskOutput), len(answer))
	}
}

// Exit 0 with malformed --json must be a protocol problem in the UI, never
// an answer made of the raw document.
func TestAskMalformedExitZeroReportsProtocolProblem(t *testing.T) {
	dir := t.TempDir()
	fx := filepath.Join(dir, "fx")
	if err := os.WriteFile(fx, []byte("#!/bin/sh\nprintf '%s' '{\"output\":\"half'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{fxPath: fx}
	loop := &manualLoop{}
	s := &ProjectWindow{coord: c, project: dir, shell: chrome.DefaultShell(), loop: loop.dispatch}
	c.runAsk(s, chrome.AskRequest{Prompt: "fixture"})
	loop.await(t)
	loop.drain()
	if s.shell.AskProblem == "" || strings.Contains(s.shell.AskOutput, "output") {
		t.Fatalf("malformed --json was shown as an answer: output=%q problem=%q", s.shell.AskOutput, s.shell.AskProblem)
	}
	if !strings.Contains(s.shell.AskProblem, "Raw output (bounded)") {
		t.Fatalf("bounded diagnostic missing: %q", s.shell.AskProblem)
	}
}

func TestFxCommandOpHandlesLeadingGlobalFlags(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"ask", "--json", "secret"}, "fx ask"},
		{[]string{"--context-limit", "default=100", "--add-dir", "/secret/dir", "ask", "--system", "secret", "prompt"}, "fx ask"},
		{[]string{"--no-additional-dirs", "--context-limit=default=100", "ask", "list"}, "fx ask"},
		{[]string{"doctor", "--json"}, "fx doctor"},
		{[]string{"mcp", "show", "my-secret-server", "--json"}, "fx mcp show"},
		{[]string{"config", "set", "token", "super-secret"}, "fx config set"},
		{[]string{"--", "ask"}, "fx"},
		{nil, "fx"},
	}
	for _, tt := range tests {
		if got := fxCommandOp(tt.args); got != tt.want {
			t.Fatalf("fxCommandOp(%v) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

func TestAskNonZeroExitOmitsClientArgumentsInBothModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	extraDir := filepath.Join(dir, "SYNTHETIC_DIR_901")
	if err := os.MkdirAll(extraDir, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "fx")
	script := "#!/bin/sh\necho '{\"type\":\"result\",\"output\":\"confirmed\"}'\nexit 7\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	req := chrome.AskRequest{
		Prompt:        "SYNTHETIC_PROMPT_123",
		System:        "SYNTHETIC_SYSTEM_456",
		Config:        "custom_key=SYNTHETIC_CONFIG_789",
		Images:        filepath.Join(dir, "SYNTHETIC_IMAGE_012.png"),
		AddDirs:       extraDir,
		ContextLimits: "default=12000",
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			args, err := askArgsFor(req, stream)
			if err != nil {
				t.Fatal(err)
			}
			streams := runManagementStreams(t.Context(), exe, dir, 2<<20, stream, nil, nil, args...)
			if streams.op != "fx ask" || streams.exitCode != 7 || !streams.exited {
				t.Fatalf("streams op=%q exitCode=%d exited=%t", streams.op, streams.exitCode, streams.exited)
			}
			var exitErr *exec.ExitError
			if !errors.As(streams.err, &exitErr) || exitErr.ExitCode() != 7 {
				t.Fatalf("error chain lost *exec.ExitError: %v", streams.err)
			}
			var o askOutcome
			if stream {
				o = resolveAskStream(streams, false)
			} else {
				o = resolveAskOutcome(streams)
			}
			out, meta, problem := o.presentation()
			if out != "confirmed" {
				t.Fatalf("output=%q, want confirmed", out)
			}
			if !strings.Contains(problem, "exit status 7") {
				t.Fatalf("problem=%q missing exit status 7", problem)
			}
			combined := meta + "\n" + problem + "\n" + streams.err.Error()
			for _, secret := range []string{"SYNTHETIC_PROMPT_123", "SYNTHETIC_SYSTEM_456", "SYNTHETIC_CONFIG_789", "SYNTHETIC_IMAGE_012", "SYNTHETIC_DIR_901"} {
				if strings.Contains(combined, secret) {
					t.Fatalf("client argument %q leaked into %q", secret, combined)
				}
			}
		})
	}
}

func TestAskStartFailureSurfacesUnderlyingCauseInBothModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode")
	}
	dir := t.TempDir()
	noExec := filepath.Join(dir, "fx-noexec")
	if err := os.WriteFile(noExec, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "fx-missing")

	cases := []struct {
		name    string
		exe     string
		wantErr error
	}{
		{"missing", missing, os.ErrNotExist},
		{"not-executable", noExec, os.ErrPermission},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				args, err := askArgsFor(chrome.AskRequest{Prompt: "SECRET_PROMPT_START", System: "SECRET_SYS_START"}, stream)
				if err != nil {
					t.Fatal(err)
				}
				streams := runManagementStreams(t.Context(), tc.exe, dir, 2<<20, stream, nil, nil, args...)
				if streams.startErr == nil {
					t.Fatalf("expected startErr for %s", tc.name)
				}
				if !errors.Is(streams.err, tc.wantErr) {
					t.Fatalf("streams.err=%v does not wrap %v", streams.err, tc.wantErr)
				}
				var o askOutcome
				if stream {
					o = resolveAskStream(streams, false)
				} else {
					o = resolveAskOutcome(streams)
				}
				out, meta, problem := o.presentation()
				if out != "" {
					t.Fatalf("unexpected output=%q", out)
				}
				if strings.Contains(problem, "without a result") || strings.Contains(problem, "returned no output") {
					t.Fatalf("generic empty-output message hid start failure: %q", problem)
				}
				if !strings.Contains(problem, streams.startErr.Error()) {
					t.Fatalf("problem=%q does not surface startErr=%q", problem, streams.startErr.Error())
				}
				if strings.Contains(meta+problem+streams.err.Error(), "SECRET_") {
					t.Fatalf("client args leaked on start failure: meta=%q problem=%q err=%v", meta, problem, streams.err)
				}
			})
		}
	}
}

func TestAskStderrBoundedWithoutDuplicateDisplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for _, withResult := range []bool{true, false} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("result=%t/stream=%t", withResult, stream), func(t *testing.T) {
				dir := t.TempDir()
				exe := filepath.Join(dir, "fx")
				var body strings.Builder
				body.WriteString("#!/bin/sh\n")
				body.WriteString("printf 'ERR_HEAD_MARKER ' >&2\n")
				body.WriteString("printf '%040000d' 0 >&2\n")
				if withResult {
					body.WriteString("echo '{\"type\":\"result\",\"output\":\"confirmed\"}'\n")
				}
				body.WriteString("exit 7\n")
				if err := os.WriteFile(exe, []byte(body.String()), 0700); err != nil {
					t.Fatal(err)
				}
				args, err := askArgsFor(chrome.AskRequest{Prompt: "SECRET_STDERR_PROMPT"}, stream)
				if err != nil {
					t.Fatal(err)
				}
				streams := runManagementStreams(t.Context(), exe, dir, 2<<20, stream, nil, nil, args...)
				if !streams.stderrTruncated {
					t.Fatalf("expected stderrTruncated")
				}
				var o askOutcome
				if stream {
					o = resolveAskStream(streams, false)
				} else {
					o = resolveAskOutcome(streams)
				}
				out, meta, problem := o.presentation()
				if withResult && out != "confirmed" {
					t.Fatalf("output=%q, want confirmed", out)
				}
				if !withResult && out != "" {
					t.Fatalf("output=%q, want empty", out)
				}
				if !strings.Contains(problem, "exit status 7") {
					t.Fatalf("problem=%q missing exit status 7", problem)
				}
				if strings.Count(problem, "diagnostics were truncated") != 1 {
					t.Fatalf("expected exactly one truncation note in problem=%q", problem)
				}
				if strings.Contains(problem, "[stderr truncated]") {
					t.Fatalf("duplicate raw stderr truncation marker in problem=%q", problem)
				}
				combined := meta + "\n" + problem
				if strings.Count(combined, "ERR_HEAD_MARKER") != 1 {
					t.Fatalf("stderr displayed %d times (want 1): meta=%q problem=%q", strings.Count(combined, "ERR_HEAD_MARKER"), meta, problem)
				}
				if len(meta) > maxAskDiagnosticBytes+64 || len(problem) > maxAskDiagnosticBytes+256 {
					t.Fatalf("diagnostic not bounded: len(meta)=%d len(problem)=%d", len(meta), len(problem))
				}
				if strings.Contains(combined+streams.err.Error(), "SECRET_STDERR_PROMPT") {
					t.Fatalf("prompt leaked")
				}
			})
		}
	}
}

func TestAskOutcomeEdgeCasesBothModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()

	// Empty stdout exit 0
	emptyFx := filepath.Join(dir, "fx-empty")
	if err := os.WriteFile(emptyFx, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Auth failure with exit 1
	authFx := filepath.Join(dir, "fx-auth")
	if err := os.WriteFile(authFx, []byte("#!/bin/sh\necho '{\"type\":\"result\",\"output\":\"partial\",\"auth_failure\":{\"source\":\"fx login\",\"reason\":\"expired\",\"http_status\":401}}'\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Slow script for cancel / timeout
	slowFx := filepath.Join(dir, "fx-slow")
	if err := os.WriteFile(slowFx, []byte("#!/bin/sh\nsleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}

	for _, stream := range []bool{false, true} {
		resolve := func(s fxStreams) (string, string, string) {
			if stream {
				return resolveAskStream(s, false).presentation()
			}
			return resolveAskOutcome(s).presentation()
		}
		args, err := askArgsFor(chrome.AskRequest{Prompt: "SECRET_EDGE_PROMPT", System: "SECRET_EDGE_SYS"}, stream)
		if err != nil {
			t.Fatal(err)
		}

		// Empty result
		s := runManagementStreams(t.Context(), emptyFx, dir, 2<<20, stream, nil, nil, args...)
		out, _, problem := resolve(s)
		if out != "" || problem == "" {
			t.Fatalf("empty stream=%t: out=%q problem=%q", stream, out, problem)
		}

		// Auth failure keeps partial answer and reports auth reason without leaking args
		s = runManagementStreams(t.Context(), authFx, dir, 2<<20, stream, nil, nil, args...)
		out, meta, problem := resolve(s)
		if out != "partial" || !strings.Contains(problem, "fx login") || !strings.Contains(problem, "HTTP 401") {
			t.Fatalf("auth stream=%t: out=%q problem=%q", stream, out, problem)
		}
		if strings.Contains(meta+problem+s.err.Error(), "SECRET_EDGE_") {
			t.Fatalf("auth leaked args")
		}

		// Cancel
		cancelCtx, cancel := context.WithCancel(t.Context())
		cancel()
		s = runManagementStreams(cancelCtx, slowFx, dir, 2<<20, stream, nil, nil, args...)
		if !s.canceled || !errors.Is(s.err, context.Canceled) {
			t.Fatalf("cancel stream=%t: canceled=%t err=%v", stream, s.canceled, s.err)
		}
		_, _, problem = resolve(s)
		if !strings.Contains(problem, "cancelled") || strings.Contains(problem+s.err.Error(), "SECRET_EDGE_") {
			t.Fatalf("cancel stream=%t: problem=%q err=%v", stream, problem, s.err)
		}

		// Timeout
		timeoutCtx, cancelTimeout := context.WithTimeout(t.Context(), 50*time.Millisecond)
		s = runManagementStreams(timeoutCtx, slowFx, dir, 2<<20, stream, nil, nil, args...)
		cancelTimeout()
		if !s.timedOut || !errors.Is(s.err, context.DeadlineExceeded) {
			t.Fatalf("timeout stream=%t: timedOut=%t err=%v", stream, s.timedOut, s.err)
		}
		_, _, problem = resolve(s)
		if !strings.Contains(problem, "timed out") || strings.Contains(problem+s.err.Error(), "SECRET_EDGE_") {
			t.Fatalf("timeout stream=%t: problem=%q err=%v", stream, problem, s.err)
		}
	}
}
