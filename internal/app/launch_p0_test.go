package app

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxbin"
	"fx-desktop/internal/fxconfig"
	"fx-desktop/internal/testutil"
)

func TestResolveConversationArgsPrecedence(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		prevModel    string
		desktopModel string
		want         []string
	}{
		{
			name: "no previous session and no env",
			want: []string{},
		},
		{
			name:      "inherits previous model on fresh replacement",
			prevModel: "previous/model",
			want:      []string{"--model", "previous/model"},
		},
		{
			name:      "speed-only switch retains previous model",
			args:      []string{"--ultrafast"},
			prevModel: "previous/model",
			want:      []string{"--model", "previous/model", "--ultrafast"},
		},
		{
			name:         "cross-provider switch does not inherit previous or env model",
			args:         []string{"--provider", "fixture"},
			prevModel:    "previous/model",
			desktopModel: "env/model",
			want:         []string{"--provider", "fixture"},
		},
		{
			name:      "same-provider explicit switch does not inherit previous model",
			args:      []string{"--provider", "gateway"},
			prevModel: "gateway/old-model",
			want:      []string{"--provider", "gateway"},
		},
		{
			name:         "explicit model wins over FX_DESKTOP_MODEL without duplicate",
			args:         []string{"--provider", "fixture", "--model", "manual/model"},
			prevModel:    "previous/model",
			desktopModel: "env/model",
			want:         []string{"--provider", "fixture", "--model", "manual/model"},
		},
		{
			name:         "duplicate explicit model collapses to last",
			args:         []string{"--model", "first/model", "--model=second/model"},
			desktopModel: "env/model",
			want:         []string{"--model", "second/model"},
		},
		{
			name:         "resume preserves saved model over FX_DESKTOP_MODEL and previous",
			args:         []string{"--resume", "sess-123"},
			prevModel:    "previous/model",
			desktopModel: "env/model",
			want:         []string{"--resume", "sess-123"},
		},
		{
			name:         "continue preserves saved model",
			args:         []string{"-c"},
			prevModel:    "previous/model",
			desktopModel: "env/model",
			want:         []string{"-c"},
		},
		{
			name:         "FX_DESKTOP_MODEL wins over previous model when no explicit override",
			args:         []string{"--fast"},
			prevModel:    "previous/model",
			desktopModel: "env/model",
			want:         []string{"--model", "env/model", "--fast"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveConversationArgs(tc.args, tc.prevModel, tc.desktopModel)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resolveConversationArgs(%v, %q, %q) = %v, want %v", tc.args, tc.prevModel, tc.desktopModel, got, tc.want)
			}
		})
	}
}

func TestReplaceConversationProviderSwitchDoesNotInheritPreviousModel(t *testing.T) {
	home := testutil.IsolateHome(t)
	t.Setenv("FX_DESKTOP_MODEL", "desktop/env-model")
	path := filepath.Join(home, "absent-fx")
	prev := newChatSession(path, home, []string{"--model", "previous/model"}, nil)
	s := &ProjectWindow{coord: &Coordinator{fxPath: path}, project: home, chat: prev}
	s.replaceConversation([]string{"--provider", "fixture"})
	defer s.chat.Close()
	want := []string{"--provider", "fixture"}
	if !reflect.DeepEqual(s.chat.args, want) {
		t.Fatalf("provider switch ACP args = %v, want %v", s.chat.args, want)
	}
}

