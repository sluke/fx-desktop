package projects

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fx-desktop/internal/testutil"
)

func createAlias(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func waitDone(t *testing.T, ch <-chan bool) bool {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TouchAsync callback")
		return false
	}
}

func TestTouchAsyncAliasAtCapacityPreservesOldestDistinctProject(t *testing.T) {
	testutil.IsolateHome(t)
	root := t.TempDir()
	store := &Store{}

	dirs := make([]string, maxRecent)
	for i := range maxRecent {
		dir := filepath.Join(root, fmt.Sprintf("proj-%02d", i))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs[i] = dir
		store.Touch(dir)
	}

	// dirs[0] is the oldest entry; dirs[1] is the second-oldest and gets reopened via alias.
	alias := filepath.Join(root, "alias-of-01")
	createAlias(t, dirs[1], alias)

	done := make(chan bool, 1)
	store.TouchAsync(alias, func(changed bool) {
		_ = store.Save()
		done <- changed
	})
	if changed := waitDone(t, done); !changed {
		t.Fatal("expected TouchAsync to report visible change when alias replaces existing entry and restores overflow")
	}

	got := store.List()
	if len(got) != maxRecent {
		t.Fatalf("recent count = %d, want %d (oldest distinct project dropped)", len(got), maxRecent)
	}
	if got[0].Path != alias {
		t.Fatalf("newest entry = %q, want %q", got[0].Path, alias)
	}
	if got[len(got)-1].Path != dirs[0] {
		t.Fatalf("oldest entry = %q, want %q", got[len(got)-1].Path, dirs[0])
	}
	for _, e := range got {
		if e.Path == dirs[1] {
			t.Fatalf("stale spelling %q still present alongside alias %q", dirs[1], alias)
		}
	}

	// Save followed by Load must preserve the final reconciled order.
	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	reloadedPaths := make([]string, len(reloaded.List()))
	for i, e := range reloaded.List() {
		reloadedPaths[i] = e.Path
	}
	gotPaths := make([]string, len(got))
	for i, e := range got {
		gotPaths[i] = e.Path
	}
	if !slices.Equal(reloadedPaths, gotPaths) {
		t.Fatalf("reloaded paths = %v, want %v", reloadedPaths, gotPaths)
	}
}

func TestTouchAsyncOverlappingAliasProbesNewestWins(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		name := "real_then_alias"
		if reverse {
			name = "alias_then_real"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			realDir := filepath.Join(root, "real")
			if err := os.Mkdir(realDir, 0o755); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(root, "alias")
			createAlias(t, realDir, alias)

			first, second := realDir, alias
			if reverse {
				first, second = alias, realDir
			}

			firstStarted := make(chan struct{})
			releaseFirst := make(chan struct{})
			var blockOnce sync.Once
			origStat := statPath
			statPath = func(path string) (os.FileInfo, error) {
				if path == first {
					blockOnce.Do(func() {
						close(firstStarted)
						<-releaseFirst
					})
				}
				return origStat(path)
			}
			t.Cleanup(func() { statPath = origStat })

			store := &Store{}
			done1 := make(chan bool, 1)
			done2 := make(chan bool, 1)
			store.TouchAsync(first, func(changed bool) { done1 <- changed })
			<-firstStarted
			store.TouchAsync(second, func(changed bool) { done2 <- changed })
			close(releaseFirst)

			waitDone(t, done1)
			waitDone(t, done2)

			got := store.List()
			if len(got) != 1 {
				t.Fatalf("overlapping alias opens left %d entries: %+v", len(got), got)
			}
			if got[0].Path != second {
				t.Fatalf("winner = %q, want newest spelling %q", got[0].Path, second)
			}
		})
	}
}

