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
