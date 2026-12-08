package read

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRound2Task4ResolveRefusesUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permission bits check requires non-root unix")
	}
	project := t.TempDir()
	secret := filepath.Join(project, "locked.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0o600) })

	_, err := Resolve(context.Background(), project, "check @locked.txt")
	var refused *Refusal
	if !errors.As(err, &refused) {
		t.Fatalf("Resolve on unreadable file returned err=%v, want *Refusal", err)
	}
}

func TestRound2Task4ResolveRefusesSymlinkDotDotEscape(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "repo")
	outside := filepath.Join(root, "outside")
	outsideSub := filepath.Join(outside, "sub")
	for _, d := range []string{project, outsideSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "secret.txt"), []byte("inside decoy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSub, filepath.Join(project, "a")); err != nil {
		t.Fatal(err)
	}

	_, err := Resolve(context.Background(), project, "read @a/../secret.txt")
	var refused *Refusal
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("Resolve(@a/../secret.txt) err = %v, want outside *Refusal", err)
	}
}

func TestRound2Task4ResolveAllowsInternalAbsoluteSymlinkWithRelativeProject(t *testing.T) {
	root := t.TempDir()
	realFile := filepath.Join(root, "real.txt")
	if err := os.WriteFile(realFile, []byte("hello inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, filepath.Join(root, "abs_link.txt")); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	mentions, err := Resolve(context.Background(), ".", "read @abs_link.txt")
	if err != nil || len(mentions) != 1 || mentions[0].Text != "hello inside" {
		t.Fatalf("Resolve with relative project + internal absolute symlink = %+v, %v", mentions, err)
	}
}

func TestRound2Task4ListFilesDeduplicatesConflictPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture is unix-only")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate git ls-files -z emitting 3 stages for a conflicted path.
	script := "#!/bin/sh\nprintf 'conflict.go\\0conflict.go\\0conflict.go\\0dir/other.go\\0'\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	files, err := ListFiles(context.Background(), dir)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("len(files) = %d (%+v), want 2 deduplicated files", len(files), files)
	}
	if files[0].Path != "conflict.go" || files[0].Name != "conflict.go" || files[0].Dir != "" {
		t.Fatalf("files[0] = %+v", files[0])
	}
	if files[1].Path != "dir/other.go" || files[1].Name != "other.go" || files[1].Dir != "dir" {
		t.Fatalf("files[1] = %+v", files[1])
	}
}
