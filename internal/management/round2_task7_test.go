package management

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRound2Task7SessionValidationMCPPairsAndSameFilePrimary(t *testing.T) {
	for _, action := range []string{"session-inspect", "session-recover"} {
		for _, bad := range []string{"../escape", "root/sub", "-flag", "id with space"} {
			if _, _, err := Command(action, Form{SessionID: bad}); err == nil {
				t.Errorf("%s accepted invalid id %q", action, bad)
			}
		}
		if _, _, err := Command(action, Form{SessionID: "valid_id-123"}); err != nil {
			t.Errorf("%s rejected valid id: %v", action, err)
		}
	}

	// mcpPairs rejects leading '-' and bare '\r'.
	if _, _, err := Command("mcp-add", Form{Name: "srv", Command: "npx", Environment: "-H=1"}); err == nil {
		t.Fatal("mcp-add accepted leading-dash env pair")
	}
	if _, _, err := Command("mcp-add", Form{Name: "srv", Command: "npx", Environment: "A=1\rB=2"}); err == nil {
		t.Fatal("mcp-add accepted bare carriage return in env pair")
	}

	// GlobalArgs detects symlink alias of primary workspace via os.SameFile.
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	alias := filepath.Join(base, "alias")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(proj, alias); err == nil {
		if _, err := GlobalArgs("", alias, proj); err == nil {
			t.Fatal("GlobalArgs allowed symlink alias of primary workspace")
		}
		if err := ValidateDirectories("workspace-add", Form{Directory: alias, Project: proj}); err == nil {
			t.Fatal("ValidateDirectories allowed symlink alias of primary workspace")
		}
	}

	// CommandNoStat does not stat the directory, while ValidateDirectories does.
	missing := filepath.Join(base, "does-not-exist")
	if _, _, err := CommandNoStat("workspace-add", Form{Directory: missing}); err != nil {
		t.Fatalf("CommandNoStat failed on syntax-valid missing path: %v", err)
	}
	if err := ValidateDirectories("workspace-add", Form{Directory: missing}); err == nil {
		t.Fatal("ValidateDirectories succeeded on missing path")
	}
}
