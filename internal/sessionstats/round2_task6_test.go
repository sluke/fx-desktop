package sessionstats

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestRound2Task6FinishCloseRetriesPreviouslyFailedGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats.json")
	var attempts atomic.Int32
	store := New(path)
	store.persist = func(p string, snap map[string]Stats) error {
		if attempts.Add(1) == 1 {
			return errors.New("transient disk full")
		}
		return saveSnapshot(p, snap)
	}

	if err := store.Put("sess-1", Stats{InputTokens: 42}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err == nil {
		t.Fatal("first Flush unexpectedly succeeded")
	}

	if err := store.Close(context.Background()); err != nil {
		t.Fatalf("Close did not retry previously failed generation: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("persist attempts = %d, want 2", attempts.Load())
	}
}
