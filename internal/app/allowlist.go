package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxhome"
)

// fx writes persistent allow rules in two places in ~/.fx/settings.json:
//
//	permission                 user scope, shared by every workspace
//	workspaces[path].permission local scope, shadows the user rules
//
// fx accepts a decision string or a category map. A category can hold a
// wildcard decision string or a map of patterns. The file is
// read and rewritten through the same settings.lock fx itself uses, and the
// replacement is atomic.
var allowlistToolNames = map[string]string{
	"*":         "All tools",
	"web_fetch": "Web fetch",
	"read":      "Read files",
	"edit":      "Edit files",
	"glob":      "Glob files",
	"grep":      "Grep files",
	"skill":     "Skills",
	"subagent":  "Subagents",
}

// allowlistToolAlias maps older tool names onto the key fx actually checks.
// write_file and edit_file are edit; installing or opening a skill is skill.
func allowlistToolAlias(category string) string {
	switch category {
	case "write", "write_file", "edit_file":
		return "edit"
	case "install_skill":
		return "skill"
	default:
		return category
	}
}

func fxSettingsPath() (string, error) {
	root, err := fxhome.Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "settings.json"), nil
}

func settingsLockPath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".lock"
}

func allowlistWorkspaceKey(workspace string) string {
	if workspace == "" {
		return ""
	}
	path, err := filepath.Abs(workspace)
	if err != nil {
		path = filepath.Clean(workspace)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path)
}

// readSettingsRoot reads fx's settings document. A file that does not exist
// yet is an empty document, reported through missing: fx writes settings.json
// when something is first changed, so its absence means "no settings", and
// showing the page a raw "no such file" for it was wrong.
func readSettingsRoot(path string) (root map[string]json.RawMessage, missing bool, err error) {
	file, err := openSettingsRead(path)
	if errors.Is(err, fs.ErrNotExist) {
		return make(map[string]json.RawMessage), true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read fx settings: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("read fx settings: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("fx configuration is not a regular file")
	}
	const maxConfigBytes = 1 << 20
	if info.Size() > maxConfigBytes {
		return nil, false, fmt.Errorf("fx configuration exceeds 1 MiB")
	}
	wantCap := maxConfigBytes + 1
	if sz := int(info.Size()); sz >= 0 && sz+1 < wantCap {
		wantCap = sz + 1
	}
	data := make([]byte, 0, wantCap)
	r := io.LimitReader(file, maxConfigBytes+1)
	for {
		if len(data) == cap(data) {
			if len(data) > maxConfigBytes {
				return nil, false, fmt.Errorf("fx configuration exceeds 1 MiB")
			}
			grown := make([]byte, len(data), min(cap(data)*2+512, maxConfigBytes+1))
			copy(grown, data)
			data = grown
		}
		n, readErr := r.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, false, fmt.Errorf("read fx settings: %w", readErr)
		}
	}
	if len(data) > maxConfigBytes {
		return nil, false, fmt.Errorf("fx configuration exceeds 1 MiB")
	}
	root, err = parseSettingsRoot(data)
	return root, false, err
}

// settingsLinkError is the answer for a settings.json that is a symbolic link
// whose target cannot be read. "No such file" has two meanings here and only
// one of them is an empty document: a path with nothing at it may be created,
// a link to a missing file belongs to the user and is not replaced.
func settingsLinkError(path string) error {
	target, err := os.Readlink(path)
	if err != nil || target == "" {
		return fmt.Errorf("fx settings is a link that cannot be followed. Fix or remove the link, then try again")
	}
	return fmt.Errorf("fx settings is a link to %q, which does not exist. Create that file or remove the link, then try again", target)
}

// settingsIsLink reports whether path itself is a symbolic link, whatever it
// points at.
func settingsIsLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func parseSettingsRoot(data []byte) (map[string]json.RawMessage, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse fx settings: %w", err)
	}
	if root == nil {
		root = make(map[string]json.RawMessage)
	}
	return root, nil
}

func decodeSettingsObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return make(map[string]json.RawMessage), nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	if value == nil {
		value = make(map[string]json.RawMessage)
	}
	return value, nil
}

func decodePermission(raw json.RawMessage) (map[string]map[string]string, error) {
	permission := make(map[string]map[string]string)
	if len(raw) == 0 || string(raw) == "null" {
		return permission, nil
	}
	var decision string
	if raw[0] == '"' && json.Unmarshal(raw, &decision) == nil {
		permission["*"] = map[string]string{"*": decision}
		return permission, nil
	}
	var categories map[string]json.RawMessage
	if err := json.Unmarshal(raw, &categories); err != nil {
		return nil, err
	}
	for category, rules := range categories {
		if len(rules) > 0 && rules[0] == '"' && json.Unmarshal(rules, &decision) == nil {
			permission[category] = map[string]string{"*": decision}
			continue
		}
		var patterns map[string]string
		if err := json.Unmarshal(rules, &patterns); err != nil {
			return nil, err
		}
		permission[category] = patterns
	}
	return permission, nil
}