func TestClassifyLaunchFailureDistinguishesSameCode(t *testing.T) {
	missingModel := &acp.Error{
		Code:    -32600,
		Message: `no model is selected for this connection; save one under "models" in $FX_HOME/settings.json, or set a model for this run with --model or FX_MODEL`,
	}
	if got := classifyLaunchFailure(missingModel); got != launchFailureMissingModel {
		t.Fatalf("missing model classified as %v, want launchFailureMissingModel", got)
	}
	for _, msg := range []string{
		"fx needs access to Vercel AI Gateway. Run fx login to sign in, fx login vercel --api-key to use an API key, or set AI_GATEWAY_API_KEY.",
		"fx needs a Google login or Gemini API key for this model. Run fx login google, fx login google --api-key, or set GEMINI_API_KEY.",
		"Configured provider authentication is unavailable",
		"Credential cannot authorize the selected provider",
	} {
		err := &acp.Error{Code: -32600, Message: msg}
		if got := classifyLaunchFailure(err); got != launchFailureMissingAuth {
			t.Fatalf("%q classified as %v, want launchFailureMissingAuth", msg, got)
		}
	}
	other := &acp.Error{Code: -32600, Message: "Request frame too large"}
	if got := classifyLaunchFailure(other); got != launchFailureOther {
		t.Fatalf("other -32600 classified as %v, want launchFailureOther", got)
	}
}

func TestLaunchPreflightHelper(t *testing.T) {
	if os.Getenv("FX_DESKTOP_P0_HELPER") != "1" {
		return
	}
	if logPath := os.Getenv("FX_DESKTOP_P0_ARGV_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(strings.Join(os.Args[1:], " ") + "\n")
			_ = f.Close()
		}
	}
	var provider, model string
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--provider":
			if i+1 < len(os.Args) {
				i++
				provider = os.Args[i]
			}
		case "--model":
			if i+1 < len(os.Args) {
				i++
				model = os.Args[i]
			}
		}
	}
	out := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req acp.Packet
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			if provider == "no-model" && model == "" {
				_ = out.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error": map[string]any{
						"code":    -32600,
						"message": `no model is selected for this connection; save one under "models" in $FX_HOME/settings.json, or set a model for this run with --model or FX_MODEL`,
					},
				})
				return
			}
			if provider == "google" {
				_ = out.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error": map[string]any{
						"code":    -32600,
						"message": "fx needs a Google login or Gemini API key for this model. Run fx login google, fx login google --api-key, or set GEMINI_API_KEY.",
					},
				})
				return
			}
			_ = out.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"promptCapabilities":  map[string]bool{"image": true, "embeddedContext": true},
						"sessionCapabilities": map[string]any{"systemPrompt": map[string]any{}},
					},
				},
			})
		case "session/new":
			_ = out.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": "new-sess",
					"configOptions": []map[string]any{
						{"id": "provider", "name": "Provider", "currentValue": provider},
						{"id": "model", "name": "Model", "currentValue": "fixture-model"},
					},
					"modes": map[string]any{"currentModeId": "auto"},
				},
			})
		}
	}
}

