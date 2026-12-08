package fxcli

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRound2Task6RunDoesNotMutateCallerArgsSlice(t *testing.T) {
	backing := []string{"status", "sentinel"}
	args := backing[:1]
	_ = Run(context.Background(), filepath.Join(t.TempDir(), "nonexistent-fx"), "", &map[string]any{}, args...)
	if backing[1] != "sentinel" {
		t.Fatalf("Run mutated caller backing array: backing[1] = %q, want sentinel", backing[1])
	}
}