// Keep untouched shorthand decisions in the shape used by the source file.
func encodePermission(original json.RawMessage, permission map[string]map[string]string) json.RawMessage {
	if len(original) > 0 && original[0] == '"' && len(permission) == 1 {
		if decision, ok := permission["*"]["*"]; ok && len(permission["*"]) == 1 {
			return encodeSettingsValue(decision)
		}
	}
	var existing map[string]json.RawMessage
	_ = json.Unmarshal(original, &existing)
	result := make(map[string]json.RawMessage, len(permission))
	for category, patterns := range permission {
		raw := existing[category]
		if decision, ok := patterns["*"]; ok && len(patterns) == 1 && len(raw) > 0 && raw[0] == '"' {
			result[category] = encodeSettingsValue(decision)
		} else {
			result[category] = encodeSettingsValue(patterns)
		}
	}
	return encodeSettingsValue(result)
}

func encodeSettingsValue(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func localWorkspaceKey(workspaces map[string]json.RawMessage, workspace string) string {
	key := allowlistWorkspaceKey(workspace)
	if _, ok := workspaces[key]; ok {
		return key
	}
	for existing := range workspaces {
		if filepath.Clean(existing) == key {
			return existing
		}
	}
	return key
}

func allowlistCategory(kind, tool string) (string, error) {
	switch kind {
	case "tool":
		category := allowlistToolAlias(strings.TrimSpace(tool))
		if category == "" {
			return "", fmt.Errorf("Choose a tool")
		}
		if _, ok := allowlistToolNames[category]; !ok {
			return "", fmt.Errorf("Unsupported tool category")
		}
		return category, nil
	case "command":
		return "bash", nil
	case "url":
		return "url", nil
	case "domain":
		return "web_fetch", nil
	}
	return "", fmt.Errorf("Choose a rule kind")
}

// allowlistTarget maps the UI kind (and tool category) to the storage category
// and key. Patterns are the exact strings fx stores.
func allowlistTarget(kind, tool, pattern string) (category, key string, err error) {
	category, err = allowlistCategory(kind, tool)
	if err != nil {
		return "", "", err
	}
	if kind == "tool" {
		return category, "*", nil
	}
	key = strings.TrimSpace(pattern)
	if key == "" {
		return "", "", fmt.Errorf("Enter a pattern")
	}
	if strings.ContainsRune(key, 0) {
		return "", "", fmt.Errorf("The pattern cannot contain NUL")
	}
	if kind == "domain" {
		key = strings.TrimPrefix(key, "domain:")
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			return "", "", fmt.Errorf("Enter a domain such as example.com")
		}
		key = "domain:" + key
	}
	return category, key, nil
}

func mutatePermission(root map[string]json.RawMessage, workspace, scope string, create bool, fn func(map[string]map[string]string)) error {
	switch scope {
	case "user":
		raw, exists := root["permission"]
		if !exists && !create {
			return nil
		}
		perm, err := decodePermission(raw)
		if err != nil {
			return fmt.Errorf("parse user permission rules: %w", err)
		}
		fn(perm)
		if len(perm) == 0 {
			delete(root, "permission")
		} else {
			root["permission"] = encodePermission(raw, perm)
		}
		return nil
	case "local":
		rawWorkspaces, exists := root["workspaces"]
		if !exists && !create {
			return nil
		}
		workspaces, err := decodeSettingsObject(rawWorkspaces)
		if err != nil {
			return fmt.Errorf("parse fx workspaces: %w", err)
		}
		key := localWorkspaceKey(workspaces, workspace)
		rawWS, wsExists := workspaces[key]
		if !wsExists && !create {
			return nil
		}
		ws, err := decodeSettingsObject(rawWS)
		if err != nil {
			return fmt.Errorf("parse workspace settings: %w", err)
		}
		perm, err := decodePermission(ws["permission"])
		if err != nil {
			return fmt.Errorf("parse workspace permission rules: %w", err)
		}
		fn(perm)
		if len(perm) == 0 {
			delete(ws, "permission")
		} else {
			ws["permission"] = encodePermission(ws["permission"], perm)
		}
		if len(ws) == 0 {
			delete(workspaces, key)
		} else {
			workspaces[key] = encodeSettingsValue(ws)
		}
		if len(workspaces) == 0 {
			delete(root, "workspaces")
		} else {
			root["workspaces"] = encodeSettingsValue(workspaces)
		}
		return nil
	}
	return fmt.Errorf("Choose local or user scope")
}

