package sessionstats

import (
	"context"
	"fmt"
	"testing"
	"time"

	"fx-desktop/internal/testutil"
)

func TestPutNoopDoesNotBumpPersistGenAndPruneEvictsOldest(t *testing.T) {
	testutil.IsolateHome(t)
	store, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())

	st := Stats{
		ContextUsed:  100,
		ContextTotal: 1000,
		UpdatedMS:    10,
	}
	if err := store.Put("s1", st); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	store.mu.Lock()
	genAfterFirst := store.persistGen
	store.mu.Unlock()

	// Identical Put must not dirty the store or schedule a disk write.
	if err := store.Put("s1", st); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	genAfterDup := store.persistGen
	store.mu.Unlock()
	if genAfterDup != genAfterFirst {
		t.Fatalf("duplicate Put bumped persistGen from %d to %d", genAfterFirst, genAfterDup)
	}

	// Burst of updates followed by immediate Flush must complete well below debounce delay.
	start := time.Now()
	for i := 0; i < 50; i++ {
		if err := store.Put("s1", Stats{ContextUsed: 200 + i, ContextTotal: 1000, UpdatedMS: int64(20 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed >= persistDebounce {
		t.Fatalf("Flush waited %v (>= debounce %v)", elapsed, persistDebounce)
	}
	again, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close(context.Background())
	if got := again.Get("s1"); got.ContextUsed != 249 {
		t.Fatalf("reloaded s1 = %+v, want ContextUsed=249", got)
	}

	// Verify single-eviction fast path removes exact oldest entry when at maxEntries+1.
	store.mu.Lock()
	store.data = make(map[string]Stats, maxEntries+1)
	for i := 0; i < maxEntries; i++ {
		store.data[fmt.Sprintf("k-%d", i)] = Stats{UpdatedMS: int64(100 + i)}
	}
	store.data["oldest-key"] = Stats{UpdatedMS: 1}
	store.pruneLocked()
	_, stillThere := store.data["oldest-key"]
	count := len(store.data)
	store.mu.Unlock()
	if stillThere || count != maxEntries {
		t.Fatalf("after pruneLocked: oldest stillThere=%v, count=%d, want false and %d", stillThere, count, maxEntries)
	}
}
