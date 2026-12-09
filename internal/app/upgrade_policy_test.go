package app

import (
	"os"
	"path/filepath"
	"testing"

	"fx-desktop/internal/testutil"
)

func TestLaunchUpgradeStaysSingleOwner(t *testing.T) {
	cases := []struct {
		name                    string
		pref, envSet, known, on bool
		env                     string
		want                    bool
	}{
		{name: "preference off", env: "0", envSet: true, want: false},
		{name: "desktop owns a disabled upstream", pref: true, env: "0", envSet: true, known: true, on: true, want: true},
		{name: "env enables fx", pref: true, env: "1", envSet: true, want: false},
		{name: "settings enable fx", pref: true, known: true, on: true, want: false},
		{name: "settings explicitly off", pref: true, known: true, on: false, want: true},
		{name: "nothing else asked", pref: true, want: true},
		{name: "ambiguous env", pref: true, env: "maybe", envSet: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := launchUpgradeAllowed(tc.pref, tc.env, tc.envSet, tc.known, tc.on)
			if got != tc.want {
				t.Fatalf("allowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadAutoUpgrade(t *testing.T) {
	home := testutil.IsolateHome(t)
	root := filepath.Join(home, ".fx")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "settings.json")
	if known, _ := readAutoUpgrade(); known {
		t.Fatal("missing settings looked like a choice")
	}
	if err := os.WriteFile(path, []byte(`{"startup_scrollback":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if known, _ := readAutoUpgrade(); known {
		t.Fatal("a file without auto_upgrade looked like a choice")
	}
	if err := os.WriteFile(path, []byte(`{"auto_upgrade":false,"startup_scrollback":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	known, enabled := readAutoUpgrade()
	if !known || enabled {
		t.Fatalf("known=%v enabled=%v", known, enabled)
	}
	if err := os.WriteFile(path, []byte(`{"auto_upgrade":"yes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	known, enabled = readAutoUpgrade()
	if !known || !enabled {
		t.Fatalf("unreadable value known=%v enabled=%v", known, enabled)
	}
}