func TestLaunchPreflightPreservesSessionAndRoutesFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper")
	}
	home := testutil.IsolateHome(t)
	t.Setenv("FX_DESKTOP_MODEL", "")
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FX_DESKTOP_P0_HELPER", "1")
	t.Setenv("FX_DESKTOP_P0_ARGV_LOG", argvLog)
	t.Setenv("FX_DESKTOP_P0_BINARY", executable)

	script := filepath.Join(dir, "fake-fx")
	src := "#!/bin/sh\nexec \"$FX_DESKTOP_P0_BINARY\" -test.run=^TestLaunchPreflightHelper$ -- \"$@\"\n"
	if err := os.WriteFile(script, []byte(src), 0o700); err != nil {
		t.Fatal(err)
	}

	coord := &Coordinator{fxPath: script, fxIdentity: fxbin.ParseIdentity("0.0.20")}
	prev := newChatSession(script, home, []string{"--model", "previous/model"}, nil)
	defer prev.Close()

	loop := &manualLoop{}
	w := &ProjectWindow{
		coord:   coord,
		project: home,
		chat:    prev,
		shell:   chrome.DefaultShell(),
		loop:    loop.dispatch,
	}
	w.swap.window = w
	w.chatUI.Draft = "unsent draft text"
	w.chatUI.Attachments = []chrome.Attachment{{ID: 1, Name: "shot.png"}}
	w.shell.Tools.Open = true
	w.shell.Tools.Page = "Launch"
	w.shell.Tools.ProviderOverride = "no-model"
	w.shell.Tools.Effort = "high"

	// 1. Missing model -> stays on Launch, preserves inputs, draft, attachments, old session!
	coord.startLaunch(w, []string{"--provider", "no-model", "--effort", "high"}, "")
	waitForManualLoop(t, loop, func() bool { return !w.shell.Tools.Busy })

	if !w.shell.Tools.Open || w.shell.Tools.Page != "Launch" {
		t.Fatalf("missing model routed to Open=%t Page=%q, want Open=true Page=Launch", w.shell.Tools.Open, w.shell.Tools.Page)
	}
	if !strings.Contains(w.shell.Tools.Output, "no model is selected") {
		t.Fatalf("missing model Output = %q, want fx missing-model message", w.shell.Tools.Output)
	}
	if w.shell.Tools.ProviderOverride != "no-model" || w.shell.Tools.Effort != "high" {
		t.Fatalf("Launch inputs lost: provider=%q effort=%q", w.shell.Tools.ProviderOverride, w.shell.Tools.Effort)
	}
	if w.chat != prev || prev.closed {
		t.Fatal("missing model preflight killed or replaced the usable previous session")
	}
	if w.chatUI.Draft != "unsent draft text" || len(w.chatUI.Attachments) != 1 {
		t.Fatalf("missing model preflight wiped draft=%q attachments=%d", w.chatUI.Draft, len(w.chatUI.Attachments))
	}

	// 2. Missing credentials -> switches to Account with provider=google, preserves inputs & old session!
	w.shell.Tools.ProviderOverride = "google"
	coord.startLaunch(w, []string{"--provider", "google"}, "")
	waitForManualLoop(t, loop, func() bool { return !w.shell.Tools.Busy })

	if !w.shell.Tools.Open || w.shell.Tools.Page != "Account" {
		t.Fatalf("missing auth routed to Open=%t Page=%q Output=%q, want Open=true Page=Account", w.shell.Tools.Open, w.shell.Tools.Page, w.shell.Tools.Output)
	}
	if w.shell.Tools.Provider != "google" {
		t.Fatalf("Account provider = %q, want google", w.shell.Tools.Provider)
	}
	if w.shell.Tools.ProviderOverride != "google" {
		t.Fatalf("Launch ProviderOverride lost: %q", w.shell.Tools.ProviderOverride)
	}
	if w.chat != prev || prev.closed {
		t.Fatal("missing auth preflight killed or replaced the usable previous session")
	}
	if w.chatUI.Draft != "unsent draft text" || len(w.chatUI.Attachments) != 1 {
		t.Fatalf("missing auth preflight wiped draft=%q attachments=%d", w.chatUI.Draft, len(w.chatUI.Attachments))
	}

	// A successful probe for a different binary must not replace the chat.
	w.shell.Tools.ProviderOverride = "fixture"
	coord.startLaunch(w, []string{"--provider", "fixture"}, "")
	loop.await(t)
	coord.mu.Lock()
	coord.fxPath = filepath.Join(dir, "replacement")
	coord.mu.Unlock()
	loop.drain()
	if w.chat != prev || w.shell.Tools.Busy || !strings.Contains(w.shell.Tools.Output, "changed during launch") {
		t.Fatalf("stale launch published: %s", w.shell.Tools.Output)
	}
	coord.mu.Lock()
	coord.fxPath = script
	coord.mu.Unlock()

	// 3. Valid provider-only launch -> closes sheet, swaps conversation, passes no --model previous/model!
	w.shell.Tools.Page = "Launch"
	w.shell.Tools.ProviderOverride = "fixture"
	coord.startLaunch(w, []string{"--provider", "fixture"}, "")
	waitForManualLoop(t, loop, func() bool { return !w.shell.Tools.Busy && !w.shell.Tools.Open })
	defer w.chat.Close()

	if w.chat == prev {
		t.Fatal("valid launch did not replace conversation")
	}
	if !reflect.DeepEqual(w.chat.args, []string{"--provider", "fixture"}) {
		t.Fatalf("valid launch ACP args = %v, want [--provider fixture]", w.chat.args)
	}

	rawLog, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawLog), "previous/model") {
		t.Fatalf("previous/model leaked into provider switch argv:\n%s", string(rawLog))
	}
}

