package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/brand"
)

type launchFailureKind int

const (
	launchFailureOther launchFailureKind = iota
	launchFailureMissingModel
	launchFailureMissingAuth
)

// classifyLaunchFailure inspects a launch/initialize error by message content
// rather than JSON-RPC error code alone: fx returns -32600 for both a missing
// connection model and missing provider credentials.
func classifyLaunchFailure(err error) launchFailureKind {
	if err == nil {
		return launchFailureOther
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return launchFailureOther
	}
	if strings.Contains(msg, "no model is selected") ||
		strings.Contains(msg, "no model configured") ||
		(strings.Contains(msg, "set a model") && (strings.Contains(msg, "--model") || strings.Contains(msg, "fx_model"))) ||
		(strings.Contains(msg, "\"models\"") && strings.Contains(msg, "--model")) {
		return launchFailureMissingModel
	}
	if strings.Contains(msg, "fx login") ||
		strings.Contains(msg, "api_key") ||
		strings.Contains(msg, "api key") ||
		strings.Contains(msg, "authentication is unavailable") ||
		strings.Contains(msg, "credential") ||
		strings.Contains(msg, "needs access to") ||
		strings.Contains(msg, "needs a google login") ||
		strings.Contains(msg, "google session") ||
		strings.Contains(msg, "sign in") ||
		strings.Contains(msg, "not signed in") ||
		strings.Contains(msg, "not authenticated") ||
		strings.Contains(msg, "unauthorized") {
		return launchFailureMissingAuth
	}
	return launchFailureOther
}

// inferAuthProvider maps a Launch provider override or fx auth error message to
// the corresponding Account provider radio value so the user lands ready to
// sign in.
func inferAuthProvider(override, errText string) string {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case "google":
		return "google"
	case "vercel", "gateway":
		return "vercel"
	case "codex":
		return "codex"
	case "grok":
		return "grok"
	}
	low := strings.ToLower(errText)
	switch {
	case strings.Contains(low, "fx login google") || strings.Contains(low, "gemini_api_key") || strings.Contains(low, "google login"):
		return "google"
	case strings.Contains(low, "fx login codex") || strings.Contains(low, "chatgpt"):
		return "codex"
	case strings.Contains(low, "fx login grok"):
		return "grok"
	case strings.Contains(low, "fx login vercel") || strings.Contains(low, "ai_gateway_api_key") || strings.Contains(low, "vercel ai gateway"):
		return "vercel"
	}
	return ""
}

// splitLaunchArgs partitions resolved launch flags into fx global flags (which
// must precede `acp`) and `fx acp` subcommand flags, matching newChatSession.
func splitLaunchArgs(args []string) (globalArgs, acpArgs []string) {
	probe := newChatSession("", "", args, nil)
	defer probe.Close()
	return append([]string(nil), probe.globalArgs...), append([]string(nil), probe.args...)
}

// preflightLaunch validates launch options via ACP `initialize` only — without
// opening or writing any saved session directory — and confirms the probe
// process is completely reaped before returning.
func preflightLaunch(ctx context.Context, fxPath, project string, args []string, instructions string) error {
	if fxPath == "" {
		return errFxUnavailable
	}
	globals, acpArgs := splitLaunchArgs(args)
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client, err := acp.StartWithGlobals(probeCtx, fxPath, project, globals, acpArgs, nil)
	if err != nil {
		return fmt.Errorf("Could not start fx: %w", err)
	}
	var init struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			SessionCapabilities struct {
				SystemPrompt *struct{} `json:"systemPrompt"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	callErr := client.Call(probeCtx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]string{"name": brand.Slug, "version": "0.2.201"},
		"clientCapabilities": map[string]any{"session": map[string]any{"notices": map[string]any{}}},
		"_meta":              map[string]any{"fx": map[string]bool{"terminal": false}},
	}, &init)
	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	shutErr := client.Shutdown(shutCtx, shutdownGrace)
	shutCancel()
	if callErr != nil {
		return callErr
	}
	if shutErr != nil {
		return fmt.Errorf("The launch check fx process did not exit cleanly (%v).", shutErr)
	}
	if init.ProtocolVersion != 1 {
		return errors.New("This fx ACP version is not supported")
	}
	if instructions != "" && init.AgentCapabilities.SessionCapabilities.SystemPrompt == nil {
		return errors.New("This fx ACP version does not accept session instructions")
	}
	return nil
}

func applyLaunchFailure(st *chrome.ManagementState, err error) {
	st.Open = true
	st.Output = err.Error()
	switch classifyLaunchFailure(err) {
	case launchFailureMissingModel:
		st.Page = "Launch"
	case launchFailureMissingAuth:
		st.Page = "Account"
		if provider := inferAuthProvider(st.ProviderOverride, err.Error()); provider != "" {
			st.Provider = provider
		}
	default:
		st.Page = "Launch"
	}
}

func (c *Coordinator) startLaunch(s *ProjectWindow, args []string, instructions string) {
	state := &s.shell.Tools
	previousModel := ""
	if s.chat != nil {
		previousModel = s.chat.status().Model
	}
	resolved := resolveConversationArgs(args, previousModel, os.Getenv("FX_DESKTOP_MODEL"))
	target := c.fxTargetSnapshot()
	previous := s.chat
	state.Generation++
	generation := state.Generation
	state.Busy = true
	state.Output = "Checking launch options…"
	s.invalidate()
	go func() {
		checked, _ := os.Stat(target.path)
		err := preflightLaunch(s.lifetime(), target.path, s.project, resolved, instructions)
		s.dispatch(func() {
			st := &s.shell.Tools
			if st.Generation != generation {
				return
			}
			st.Busy = false
			if c.quitting() {
				st.Output = errQuitting.Error()
				s.invalidate()
				return
			}
			if w := s.winSnapshot(); w != nil && w.IsDestroyed() {
				return
			}
			if !st.Open || s.chat != previous {
				st.Output = ""
				s.invalidate()
				return
			}
			if err == nil {
				current := c.fxTargetSnapshot()
				info, _ := os.Stat(current.path)
				if current.path != target.path || !sameExecutable(checked, info) {
					err = errors.New("fx changed during launch. Try again.")
				}
			}
			if err != nil {
				applyLaunchFailure(st, err)
				s.invalidate()
				return
			}
			st.Output = ""
			st.Open = false
			s.replaceConversationWithInstructions(resolved, instructions)
		})
	}()
}
