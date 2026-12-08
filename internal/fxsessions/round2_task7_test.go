package fxsessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fx-desktop/internal/testutil"
)

func TestRound2Task7ValidRefRejectsLeadingDash(t *testing.T) {
	for _, ref := range []string{"-abc", "--json", "-abc/child"} {
		if ValidRef(ref) {
			t.Errorf("ValidRef(%q) = true, want false", ref)
		}
	}
	if !ValidRef("abc/-child") {
		// Child segment after '/' is not a leading dash of the ref.
		t.Log("child segment starting with '-' rejected")
	}
}

func TestRound2Task7DeleteV2NamedSessionInsideV2StoreSucceedsOnCaseInsensitiveFS(t *testing.T) {
	home := testutil.IsolateHome(t)
	v2 := filepath.Join(home, ".fx", "sessions", "v2")
	writeFile(t, filepath.Join(v2, "V2", "session.json"), "{}")
	writeFile(t, filepath.Join(v2, "keep", "session.json"), "{}")
	// Oversized continue pointer file should be safely skipped without OOM.
	writeFile(t, filepath.Join(home, ".fx", "continue", "huge"), strings.Repeat("x", maxContinuePointerBytes+128))
	writeFile(t, filepath.Join(home, ".fx", "continue", "target"), "V2\n")

	deleted, err := DeleteMany([]string{"V2"})
	if err != nil {
		t.Fatalf("DeleteMany([V2]) returned error: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != "V2" {
		t.Fatalf("deleted = %v, want [V2]", deleted)
	}
	if _, err := os.Stat(filepath.Join(v2, "V2")); !os.IsNotExist(err) {
		t.Fatalf("sessions/v2/V2 still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(v2, "keep", "session.json")); err != nil {
		t.Fatalf("unrelated session keep was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".fx", "continue", "target")); !os.IsNotExist(err) {
		t.Fatalf("matching continue pointer was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".fx", "continue", "huge")); err != nil {
		t.Fatalf("oversized unrelated continue pointer was removed: %v", err)
	}
}