func writeSettingsRoot(path string, root map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// A settings.json kept in a dotfiles checkout is a symbolic link. The
	// file it names is replaced, where it lives: renaming over the link
	// turned it into a regular file and left the linked file without the
	// change. The lock stays beside the link, where fx looks for it.
	//
	// A link whose target cannot be resolved is left alone and reported:
	// renaming over it would silently replace the user's link with a regular
	// file, which is the same loss by another route (r10).
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return settingsLinkError(path)
		}
		path = target
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".settings-*.json")
	if err != nil {
		return fmt.Errorf("create settings temporary file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("replace fx settings: %w", err)
	}
	return nil
}

// allowlistApplyAt is the pure settings mutation used by the native Rules
// page and its tests. It returns an error rather than touching the file if the
// rule is malformed.
func allowlistApplyAt(path, workspace, action, scope, kind, tool, pattern string) error {
	_, err := allowlistApplyAndLoadAt(path, workspace, action, scope, kind, tool, pattern)
	return err
}

func allowlistApplyAndLoadAt(path, workspace, action, scope, kind, tool, pattern string) ([]chrome.AllowlistRule, error) {
	var category, key string
	var err error
	switch action {
	case "reset-all":
		// Reset scope does not need a kind or pattern.
	case "reset":
		if category, err = allowlistCategory(kind, tool); err != nil {
			return nil, err
		}
	case chrome.AllowlistRemoveRule:
		// A listed row names its rule exactly: kind carries the stored
		// category and tool the stored key, with nothing trimmed or rebuilt.
		category, key = kind, tool
		if category == "" {
			return nil, fmt.Errorf("This rule cannot be identified")
		}
	default:
		if category, key, err = allowlistTarget(kind, tool, pattern); err != nil {
			return nil, err
		}
	}
	if scope != "local" && scope != "user" {
		return nil, fmt.Errorf("Choose local or user scope")
	}
	if scope == "local" && workspace == "" {
		return nil, fmt.Errorf("This workspace has no directory")
	}
	unlock, err := lockSettingsFile(settingsLockPath(path))
	if err != nil {
		return nil, err
	}
	defer unlock()
	root, missing, err := readSettingsRoot(path)
	if err != nil {
		return nil, err
	}
	if missing && action != "add" && action != "add-ask" && action != "add-deny" {
		// Nothing is stored, so there is nothing to remove, and removing
		// must not be what creates the file.
		return nil, nil
	}
	if missing && settingsIsLink(path) {
		// The document is missing because the link's target is, not because
		// nothing was ever written. Say so before building anything, and
		// leave the link exactly as it is.
		return nil, settingsLinkError(path)
	}
	switch action {
	case "add", "add-ask", "add-deny":
		decision := "allow"
		switch action {
		case "add-ask":
			decision = "ask"
		case "add-deny":
			decision = "deny"
		}
		err = mutatePermission(root, workspace, scope, true, func(perm map[string]map[string]string) {
			if perm[category] == nil {
				perm[category] = make(map[string]string)
			}
			perm[category][key] = decision
		})
	case "remove", chrome.AllowlistRemoveRule:
		err = mutatePermission(root, workspace, scope, false, func(perm map[string]map[string]string) {
			delete(perm[category], key)
			if len(perm[category]) == 0 {
				delete(perm, category)
			}
		})
	case "reset":
		err = mutatePermission(root, workspace, scope, false, func(perm map[string]map[string]string) {
			delete(perm, category)
		})
	case "reset-all":
		err = mutatePermission(root, workspace, scope, false, func(perm map[string]map[string]string) {
			for category := range perm {
				delete(perm, category)
			}
		})
	default:
		return nil, fmt.Errorf("Unsupported allowlist action")
	}
	if err != nil {
		return nil, err
	}
	if err := writeSettingsRoot(path, root); err != nil {
		return nil, err
	}
	return allowlistRulesFromRoot(root, workspace)
}

func allowlistRulesAt(path, workspace string) ([]chrome.AllowlistRule, error) {
	root, _, err := readSettingsRoot(path)
	if err != nil {
		return nil, err
	}
	return allowlistRulesFromRoot(root, workspace)
}

