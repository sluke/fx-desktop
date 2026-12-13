package fxcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"fx-desktop/internal/cmdlimit"
)

// ThemeEntry is one theme reported by `fx theme list --json`.
type ThemeEntry struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Mode    string `json:"mode"`
	About   string `json:"about"`
	File    string `json:"file"`
	Mod     string `json:"mod"`
	Problem string `json:"problem"`
	Current bool   `json:"current"`
}

// ThemeList is `fx theme list --json`.
type ThemeList struct {
	Kind   string       `json:"kind"`
	Count  int          `json:"count"`
	Capped bool         `json:"capped"`
	Themes []ThemeEntry `json:"themes"`
}

// ThemeProblem decodes either a plain string or a structured problem object
// from `fx theme show --json` / `fx theme check --json`.
type ThemeProblem struct {
	Severity string
	Message  string
	File     string
	Line     int
}

func (p *ThemeProblem) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		p.Message = s
		return nil
	}
	var obj struct {
		Severity string `json:"severity"`
		Level    string `json:"level"`
		Kind     string `json:"kind"`
		Key      string `json:"key"`
		Why      string `json:"why"`
		Message  string `json:"message"`
		Detail   string `json:"detail"`
		Error    string `json:"error"`
		Code     string `json:"code"`
		File     string `json:"file"`
		Path     string `json:"path"`
		Line     int    `json:"line"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		p.Message = string(trimmed)
		return nil
	}
	p.Severity = firstNonEmpty(obj.Severity, obj.Level, obj.Kind)
	p.Message = firstNonEmpty(obj.Message, obj.Detail, obj.Error, obj.Code)
	if obj.Why != "" {
		p.Message = strings.TrimSpace(obj.Key + " " + obj.Why)
	}
	p.File = firstNonEmpty(obj.File, obj.Path)
	p.Line = obj.Line
	if p.Message == "" {
		p.Message = string(trimmed)
	}
	return nil
}

func (p ThemeProblem) Format() string {
	var parts []string
	if p.Severity != "" {
		parts = append(parts, strings.ToUpper(p.Severity))
	}
	if p.File != "" {
		if p.Line > 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", p.File, p.Line))
		} else {
			parts = append(parts, p.File)
		}
	}
	if p.Message != "" {
		parts = append(parts, p.Message)
	}
	return strings.Join(parts, " · ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ThemeShow is `fx theme show --json`.
type ThemeShow struct {
	Kind             string         `json:"kind"`
	Value            string         `json:"value"`
	Origin           string         `json:"origin"`
	Variable         string         `json:"variable"`
	Shown            string         `json:"shown"`
	Source           string         `json:"source"`
	File             string         `json:"file"`
	Mod              string         `json:"mod"`
	Mode             string         `json:"mode"`
	Background       string         `json:"background"`
	TerminalMode     string         `json:"terminal_mode"`
	TerminalModeFrom string         `json:"terminal_mode_from"`
	LeftOut          int            `json:"left_out"`
	Problems         []ThemeProblem `json:"problems"`
	Error            string         `json:"error"`
	Code             string         `json:"code"`
}

// ThemeCheck is `fx theme check <target> --json`.
type ThemeCheck struct {
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	Outcome  string `json:"outcome"`
	Summary  string `json:"summary"`
	Errors   int    `json:"errors"`
	Warnings int    `json:"warnings"`
	Files    []struct {
		File string `json:"file"`
		Mode string `json:"mode"`
	} `json:"files"`
	Problems []ThemeProblem `json:"problems"`
	Error    string         `json:"error"`
	Code     string         `json:"code"`
}

// ThemeSetResult is `fx theme set <name> --json`.
type ThemeSetResult struct {
	Kind    string `json:"kind"`
	Action  string `json:"action"`
	Key     string `json:"key"`
	Value   string `json:"value"`
	Changed bool   `json:"changed"`
	File    string `json:"file"`
	Error   string `json:"error"`
	Code    string `json:"code"`
}

func runThemeJSON(ctx context.Context, fxPath, dir string, args ...string) ([]byte, error) {
	if fxPath == "" {
		return nil, fmt.Errorf("fx path is not set")
	}
	ctx, cancel := WithTimeout(ctx)
	defer cancel()
	argv := make([]string, len(args)+1)
	copy(argv, args)
	argv[len(args)] = "--json"
	cmd := exec.CommandContext(ctx, fxPath, argv...)
	cmd.Dir = dir
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmdlimit.Output(cmd, maxQueryBytes, maxStderrBytes)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, cmdlimit.ErrTooLarge) || errors.Is(err, exec.ErrWaitDelay) {
		return nil, err
	}
	return out, err
}

func themeErrorFromJSON(out []byte) string {
	var envelope struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(out, &envelope) == nil && strings.TrimSpace(envelope.Error) != "" {
		return strings.TrimSpace(envelope.Error)
	}
	return ""
}

// ReadThemeList reads `fx theme list --json`.
func ReadThemeList(ctx context.Context, fxPath, dir string) (*ThemeList, error) {
	out, err := runThemeJSON(ctx, fxPath, dir, "theme", "list")
	if err != nil {
		if msg := themeErrorFromJSON(out); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	var list ThemeList
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, err
	}
	return &list, nil
}

// ReadThemeShow reads `fx theme show --json`.
func ReadThemeShow(ctx context.Context, fxPath, dir string) (*ThemeShow, error) {
	out, err := runThemeJSON(ctx, fxPath, dir, "theme", "show")
	if err != nil {
		var show ThemeShow
		if json.Unmarshal(out, &show) == nil && show.Kind == "theme" && show.Error == "" && (show.Value != "" || show.Shown != "" || len(show.Problems) > 0) {
			return &show, nil
		}
		if msg := themeErrorFromJSON(out); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	var show ThemeShow
	if err := json.Unmarshal(out, &show); err != nil {
		return nil, err
	}
	if show.Error != "" {
		return nil, errors.New(show.Error)
	}
	return &show, nil
}

// ReadThemeCheck runs `fx theme check <target> --json`. fx exits non-zero when
// the target theme has validation errors while still emitting a structured
// `theme_check` JSON document; that document is returned to the caller so the
// UI can display all errors and warnings faithfully.
func ReadThemeCheck(ctx context.Context, fxPath, dir, target string) (*ThemeCheck, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("Enter a theme name or path to check")
	}
	out, err := runThemeJSON(ctx, fxPath, dir, "theme", "check", target)
	var check ThemeCheck
	decodeErr := json.Unmarshal(out, &check)
	if decodeErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, decodeErr
	}
	if check.Error != "" {
		return nil, errors.New(check.Error)
	}
	if check.Kind != "theme_check" {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("unexpected theme check response %q", check.Kind)
	}
	return &check, nil
}

// SetTheme runs `fx theme set <name> --json`.
func SetTheme(ctx context.Context, fxPath, dir, name string) (*ThemeSetResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("Choose a theme to apply")
	}
	out, err := runThemeJSON(ctx, fxPath, dir, "theme", "set", name)
	if err != nil {
		if msg := themeErrorFromJSON(out); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	var res ThemeSetResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, errors.New(res.Error)
	}
	return &res, nil
}
