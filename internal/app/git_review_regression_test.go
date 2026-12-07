package app

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fx-desktop/internal/app/chrome"
)

func initReviewRepo(t *testing.T, path, text string) string {
	t.Helper()
	isolateWithGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, path), text)
	runGit(t, dir, "add", "--", gitLiteralPathspec(path))
	runGit(t, dir, "commit", "-qm", "base")
	return dir
}

func TestReviewRecreatedStagedDeletion(t *testing.T) {
	path := "sub/:(literal) a[1]\t.txt"
	dir := initReviewRepo(t, path, "old content\n")
	runGit(t, dir, "rm", "--", gitLiteralPathspec(path))
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, text, mark string
		adds, dels       int
	}{
		{"deleted", "", "D", 0, 1},
		{"recreated", "replacement\n", "M", 1, 1},
		{"recreated unchanged", "old content\n", "M", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.text != "" {
				writeFile(t, filepath.Join(dir, path), tc.text)
			}
			c := NewCoordinator()
			s := &ProjectWindow{coord: c, project: filepath.Join(dir, "sub"), shell: chrome.DefaultShell()}
			s.refreshGit()
			c.toggleReview(s)
			waitFor(t, "selected diff", func() bool { return !c.sessionReview(s).Busy })
			d := c.sessionReview(s)
			want := chrome.Change{Path: path, Kind: tc.mark, Adds: tc.adds, Dels: tc.dels}
			if len(d.Changes) != 1 || d.Changes[0] != want || d.Selected != path || d.CountsUnknown || d.ListTruncated {
				t.Fatalf("review = %+v, want one change %+v", d, want)
			}
			if hasDiffLine(d.Diff, chrome.DiffAdd, "replacement") != (tc.adds > 0) || hasDiffLine(d.Diff, chrome.DiffDel, "old content") != (tc.dels > 0) {
				t.Fatalf("unexpected diff: %+v", d.Diff)
			}
		})
	}
	// A review must leave the actual index untouched.
	res := gitCommandOutput(ctx, dir, maxGitDiffBytes, "diff", "--cached", "--name-status", "-z")
	if res.err != nil || string(res.data) != "D\x00"+path+"\x00" {
		t.Fatalf("staged deletion changed: %q %v", res.data, res.err)
	}
}

func TestGitStatusTruncationExcludesIncompleteRename(t *testing.T) {
	dir := initReviewRepo(t, "old.txt", "old content\n")
	writeFile(t, filepath.Join(dir, "a.txt"), "new file\n")
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "mv", "old.txt", "new.txt")
	ctx := context.Background()
	status := gitCommandOutput(ctx, dir, maxGitDiffBytes, "status", "--porcelain=v1", "-z", "-b", "--untracked-files=all")
	entry := "R  new.txt\x00old.txt\x00"
	start := strings.Index(string(status.data), entry)
	if status.err != nil || start < 0 {
		t.Fatalf("missing rename in porcelain: %q %v", status.data, status.err)
	}
	writeFile(t, filepath.Join(dir, "z.txt"), "after rename\n")
	for _, n := range []int{3, len("R  new.txt\x00"), len(entry) - 1, len(entry)} {
		info, err := gitInfoWithin(ctx, dir, start+n, maxGitDiffBytes)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ListTruncated || info.CountsTruncated || len(info.Changes) == 0 || info.Changes[0].Path != "a.txt" {
			t.Fatalf("at %d bytes: %+v", n, info)
		}
		if n < len(entry) {
			if len(info.Changes) != 1 || len(info.RenamedFrom) != 0 {
				t.Fatalf("at %d bytes, incomplete rename published: %+v", n, info)
			}
		} else if len(info.Changes) != 2 || info.RenamedFrom["new.txt"] != "old.txt" {
			t.Fatalf("complete rename was lost: %+v", info)
		}
	}
}