func allowlistRulesFromRoot(root map[string]json.RawMessage, workspace string) ([]chrome.AllowlistRule, error) {
	var rules []chrome.AllowlistRule
	if raw, ok := root["permission"]; ok {
		perm, err := decodePermission(raw)
		if err != nil {
			return nil, fmt.Errorf("parse user permission rules: %w", err)
		}
		rules = appendAllowlistRules(rules, "user", perm)
	}
	if rawWorkspaces, ok := root["workspaces"]; ok {
		workspaces, err := decodeSettingsObject(rawWorkspaces)
		if err != nil {
			return nil, fmt.Errorf("parse fx workspaces: %w", err)
		}
		if raw, ok := workspaces[localWorkspaceKey(workspaces, workspace)]; ok {
			ws, err := decodeSettingsObject(raw)
			if err != nil {
				return nil, fmt.Errorf("parse workspace settings: %w", err)
			}
			perm, err := decodePermission(ws["permission"])
			if err != nil {
				return nil, fmt.Errorf("parse workspace permission rules: %w", err)
			}
			rules = appendAllowlistRules(rules, "local", perm)
		}
	}
	sort.SliceStable(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		return a.Pattern < b.Pattern
	})
	return rules, nil
}

func appendAllowlistRules(out []chrome.AllowlistRule, scope string, perm map[string]map[string]string) []chrome.AllowlistRule {
	categories := make([]string, 0, len(perm))
	for category := range perm {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	for _, category := range categories {
		keys := make([]string, 0, len(perm[category]))
		for key := range perm[category] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		kind, label := allowlistCategoryLabel(category)
		for _, key := range keys {
			pattern := key
			switch kind {
			case "domain":
				pattern = strings.TrimPrefix(key, "domain:")
			case "tool":
				pattern = key
			}
			out = append(out, chrome.AllowlistRule{
				Scope: scope, Kind: kind, Category: category, Key: key, Label: label,
				Pattern: pattern, Decision: perm[category][key],
			})
		}
	}
	return out
}

func allowlistCategoryLabel(category string) (kind, label string) {
	switch category {
	case "bash":
		return "command", "Command"
	case "url":
		return "url", "URL"
	case "web_fetch":
		return "domain", "Web fetch"
	default:
		name, ok := allowlistToolNames[category]
		if !ok {
			name = category
		}
		return "tool", "Tool · " + name
	}
}

func (c *Coordinator) runAllowlist(s *ProjectWindow, action, scope, kind, key, pattern string) {
	if c.quitting() {
		return
	}
	state := &s.shell.Tools
	if state.Busy {
		return
	}
	path, err := fxSettingsPath()
	if err != nil {
		state.AllowProblem = err.Error()
		s.invalidate()
		return
	}
	if action == "remove" || action == chrome.AllowlistRemoveRule || action == "reset" || action == "reset-all" {
		message := "Remove this persistent allow rule?"
		if action == "reset" {
			message = "Reset every persistent rule of this kind in the selected scope?"
		}
		if action == "reset-all" {
			if scope == "user" {
				message = "Reset every persistent user allow rule? This affects all workspaces."
			} else {
				message = "Reset every persistent allow rule for this workspace? User rules and other workspaces are not touched."
			}
		}
		state.Busy = true
		result, dialogErr := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: s.winSnapshot(), Type: mygo.MessageWarning, Title: "Change fx allow rules",
			Message: message, Buttons: []string{"Cancel", "Continue"}, DefaultButton: 0, CancelButton: 0,
		})
		if dialogErr != nil || result.Button != 1 || c.quitting() {
			state.Busy = false
			return
		}
		if w := s.winSnapshot(); w != nil && w.IsDestroyed() {
			state.Busy = false
			return
		}
	}
	state.Generation++
	generation := state.Generation
	state.Busy = true
	mutating := action != "load"
	if mutating {
		s.toolsJob = true
	}
	state.AllowProblem = ""
	s.invalidate()
	workspace := s.project
	go func() {
		var (
			applyErr error
			rules    []chrome.AllowlistRule
			loadErr  error
		)
		if mutating {
			rules, applyErr = allowlistApplyAndLoadAt(path, workspace, action, scope, kind, key, pattern)
			if applyErr != nil {
				rules, loadErr = allowlistRulesAt(path, workspace)
			}
		} else {
			rules, loadErr = allowlistRulesAt(path, workspace)
		}
		s.dispatch(func() {
			if mutating {
				s.toolsJob = false
			}
			if s.shell.Tools.Generation != generation || !s.shell.Tools.Open {
				return
			}
			state := &s.shell.Tools
			state.Busy = false
			state.AllowRules = rules
			if applyErr != nil {
				state.AllowProblem = applyErr.Error()
			} else if loadErr != nil {
				state.AllowProblem = loadErr.Error()
			}
			s.invalidate()
			if applyErr == nil && mutating {
				go s.refreshFxInfo()
			}
		})
	}()
}
