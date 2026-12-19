package app

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

var profileKeyName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,59}\.key$`)

func validGatewayURL(address string) bool {
	if address == "https://ai-gateway.vercel.sh" || address == "https://ai-gateway.vercel.sh/" {
		return true
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		return false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0 && strings.TrimSuffix(address, "/") == "http://"+net.JoinHostPort(u.Hostname(), strconv.Itoa(int(port)))
}

// Store only a filename. fx opens the private file in its own profile and
// stays responsible for checking ownership and obtaining the credential.
func setProfileEndpoint(path, action, provider, address, key string) error {
	provider = strings.TrimSpace(provider)
	address = strings.TrimSpace(address)
	key = strings.TrimSpace(key)
	if action != "gateway-default" {
		if !profileKeyName.MatchString(key) {
			return fmt.Errorf("Choose a .key filename in the fx profile")
		}
		// Windows synthesizes Unix mode bits. Leave ACL checks to fx there.
		info, err := os.Lstat(filepath.Join(filepath.Dir(path), key))
		if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return fmt.Errorf("Use a private .key file in the fx profile (mode 0600)")
		}
	}
	auth, _ := json.Marshal(map[string]string{"type": "bearer", "file": key})
	return withFxJSON(path, settingsLockPath(path), func(root map[string]json.RawMessage) (bool, error) {
		switch action {
		case "gateway-default":
			if _, ok := root["gateway_endpoint"]; !ok {
				return false, nil
			}
			delete(root, "gateway_endpoint")
		case "gateway-endpoint":
			if !validGatewayURL(address) {
				return false, fmt.Errorf("Use https://ai-gateway.vercel.sh or http://127.0.0.1:port or http://[::1]:port")
			}
			endpoint, _ := json.Marshal(map[string]any{"base_url": address, "auth": json.RawMessage(auth)})
			root["gateway_endpoint"] = endpoint
		case "provider-key-file":
			providers, err := decodeSettingsObject(root["providers"])
			if err != nil {
				return false, err
			}
			entry, err := decodeSettingsObject(providers[provider])
			if err != nil || provider == "" || len(entry) == 0 {
				return false, fmt.Errorf("Choose an existing custom provider")
			}
			entry["auth"] = auth
			providers[provider], err = json.Marshal(entry)
			if err != nil {
				return false, err
			}
			root["providers"], err = json.Marshal(providers)
			if err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("Unknown profile action")
		}
		return true, nil
	})
}