func TestVersionCapabilities018To020AndUnknown(t *testing.T) {
	tests := []struct {
		raw        string
		want018    bool
		want020    bool
		wantStream bool
		wantCfgRel string
	}{
		{"0.0.18", true, false, false, fxconfig.ReleaseBefore0019},
		{"0.0.19", true, false, true, fxconfig.ReleaseAtLeast0019},
		{"0.0.20", true, true, true, fxconfig.ReleaseAtLeast0019},
		{"0.0.21", true, true, true, fxconfig.ReleaseAtLeast0019},
		{"0.0.20-dev+abc", true, true, false, fxconfig.ReleaseUnknown},
		{"custom-build", true, true, false, fxconfig.ReleaseUnknown},
		{"", true, true, false, fxconfig.ReleaseUnknown},
	}
	for _, tc := range tests {
		t.Run("ver_"+tc.raw, func(t *testing.T) {
			target := fxTarget{identity: fxbin.ParseIdentity(tc.raw), version: fxbin.VersionLabel(tc.raw)}
			if got := target.supports018(); got != tc.want018 {
				t.Errorf("supports018(%q) = %t, want %t", tc.raw, got, tc.want018)
			}
			if got := target.supports020(); got != tc.want020 {
				t.Errorf("supports020(%q) = %t, want %t", tc.raw, got, tc.want020)
			}
			if got := target.askStreamEvents(); got != tc.wantStream {
				t.Errorf("askStreamEvents(%q) = %t, want %t", tc.raw, got, tc.wantStream)
			}
			if got := target.configRelease(); got != tc.wantCfgRel {
				t.Errorf("configRelease(%q) = %q, want %q", tc.raw, got, tc.wantCfgRel)
			}
		})
	}
}

