//go:build unix

package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"fx-desktop/internal/app/chrome"
)

func TestFilesRefreshAfterDirectoryBecomesFIFO(t *testing.T) {
	const child = "FX_DESKTOP_TEST_FILES_FIFO_ROOT"
	root := os.Getenv(child)
	if root == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFilesRefreshAfterDirectoryBecomesFIFO$")
		cmd.Env = append(os.Environ(), child+"="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("refresh with a replaced directory: %v\n%s", err, out)
		}
		return
	}
	path := filepath.Join(root, "folder")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator()
	s := &ProjectWindow{coord: c, project: root, shell: chrome.DefaultShell()}
	c.sessionFiles(s)
	c.toggleFileDir(s, "folder")
	s.workspace.waitFileReads()
	if err := os.Rename(path, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	c.reloadFiles(s, true)
	s.workspace.waitFileReads()
	s.workspace.mu.Lock()
	problem := s.workspace.files.problems[path]
	s.workspace.mu.Unlock()
	if problem == "" {
		t.Fatal("the refreshed scan did not report the folder replacement")
	}
	c.toggleFileDir(s, "moved")
	s.workspace.waitFileReads()
	if d := c.sessionFiles(s); d.Loading || !hasRow(d.Rows, "moved") || !d.ByModified {
		t.Fatalf("subsequent reads and sorting should remain usable: %+v", d)
	}
}

func TestFilesModifiedMetadataUsesLinkTimestampAndHandlesVanish(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(target, older, older); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		t.Fatal(err)
	}
	readModified := entryModified(dir)
	for _, entry := range entries {
		want, err := os.Lstat(filepath.Join(root, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if got := readModified(entry); !got.Equal(want.ModTime()) {
			t.Errorf("%s: time=%v, want %v", entry.Name(), got, want.ModTime())
		}
	}
	sorted, _, err := readFileEntries(context.Background(), root, true)
	if err != nil || len(sorted) != 2 || sorted[0].name != "link" || !sorted[0].dir {
		t.Fatalf("modified order with link: %v, %v", sorted, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "link" && !readModified(entry).IsZero() {
			t.Fatal("removed entry kept a modification time")
		}
	}
}
