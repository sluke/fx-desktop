package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// withFxJSON reuses the advisory lock and atomic replacement used by Rules.
// fx also uses mcp.lock for writes to either layer of the MCP config.
func withFxJSON(path, lock string, update func(map[string]json.RawMessage) (bool, error)) error {
	unlock, err := lockSettingsFile(lock)
	if err != nil {
		return err
	}
	defer unlock()
	root, missing, err := readSettingsRoot(path)
	if err != nil {
		return err
	}
	if missing && settingsIsLink(path) {
		return settingsLinkError(path)
	}
	changed, err := update(root)
	if !changed || err != nil {
		return err
	}
	return writeSettingsRoot(path, root)
}

func setWorkspaceCaptureAt(path string, enabled bool) error {
	return withFxJSON(path, settingsLockPath(path), func(root map[string]json.RawMessage) (bool, error) {
		experimental, err := decodeSettingsObject(root["experimental"])
		if err != nil {
			return false, fmt.Errorf("read experimental settings: %w", err)
		}
		value, _ := json.Marshal(enabled)
		if string(experimental["workspace_capture"]) == string(value) {
			return false, nil
		}
		experimental["workspace_capture"] = value
		root["experimental"], err = json.Marshal(experimental)
		return true, err
	})
}

// migrateLegacyDisplayAt copies documented booleans that have no current
// value. The legacy object is kept for older versions and as a record of any
// conflicting or unrecognized fields.
func migrateLegacyDisplayAt(path string) (int, error) {
	copied := 0
	err := withFxJSON(path, settingsLockPath(path), func(root map[string]json.RawMessage) (bool, error) {
		copyGroups := func(layer map[string]json.RawMessage) error {
			for _, group := range []struct {
				old, current string
				keys         []string
			}{
				{"statusLine", "status_line", []string{"context", "session", "workspace"}},
				{"notifications", "sound", []string{"turn_end", "attention_required", "max"}},
			} {
				if len(layer[group.old]) == 0 {
					continue
				}
				old, err := decodeSettingsObject(layer[group.old])
				if err != nil {
					return fmt.Errorf("read %s: %w", group.old, err)
				}
				current, err := decodeSettingsObject(layer[group.current])
				if err != nil {
					return fmt.Errorf("read %s: %w", group.current, err)
				}
				changed := false
				for _, key := range group.keys {
					raw, set := old[key]
					if _, exists := current[key]; exists || !set || (string(raw) != "true" && string(raw) != "false") {
						continue
					}
					current[key] = raw
					copied++
					changed = true
				}
				if changed {
					layer[group.current], err = json.Marshal(current)
					if err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := copyGroups(root); err != nil {
			return false, err
		}
		if len(root["workspaces"]) != 0 {
			workspaces, err := decodeSettingsObject(root["workspaces"])
			if err != nil {
				return false, fmt.Errorf("read workspace settings: %w", err)
			}
			before := copied
			for dir, raw := range workspaces {
				layer, err := decodeSettingsObject(raw)
				if err != nil {
					return false, fmt.Errorf("read workspace settings for %s: %w", dir, err)
				}
				count := copied
				if err := copyGroups(layer); err != nil {
					return false, err
				}
				if copied != count {
					workspaces[dir], err = json.Marshal(layer)
					if err != nil {
						return false, err
					}
				}
			}
			if copied != before {
				root["workspaces"], err = json.Marshal(workspaces)
				if err != nil {
					return false, err
				}
			}
		}
		return copied > 0, nil
	})
	return copied, err
}

func setMCPSharingAt(root, project, scope, name string, shared bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("Enter a server name")
	}
	path := filepath.Join(root, "mcp.json")
	switch scope {
	case "global":
	case "project":
		path = filepath.Join(project, ".mcp.json")
	default:
		return fmt.Errorf("Choose the server’s global or project scope")
	}
	return withFxJSON(path, filepath.Join(root, "mcp.lock"), func(root map[string]json.RawMessage) (bool, error) {
		serverKey := "mcpServers"
		if _, legacy := root["mcp"]; scope == "global" && legacy {
			serverKey = "mcp"
		}
		servers, err := decodeSettingsObject(root[serverKey])
		if err != nil {
			return false, err
		}
		raw, ok := servers[name]
		if !ok {
			return false, fmt.Errorf("Server %q was not found in the selected scope", name)
		}
		server, err := decodeSettingsObject(raw)
		if err != nil {
			return false, err
		}
		var command string
		var argv []string
		rawCommand := server["command"]
		hasCommand := json.Unmarshal(rawCommand, &command) == nil && strings.TrimSpace(command) != ""
		if !hasCommand {
			hasCommand = json.Unmarshal(rawCommand, &argv) == nil && len(argv) > 0 && strings.TrimSpace(argv[0]) != ""
		}
		var transport string
		_ = json.Unmarshal(server["type"], &transport)
		if !hasCommand || (transport != "" && transport != "stdio") || len(server["url"]) != 0 {
			return false, fmt.Errorf("Server %q is not configured as stdio", name)
		}
		value, _ := json.Marshal(shared)
		if string(server["shared"]) == string(value) || (shared && len(server["shared"]) == 0) {
			return false, nil
		}
		server["shared"] = value
		servers[name], err = json.Marshal(server)
		if err != nil {
			return false, err
		}
		root[serverKey], err = json.Marshal(servers)
		return true, err
	})
}

func applyFxSettingsAction(action, project, scope, name string) (string, error) {
	path, err := fxSettingsPath()
	if err != nil {
		return "", err
	}
	root := filepath.Dir(path)
	if action == "capture-on" {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return "", err
		}
	}
	switch action {
	case "capture-on", "capture-off":
		enabled := action == "capture-on"
		if err := setWorkspaceCaptureAt(path, enabled); err != nil {
			return "", err
		}
		status := "disabled"
		if enabled {
			status = "enabled"
		}
		return "Workspace capture " + status + " for newly started fx processes.", nil
	case "settings-migrate":
		count, err := migrateLegacyDisplayAt(path)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Copied %d legacy display settings into unset fields.", count), nil
	case "mcp-share", "mcp-isolate":
		shared := action == "mcp-share"
		if err := setMCPSharingAt(root, project, scope, name, shared); err != nil {
			return "", err
		}
		return fmt.Sprintf("Saved stdio sharing: %t. Start a new fx session to load it.", shared), nil
	}
	return "", fmt.Errorf("Unsupported settings action %q", action)
}