func FuzzGitNumstatCompleteRecords(f *testing.F) {
	f.Add("0", "old.txt", "new.txt", uint16(5), uint16(3))
	f.Add(" leading\tpath", "old\nname", "new \"name\"", uint16(0), uint16(1))
	f.Add("same", "same", "same", uint16(65535), uint16(65535))
	f.Fuzz(func(t *testing.T, plain, source, target string, added, deleted uint16) {
		for _, path := range []string{plain, source, target} {
			if len(path) == 0 || len(path) > 48 || strings.IndexByte(path, 0) >= 0 {
				return
			}
		}
		first := "1\t2\t" + plain + "\x00"
		rename := fmt.Sprintf("%d\t%d\t\x00%s\x00%s\x00", added, deleted, source, target)
		stream := []byte(first + rename)
		for cut := range len(stream) + 1 {
			truncated := cut < len(stream)
			adds, dels, gotCut, err := parseGitNumstat(gitCommandResult{data: stream[:cut], truncated: truncated})
			wantAdds, wantDels := map[string]int{}, map[string]int{}
			if cut >= len(first) {
				wantAdds[plain], wantDels[plain] = 1, 2
			}
			if !truncated {
				wantAdds[target] += int(added)
				wantDels[target] += int(deleted)
			}
			if err != nil || gotCut != truncated || !maps.Equal(adds, wantAdds) || !maps.Equal(dels, wantDels) {
				t.Fatalf("cut %d/%d: adds=%v dels=%v truncated=%t err=%v; want adds=%v dels=%v truncated=%t",
					cut, len(stream), adds, dels, gotCut, err, wantAdds, wantDels, truncated)
			}
		}
	})
}

func TestReviewRenamedSourceRecreatedAsUntracked(t *testing.T) {
	const shared = "one unchanged line\nanother unchanged line\n"
	dir := initReviewRepo(t, "old.txt", shared+"old\n")
	runGit(t, dir, "mv", "old.txt", "new.txt")
	writeFile(t, filepath.Join(dir, "new.txt"), shared+"updated\n")
	writeFile(t, filepath.Join(dir, "old.txt"), "brand new\n")
	ctx := context.Background()
	info, err := gitInfo(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	wantRename := chrome.Change{Path: "new.txt", Kind: "R", Adds: 1, Dels: 1}
	wantUntracked := chrome.Change{Path: "old.txt", Kind: "A"}
	if len(info.Changes) != 2 || info.Changes[0] != wantRename || info.Changes[1] != wantUntracked {
		t.Fatalf("unexpected rename and untracked counts: %+v", info.Changes)
	}
	lines, _, _, err := gitFileDiffFrom(ctx, dir, "old.txt", stampFor(info, "old.txt"))
	if err != nil || !hasDiffLine(lines, chrome.DiffAdd, "brand new") || hasDiffLine(lines, chrome.DiffDel, "old") {
		t.Fatalf("wanted a new file at the old name, diff=%+v error=%v", lines, err)
	}
}

func TestReviewRefreshFollowsGitBase(t *testing.T) {
	dir := initReviewRepo(t, "a.txt", "first base\n")
	path := filepath.Join(dir, "a.txt")
	writeFile(t, path, "second base\n")
	runGit(t, dir, "commit", "-qam", "different base")
	runGit(t, dir, "branch", "different-base")
	runGit(t, dir, "reset", "-q", "--mixed", "HEAD^")
	writeFile(t, path, "worktree\n")

	c := NewCoordinator()
	s := &ProjectWindow{coord: c, project: dir, shell: chrome.DefaultShell()}
	s.refreshGit()
	c.toggleReview(s)
	waitFor(t, "initial diff", func() bool { return !c.sessionReview(s).Busy })
	if d := c.sessionReview(s); !hasDiffLine(d.Diff, chrome.DiffDel, "first base") {
		t.Fatalf("first diff: %+v", d)
	}
	before, _ := s.workspace.gitSnapshot()
	gen := reviewGen(s)
	runGit(t, dir, "reset", "-q", "--mixed", "different-base")
	s.refreshGit()
	after, _ := s.workspace.gitSnapshot()
	if before.Changes[0] != after.Changes[0] || !before.Modified["a.txt"].Equal(after.Modified["a.txt"]) {
		t.Fatal("fixture changed the path stamp as well as HEAD")
	}
	if reviewGen(s) == gen {
		t.Fatal("same counts and mtime hid a different diff base")
	}
	waitFor(t, "updated diff", func() bool { return !c.sessionReview(s).Busy })
	if d := c.sessionReview(s); !hasDiffLine(d.Diff, chrome.DiffDel, "second base") {
		t.Fatalf("second diff: %+v", d)
	}
	gen = reviewGen(s)
	s.refreshGit()
	if reviewGen(s) != gen {
		t.Fatal("quiet automatic refresh reloaded the diff")
	}

	// An explicit refresh must also reload when the best-effort path stamp
	// happens to stay the same.
	writeFile(t, path, "new work\n")
	mtime := after.Modified["a.txt"]
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	s.readGit(context.Background(), s.workspace.beginGitRead(), true)
	waitFor(t, "explicitly refreshed diff", func() bool { return !c.sessionReview(s).Busy })
	if d := c.sessionReview(s); !hasDiffLine(d.Diff, chrome.DiffAdd, "new work") {
		t.Fatalf("explicit refresh left the old diff: %+v", d)
	}
}
