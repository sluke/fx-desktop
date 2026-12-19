// Package fxconfig decides which fx settings the desktop may write with
// `fx config set` and `fx config unset`. It does not read or write the
// settings file itself. Permission, model, provider and account keys stay
// on their own commands, and a deprecated or refused key is not treated as
// writable just because the schema still lists it.
package fxconfig

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type kind int

const (
	kindBool kind = iota
	kindInt
	kindEnum
	kindString
)

type field struct {
	kind kind
	min  int
	max  int
	has  bool
	enum []string
}

// writable is the plain preferences `fx config set` accepts. Dotted keys are
// the children fx documents, such as status_line.context.
var writable = map[string]field{
	"auto_compact_percent":     {kind: kindInt, min: 10, max: 80, has: true},
	"auto_upgrade":             {kind: kindBool},
	"cache_warming":            {kind: kindBool},
	"collapse_tool_calls":      {kind: kindBool},
	"context":                  {kind: kindBool},
	"effort":                   {kind: kindString},
	"fast_mode":                {kind: kindBool},
	"first_call_tool_choice":   {kind: kindEnum, enum: []string{"auto", "none"}},
	"max_agent_steps":          {kind: kindInt, min: 0, has: true},
	"max_tool_result_bytes":    {kind: kindInt, min: 1024, has: true},
	"prompt_history.enabled":   {kind: kindBool},
	"provider_strict":          {kind: kindBool},
	"session_titles":           {kind: kindBool},
	"slash_menu_categories":    {kind: kindBool},
	"sound.attention_required": {kind: kindBool},
	"sound.max":                {kind: kindBool},
	"sound.turn_end":           {kind: kindBool},
	"status_line.context":      {kind: kindBool},
	"status_line.session":      {kind: kindBool},
	"status_line.workspace":    {kind: kindBool},
	"theme":                    {kind: kindString},
	"ultrafast_mode":           {kind: kindBool},
	"update_channel":           {kind: kindEnum, enum: []string{"stable", "dev"}},
	"yolo_acknowledged":        {kind: kindBool},
}

// reservedKeys are settings fx tells config set to leave alone, plus
// deprecated names and keys the schema refuses.
var reservedKeys = map[string]bool{
	"permission": true, "permission_mode": true,
	"model": true, "models": true, "provider": true, "providers": true,
	"credential_source": true, "review_model": true, "workspaces": true,
	"codex_model": true, "grok_model": true, "input_appearance": true,
	"maxxing_mode": true, "notifications": true, "sandbox": true,
	"statusLine": true, "web_fetch_worker_model": true,
	"skill_match_fuzzy": true, "fast_mode_model_bound": true,
	"$schema": true,
}

// Release names which fx the desktop is writing settings for.
// Unknown leaves removed and added keys to fx itself. An exact release
// switches the writable set: startup_scrollback stays writable before
// 0.0.19 and is refused on 0.0.19, whose schema marks it deprecated.
// experimental.monitor and experimental.sandbox_execution are writable
// only on an exact 0.0.19 or later, or on an unknown build.
const (
	ReleaseUnknown     = ""
	ReleaseBefore0019  = "before-0.0.19"
	ReleaseAtLeast0019 = "0.0.19"
)

// SetArgs validates one preference for an unknown fx and returns `config set` argv.
func SetArgs(key, value string) ([]string, error) {
	return SetArgsFor(ReleaseUnknown, nil, key, value)
}

// SetArgsFor validates one preference for a known release. deprecated keys
// come from `config schema` and are refused on every release, including one
// that still lists the name, so a deprecated marker is not treated as writable.
func SetArgsFor(release string, deprecated []string, key, value string) ([]string, error) {
	key, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	if err := releaseKey(release, deprecated, key); err != nil {
		return nil, err
	}
	field, ok := fieldsFor(release)[key]
	if !ok {
		return nil, fmt.Errorf("fx config cannot set %s", key)
	}
	value = strings.TrimSpace(value)
	canonical, err := checkValue(field, value)
	if err != nil {
		return nil, err
	}
	return []string{"config", "set", key, canonical}, nil
}

// UnsetArgs validates one preference for an unknown fx and returns `config unset` argv.
func UnsetArgs(key string) ([]string, error) {
	return UnsetArgsFor(ReleaseUnknown, nil, key)
}

// UnsetArgsFor is UnsetArgs for a known release. Refusing startup_scrollback
// on 0.0.19 leaves a value that is already in the settings file where it is.
func UnsetArgsFor(release string, deprecated []string, key string) ([]string, error) {
	key, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	if err := releaseKey(release, deprecated, key); err != nil {
		return nil, err
	}
	if _, ok := fieldsFor(release)[key]; !ok {
		return nil, fmt.Errorf("fx config cannot unset %s", key)
	}
	return []string{"config", "unset", key}, nil
}

