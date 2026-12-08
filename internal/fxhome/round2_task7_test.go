package fxhome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRound2Task7RejectsDanglingSymlink(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "dangling-fx")
	target := filepath.Join(base, "missing-target")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	t.Setenv("FX_HOME", link)
	if got, err := Root(); err == nil {
		t.Fatalf("Root() accepted dangling symlink FX_HOME: %q", got)
	}
}
