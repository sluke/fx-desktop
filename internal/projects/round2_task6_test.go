package projects

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRound2Task6TouchEmptyAndNormalizeKeepsNewestCleaned(t *testing.T) {
	s := &Store{}
	s.Touch("")
	s.Touch("   ")
	s.TouchAsync("", nil)
	if got := s.List(); len(got) != 0 {
		t.Fatalf("empty Touch inserted entries: %+v", got)
	}

	older := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	s.entries = []Entry{
		{Path: "/tmp/proj", LastOpened: older},
		{Path: "/tmp/proj/", LastOpened: newer},
	}
	s.normalize()
	got := s.List()
	if len(got) != 1 || got[0].Path != filepath.Clean("/tmp/proj") || !got[0].LastOpened.Equal(newer) {
		t.Fatalf("normalize kept wrong entry: %+v", got)
	}
}

func TestRound2Task6TouchAsyncDoesNotBlockOnStalledStat(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	alias := filepath.Join(base, "alias")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, alias); err != nil {
		t.Skip("symlinks unavailable:", err)
	}

	s := &Store{}
	s.Touch(realDir)

	release := make(chan struct{})
	origStat := statPath
	statPath = func(path string) (os.FileInfo, error) {
		if path == realDir {
			<-release
		}
		return origStat(path)
	}
	t.Cleanup(func() {
		statPath = origStat
	})

	done := make(chan bool, 1)
	start := time.Now()
	s.TouchAsync(alias, func(removed bool) {
		done <- removed
	})
	if elapsed := time.Since(start); elapsed > 30*time.Millisecond {
		close(release)
		t.Fatalf("TouchAsync blocked caller for %v", elapsed)
	}
	// Alias is immediately visible at the top before the background probe completes.
	if got := s.List(); len(got) == 0 || got[0].Path != alias {
		close(release)
		t.Fatalf("immediate list = %+v, want alias first", got)
	}
	close(release)
	select {
	case removed := <-done:
		if !removed {
			t.Fatal("expected background probe to deduplicate realDir alias")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TouchAsync background probe timed out")
	}
	if got := s.List(); len(got) != 1 || got[0].Path != alias {
		t.Fatalf("after async dedupe = %+v, want single alias entry", got)
	}
}