func releaseKey(release string, deprecated []string, key string) error {
	for _, item := range deprecated {
		if item == key {
			return fmt.Errorf("fx config schema marks %s deprecated", key)
		}
	}
	switch key {
	case "startup_scrollback":
		if release == ReleaseAtLeast0019 {
			return fmt.Errorf("startup_scrollback is deprecated on fx 0.0.19; the value already in the settings file is left unchanged")
		}
	case "experimental.monitor", "experimental.sandbox_execution":
		if release == ReleaseBefore0019 {
			return fmt.Errorf("%s requires fx 0.0.19 or later", key)
		}
	}
	return nil
}

func fieldsFor(release string) map[string]field {
	out := make(map[string]field, len(writable)+3)
	for key, value := range writable {
		out[key] = value
	}
	for _, tool := range strings.Fields("glob_files grep_files read_file write_file edit_file web_fetch web_search shell install_skill subagent ask_user_question read_tool_result") {
		out["tool_placement."+tool] = field{kind: kindEnum, enum: []string{"always", "on_demand", "direct", "toolbox"}}
	}
	scrollback := field{kind: kindBool}
	monitor := field{kind: kindBool}
	sandbox := field{kind: kindBool}
	switch release {
	case ReleaseBefore0019:
		out["startup_scrollback"] = scrollback
	case ReleaseAtLeast0019:
		out["experimental.monitor"] = monitor
		out["experimental.sandbox_execution"] = sandbox
	default:
		out["startup_scrollback"] = scrollback
		out["experimental.monitor"] = monitor
		out["experimental.sandbox_execution"] = sandbox
	}
	return out
}

// DeprecatedKeys reads a `config schema` document and returns the keys it
// marks deprecated. A boolean deprecated or x-deprecated field is the marker.
// Description text is not: a sentence that mentions the word is not a flag.
func DeprecatedKeys(schema []byte) ([]string, error) {
	if len(strings.TrimSpace(string(schema))) == 0 {
		return nil, nil
	}
	var doc any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil, err
	}
	found := map[string]bool{}
	walkSchema(doc, "", found)
	keys := make([]string, 0, len(found))
	for key := range found {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func walkSchema(v any, name string, found map[string]bool) {
	switch node := v.(type) {
	case []any:
		for _, item := range node {
			walkSchema(item, "", found)
		}
	case map[string]any:
		key := schemaKey(node, name)
		if key != "" && schemaDeprecated(node) {
			found[key] = true
		}
		for childName, child := range node {
			if childName == "properties" {
				props, ok := child.(map[string]any)
				if !ok {
					continue
				}
				for propName, prop := range props {
					walkSchema(prop, propName, found)
				}
				continue
			}
			walkSchema(child, "", found)
		}
	}
}

func schemaKey(node map[string]any, name string) string {
	if name != "" {
		return name
	}
	for _, field := range []string{"key", "name", "id"} {
		if text, ok := node[field].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func schemaDeprecated(node map[string]any) bool {
	for _, field := range []string{"deprecated", "x-deprecated"} {
		switch value := node[field].(type) {
		case bool:
			if value {
				return true
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(value), "true") || strings.EqualFold(strings.TrimSpace(value), "deprecated") {
				return true
			}
		}
	}
	return false
}

func cleanKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "-") || strings.ContainsAny(key, "\x00\r\n ") {
		return "", fmt.Errorf("Enter a settings key")
	}
	if reservedKeys[key] || strings.HasPrefix(key, "permission.") || strings.HasPrefix(key, "providers.") || strings.HasPrefix(key, "models.") {
		return "", fmt.Errorf("fx config cannot change %s", key)
	}
	return key, nil
}

func checkValue(field field, value string) (string, error) {
	if value == "" || strings.ContainsAny(value, "\x00\r\n") {
		return "", fmt.Errorf("Enter a value")
	}
	switch field.kind {
	case kindBool:
		if value != "true" && value != "false" {
			return "", fmt.Errorf("Enter true or false")
		}
	case kindInt:
		if strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+") {
			return "", fmt.Errorf("Enter a whole number")
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("Enter a whole number")
		}
		if field.has && (n < field.min || (field.max != 0 && n > field.max)) {
			if field.max == 0 {
				return "", fmt.Errorf("Enter a value of at least %d", field.min)
			}
			return "", fmt.Errorf("Enter a value from %d to %d", field.min, field.max)
		}
		return strconv.Itoa(n), nil
	case kindEnum:
		for _, item := range field.enum {
			if value == item {
				return value, nil
			}
		}
		return "", fmt.Errorf("Enter one of %s", strings.Join(field.enum, ", "))
	case kindString:
		if strings.HasPrefix(value, "-") {
			return "", fmt.Errorf("Enter a value that does not start with -")
		}
	}
	return value, nil
}