func TestRealFx020ProviderOnlyLaunchAndErrors(t *testing.T) {
	fxPath, ok := findRealFx020(t)
	if !ok {
		t.Skip("real fx >= 0.0.20 not installed")
	}
	root := t.TempDir()
	project := filepath.Join(root, "project")
	fxHome := filepath.Join(root, "fxhome")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fxHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("FX_HOME", fxHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("FX_DISABLE_KEYCHAIN", "1")
	t.Setenv("FX_AUTO_UPGRADE", "0")
	t.Setenv("FX_MODEL", "")
	t.Setenv("FX_DESKTOP_MODEL", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("AI_GATEWAY_API_KEY", "")

	settings := map[string]any{
		"auto_upgrade":   false,
		"session_titles": false,
		"providers": map[string]any{
			"fixture": map[string]any{
				"protocol": "openai-chat-completions",
				"base_url": "http://127.0.0.1:1/v1",
				"auth":     map[string]any{"type": "command", "command": []string{"/usr/bin/false"}},
			},
		},
	}
	writeSettings := func() {
		b, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fxHome, "settings.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSettings()

	// 1. Custom provider without model -> -32600 classified as launchFailureMissingModel
	err := preflightLaunch(context.Background(), fxPath, project, []string{"--provider", "fixture"}, "")
	if err == nil {
		t.Fatal("expected missing model error for fixture without model")
	}
	if got := classifyLaunchFailure(err); got != launchFailureMissingModel {
		t.Fatalf("real fx fixture error %q classified as %v, want launchFailureMissingModel", err, got)
	}

	// With terminal authentication the challenge moves from initialize to
	// session/new. Verify the actual offers without launching a login.
	err = preflightLaunch(context.Background(), fxPath, project, []string{"--provider", "google"}, "")
	version, versionErr := exec.Command(fxPath, "--version").Output()
	if versionErr != nil {
		t.Fatal(versionErr)
	}
	if fxbin.ParseIdentity(strings.TrimSpace(string(version))).AtLeast(0, 0, 21) {
		if err != nil {
			t.Fatalf("terminal auth preflight: %v", err)
		}
		google := newChatSession(fxPath, project, []string{"--provider", "google"}, nil)
		go google.connect()
		defer google.Close()
		waitForCondition(t, 5*time.Second, func() bool { return google.snapshot().Problem != "" })
		snap := google.snapshot()
		if snap.login == nil || len(snap.login.methods) != 2 || snap.login.methods[0].ID != "google" || snap.login.methods[1].ID != "google-api-key" {
			t.Fatalf("Google terminal methods: %+v, %s", snap.login, snap.Problem)
		}
		google.Close()
		select {
		case <-google.closedDone:
		case <-time.After(5 * time.Second):
			t.Fatal("login blocked close")
		}
	} else if classifyLaunchFailure(err) != launchFailureMissingAuth {
		t.Fatalf("Google preflight must fail with missing auth: %v", err)
	}

	// 3. Custom provider with explicit --model -> succeeds and reports provider=fixture, model=fixture-model
	if err := preflightLaunch(context.Background(), fxPath, project, []string{"--provider", "fixture", "--model", "fixture-model"}, ""); err != nil {
		t.Fatalf("preflightLaunch with explicit model failed: %v", err)
	}

	// 4. Custom provider with settings.models -> provider-only launch succeeds!
	settings["models"] = map[string]string{"fixture": "settings-fixture-model"}
	writeSettings()
	if err := preflightLaunch(context.Background(), fxPath, project, []string{"--provider", "fixture"}, ""); err != nil {
		t.Fatalf("preflightLaunch with settings.models failed: %v", err)
	}
	chat := newChatSession(fxPath, project, resolveConversationArgs([]string{"--provider", "fixture"}, "previous/model", ""), nil)
	defer chat.Close()
	go chat.connect()
	waitForCondition(t, 10*time.Second, func() bool {
		st := chat.status()
		return st.Ready || st.Problem != ""
	})
	snap := chat.snapshot()
	if snap.Problem != "" {
		t.Fatalf("real fx provider-only session failed: %s", snap.Problem)
	}
	if prov, ok := findConfigOption(snap.Configs, "provider"); !ok || prov.CurrentValue != "fixture" {
		t.Fatalf("provider config = %+v (ok=%t), want fixture", prov, ok)
	}
	if snap.Model != "settings-fixture-model" {
		t.Fatalf("model = %q, want settings-fixture-model", snap.Model)
	}

	// 5. FX_MODEL overrides settings.models on provider-only launch!
	t.Setenv("FX_MODEL", "env-fixture-model")
	chat2 := newChatSession(fxPath, project, resolveConversationArgs([]string{"--provider", "fixture"}, "previous/model", ""), nil)
	defer chat2.Close()
	go chat2.connect()
	waitForCondition(t, 10*time.Second, func() bool {
		st := chat2.status()
		return st.Ready || st.Problem != ""
	})
	snap2 := chat2.snapshot()
	if snap2.Problem != "" {
		t.Fatalf("real fx FX_MODEL session failed: %s", snap2.Problem)
	}
	if snap2.Model != "env-fixture-model" {
		t.Fatalf("FX_MODEL session model = %q, want env-fixture-model", snap2.Model)
	}
}

func findRealFx020(t *testing.T) (string, bool) {
	t.Helper()
	candidates := []string{}
	if p, err := exec.LookPath("fx"); err == nil {
		candidates = append(candidates, p)
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "fx"))
	}
	for _, p := range candidates {
		out, err := exec.Command(p, "--version").Output()
		if err != nil {
			continue
		}
		id := fxbin.ParseIdentity(strings.TrimSpace(string(out)))
		if id.AtLeast(0, 0, 20) {
			return p, true
		}
	}
	return "", false
}

func waitForManualLoop(t *testing.T, loop *manualLoop, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		loop.drain()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	loop.drain()
	if !cond() {
		t.Fatal("timed out waiting for manualLoop condition")
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !cond() {
		t.Fatal("timed out waiting for condition")
	}
}
