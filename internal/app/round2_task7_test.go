package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestRound2Task7DetailsRunsConcurrently(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test")
	}
	dir := t.TempDir()
	fx := filepath.Join(dir, "fx-barrier")
	// Each subcommand signals arrival and waits for all 3 to be running
	// simultaneously; serial execution would deadlock until timeout.
	script := `#!/bin/sh
cmd="$1"
touch "$PWD/ready-$cmd"
i=0
while [ ! -f "$PWD/ready-status" ] || [ ! -f "$PWD/ready-permissions" ] || [ ! -f "$PWD/ready-usage" ]; do
  i=$((i + 1))
  if [ "$i" -ge 100 ]; then
    echo "barrier timeout" >&2
    exit 1
  fi
  /bin/sleep 0.02
done
case "$cmd" in
status) printf '{"model":"m1","workspace":"%s"}' "$PWD" ;;
permissions) printf '{"mode":"auto","rules":[]}' ;;
usage) printf '{"period":"today","source":"local"}' ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(fx, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Coordinator{fxPath: fx}
	loop := &manualLoop{}
	s := &ProjectWindow{coord: c, project: dir, loop: loop.dispatch}
	s.shell.Tools.Open = true
	s.shell.Tools.Period = "today"

	c.readManagement(s, "details", nil)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		loop.drain()
		if !s.shell.Tools.Busy && len(s.shell.Tools.Details) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(s.shell.Tools.Details) == 0 {
		t.Fatalf("details did not populate: busy=%v output=%q", s.shell.Tools.Busy, s.shell.Tools.Output)
	}
	for _, sec := range s.shell.Tools.Details {
		if sec.Title == "Could not read" {
			t.Fatalf("details had failure (barrier did not pass concurrently): %+v", sec)
		}
	}
}

func TestRound2Task7GitInfoCachesRepoRoot(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.txt")
	runGit("commit", "-q", "-m", "init")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := gitInfo(context.Background(), dir)
	if err != nil {
		t.Fatalf("gitInfo: %v", err)
	}
	if info.RepoRoot == "" {
		t.Fatal("GitInfo.RepoRoot was not cached")
	}
	stamp := stampFor(info, "a.txt")
	if stamp.repoRoot != info.RepoRoot {
		t.Fatalf("stamp.repoRoot = %q, want %q", stamp.repoRoot, info.RepoRoot)
	}
	// Pass a non-git dir to prove gitFileDiffFrom uses cached stamp.repoRoot
	// instead of spawning git rev-parse against dir.
	nonGit := t.TempDir()
	lines, _, _, err := gitFileDiffFrom(context.Background(), nonGit, "a.txt", stamp)
	if err != nil || len(lines) == 0 {
		t.Fatalf("gitFileDiffFrom with cached repoRoot failed: lines=%d err=%v", len(lines), err)
	}
}
