package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"fx-desktop/internal/fxhome"
)

// launchUpgradeAllowed decides whether the desktop's own "check on launch"
// may start `fx upgrade`. fx's auto_upgrade setting and FX_AUTO_UPGRADE are
// a different owner. When either one tells fx to upgrade itself, the desktop
// stays out so two background updates do not run together. An explicit
// FX_AUTO_UPGRADE disable leaves the launch preference in charge even if the
// settings file still says auto_upgrade.
func launchUpgradeAllowed(pref bool, env string, envSet bool, autoKnown, autoEnabled bool) (bool, string) {
	if !pref {
		return false, "check on launch is off"
	}
	if envSet {
		switch strings.ToLower(strings.TrimSpace(env)) {
		case "0", "false", "off", "no":
			return true, ""
		default:
			return false, "FX_AUTO_UPGRADE is set, so fx owns the update"
		}
	}
	if autoKnown && autoEnabled {
		return false, "auto_upgrade is on, so fx owns the update"
	}
	return true, ""
}

// readAutoUpgrade reports whether ~/.fx/settings.json (or FX_HOME) sets
// auto_upgrade. A missing file or a missing key is unknown, not off.
// A value that is present but not a boolean is treated as enabled so the
// desktop does not start a second update beside a setting it cannot read.
func readAutoUpgrade() (known, enabled bool) {
	root, err := fxhome.Root()
	if err != nil {
		return false, false
	}
	body, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil {
		return false, false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return true, true
	}
	raw, ok := doc["auto_upgrade"]
	if !ok {
		return false, false
	}
	var value bool
	if json.Unmarshal(raw, &value) != nil {
		return true, true
	}
	return true, value
}