func TestTouchAsyncClearRaceNeverResurrectsStaleEntries(t *testing.T) {
	t.Run("clear_alone", func(t *testing.T) {
		root := t.TempDir()
		realDir := filepath.Join(root, "real")
		if err := os.Mkdir(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		origStat := statPath
		statPath = func(path string) (os.FileInfo, error) {
			once.Do(func() {
				close(started)
				<-release
			})
			return origStat(path)
		}
		t.Cleanup(func() { statPath = origStat })

		store := &Store{}
		done := make(chan bool, 1)
		store.TouchAsync(realDir, func(changed bool) { done <- changed })
		<-started

		store.Clear()
		close(release)

		if changed := waitDone(t, done); changed {
			t.Fatal("stale pre-Clear TouchAsync reported changed=true")
		}
		if got := store.List(); len(got) != 0 {
			t.Fatalf("Clear raced with probe and left entries: %+v", got)
		}
	})

	t.Run("clear_then_new_touch", func(t *testing.T) {
		root := t.TempDir()
		oldDir := filepath.Join(root, "old")
		newDir := filepath.Join(root, "new")
		for _, d := range []string{oldDir, newDir} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		origStat := statPath
		statPath = func(path string) (os.FileInfo, error) {
			if path == oldDir {
				once.Do(func() {
					close(started)
					<-release
				})
			}
			return origStat(path)
		}
		t.Cleanup(func() { statPath = origStat })

		store := &Store{}
		doneOld := make(chan bool, 1)
		doneNew := make(chan bool, 1)
		store.TouchAsync(oldDir, func(changed bool) { doneOld <- changed })
		<-started

		store.Clear()
		store.TouchAsync(newDir, func(changed bool) { doneNew <- changed })
		close(release)

		waitDone(t, doneOld)
		waitDone(t, doneNew)

		got := store.List()
		if len(got) != 1 || got[0].Path != newDir {
			t.Fatalf("after Clear + new TouchAsync got %+v, want only %q", got, newDir)
		}
	})
}

func TestTouchAsyncDistinctAndMissingDirectories(t *testing.T) {
	root := t.TempDir()
	d1 := filepath.Join(root, "one")
	d2 := filepath.Join(root, "two")
	for _, d := range []string{d1, d2} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(root, "does-not-exist")

	store := &Store{}
	dones := make([]chan bool, 4)
	for i := range dones {
		dones[i] = make(chan bool, 1)
	}
	store.TouchAsync(d1, func(c bool) { dones[0] <- c })
	store.TouchAsync(missing, func(c bool) { dones[1] <- c })
	store.TouchAsync(d2, func(c bool) { dones[2] <- c })
	store.TouchAsync(missing+string(os.PathSeparator), func(c bool) { dones[3] <- c })

	for _, ch := range dones {
		waitDone(t, ch)
	}

	got := store.List()
	want := []string{missing, d2, d1}
	gotPaths := make([]string, len(got))
	for i, e := range got {
		gotPaths[i] = e.Path
	}
	if !slices.Equal(gotPaths, want) {
		t.Fatalf("paths = %v, want %v", gotPaths, want)
	}
}

func TestTouchAsyncStalledVolumeSkipsDuplicateStatsAndRecovers(t *testing.T) {
	root := t.TempDir()
	stuckDir := filepath.Join(root, "stuck-mount")
	normalDir := filepath.Join(root, "normal")
	normalAlias := filepath.Join(root, "normal-alias")
	for _, d := range []string{stuckDir, normalDir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	createAlias(t, normalDir, normalAlias)

	unblock := make(chan struct{})
	var stuckCalls atomic.Int32
	origStat := statPath
	statPath = func(path string) (os.FileInfo, error) {
		if path == stuckDir {
			if stuckCalls.Add(1) == 1 {
				<-unblock
			}
		}
		return origStat(path)
	}
	t.Cleanup(func() { statPath = origStat })

	store := &Store{}
	done1 := make(chan bool, 1)
	start := time.Now()
	store.TouchAsync(stuckDir, func(c bool) { done1 <- c })
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("TouchAsync blocked caller for %v", elapsed)
	}
	// First callback still finishes once identityBudget expires (Save is not wedged).
	waitDone(t, done1)

	// While stuckDir is still stalled, additional TouchAsync calls must not pile up statPath calls.
	done2 := make(chan bool, 1)
	done3 := make(chan bool, 1)
	store.TouchAsync(normalDir, func(c bool) { done2 <- c })
	store.TouchAsync(normalAlias, func(c bool) { done3 <- c })
	waitDone(t, done2)
	waitDone(t, done3)

	if calls := stuckCalls.Load(); calls != 1 {
		t.Fatalf("stalled volume was re-probed %d times while stuck, want 1", calls)
	}

	// Unblock the stalled stat and verify recovery: subsequent TouchAsync reconciles aliases again.
	close(unblock)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		stalled := store.stalled
		store.mu.Unlock()
		if !stalled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	done4 := make(chan bool, 1)
	store.TouchAsync(normalDir, func(c bool) { done4 <- c })
	waitDone(t, done4)

	got := store.List()
	var normalCount int
	for _, e := range got {
		if e.Path == normalDir || e.Path == normalAlias {
			normalCount++
		}
	}
	if normalCount != 1 {
		t.Fatalf("after recovery, alias reconciliation left %d entries for normalDir: %+v", normalCount, got)
	}
}
