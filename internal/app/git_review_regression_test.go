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

// A staged rename whose content is then rewritten wholesale is a rename to
// git status but an add-plus-delete pair to the base diff, whose similarity
// judgement differs. The row and the totals must still carry the source's
// deletions, sourced from old.
func TestGitRenameRewrittenWholesaleCountsSourceDeletions(t *testing.T) {
	dir := initReviewRepo(t, "old", "one\ntwo\nthree\n")
	runGit(t, dir, "mv", "old", "new")
	writeFile(t, filepath.Join(dir, "new"), "x\ny\n")
	info, err := gitInfo(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Changes) != 1 || info.Changes[0].Path != "new" || info.Changes[0].Kind != "R" ||
		info.Changes[0].Adds != 2 || info.Changes[0].Dels != 3 || info.totals.Adds != 2 || info.totals.Dels != 3 ||
		info.RenamedFrom["new"] != "old" || info.CountsUnknown {
		t.Fatalf("wholesale-rewritten rename = %+v totals=%+v from=%v unknown=%v",
			info.Changes, info.totals, info.RenamedFrom, info.CountsUnknown)
	}
	// The detail diff is read against the base object for both paths.
	lines, _, _, err := gitFileDiffFrom(context.Background(), dir, "new", stampFor(info, "new"))
	if err != nil || !hasDiffLine(lines, chrome.DiffAdd, "y") || !hasDiffLine(lines, chrome.DiffDel, "three") {
		t.Fatalf("rename detail diff = %+v err=%v", lines, err)
	}
}

func TestGitRenamePureMoveAndPartialRewriteCounts(t *testing.T) {
	t.Run("pure move", func(t *testing.T) {
		dir := initReviewRepo(t, "old.txt", "one\ntwo\nthree\n")
		runGit(t, dir, "mv", "old.txt", "new.txt")
		info, err := gitInfo(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Changes) != 1 || info.Changes[0].Kind != "R" || info.Changes[0].Adds != 0 || info.Changes[0].Dels != 0 ||
			info.RenamedFrom["new.txt"] != "old.txt" {
			t.Fatalf("pure move = %+v from=%v", info.Changes, info.RenamedFrom)
		}
	})
	t.Run("partial rewrite still detected", func(t *testing.T) {
		body := strings.Repeat("line\n", 20)
		dir := initReviewRepo(t, "old.txt", body)
		runGit(t, dir, "mv", "old.txt", "new.txt")
		writeFile(t, filepath.Join(dir, "new.txt"), strings.Replace(body, "line\n", "changed\n", 1))
		info, err := gitInfo(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Changes) != 1 || info.Changes[0].Adds != 1 || info.Changes[0].Dels != 1 || info.totals.Dels != 1 {
			t.Fatalf("partial rewrite = %+v totals=%+v", info.Changes, info.totals)
		}
	})
}

// When the old name is rebuilt as its own file, the source deletions belong
// to that path's own story and must not also be charged to the rename.
func TestGitRenameSourceRebuiltDoesNotDoubleCount(t *testing.T) {
	dir := initReviewRepo(t, "old", "one\ntwo\nthree\n")
	runGit(t, dir, "mv", "old", "new")
	writeFile(t, filepath.Join(dir, "new"), "x\ny\n")
	writeFile(t, filepath.Join(dir, "old"), "brand new\n")
	info, err := gitInfo(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var renamed, rebuilt *chrome.Change
	for i := range info.Changes {
		switch info.Changes[i].Path {
		case "new":
			renamed = &info.Changes[i]
		case "old":
			rebuilt = &info.Changes[i]
		}
	}
	if renamed == nil || renamed.Kind != "R" || renamed.Adds != 2 || renamed.Dels != 0 ||
		rebuilt == nil || rebuilt.Kind != "A" || info.totals.Dels != 0 {
		t.Fatalf("rebuilt source double-counted: %+v totals=%+v", info.Changes, info.totals)
	}
}

func TestGitRenameWithTabInPathRewrittenWholesale(t *testing.T) {
	oldPath := "old\tname.txt"
	newPath := "new\tname.txt"
	dir := initReviewRepo(t, oldPath, "one\ntwo\nthree\n")
	runGit(t, dir, "mv", "--", oldPath, newPath)
	writeFile(t, filepath.Join(dir, newPath), "x\ny\n")
	info, err := gitInfo(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Changes) != 1 || info.Changes[0].Path != newPath || info.Changes[0].Adds != 2 || info.Changes[0].Dels != 3 ||
		info.RenamedFrom[newPath] != oldPath || info.totals.Dels != 3 {
		t.Fatalf("tab-path rename = %+v from=%v totals=%+v", info.Changes, info.RenamedFrom, info.totals)
	}
}

// A truncated numstat read cannot be trusted to attribute the source
// deletion: the records up to the cut are complete, yet the merge is
// withheld and the incomplete counts are reported as such.
func TestGitRenameCountsTruncatedDoesNotMerge(t *testing.T) {
	dir := initReviewRepo(t, "old", "one\ntwo\nthree\n")
	writeFile(t, filepath.Join(dir, "zz.txt"), "zz base\n")
	runGit(t, dir, "add", "zz.txt")
	runGit(t, dir, "commit", "-qm", "zz")
	writeFile(t, filepath.Join(dir, "zz.txt"), "zz changed\n")
	runGit(t, dir, "mv", "old", "new")
	writeFile(t, filepath.Join(dir, "new"), "x\ny\n")
	ctx := context.Background()
	raw := gitCommandOutput(ctx, dir, maxGitDiffBytes, "diff", "--numstat", "-z", mustBase(t, dir))
	end := strings.Index(string(raw.data), "old\x00")
	if raw.err != nil || end < 0 {
		t.Fatalf("raw numstat = %q err=%v", raw.data, raw.err)
	}
	info, err := gitInfoWithin(ctx, dir, maxGitDiffBytes, end+len("old\x00"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.CountsTruncated {
		t.Fatalf("expected truncated counts: %+v", info.Changes)
	}
	for _, ch := range info.Changes {
		if ch.Path == "new" && ch.Dels != 0 {
			t.Fatalf("truncated numstat merged source deletions: %+v", info.Changes)
		}
	}
}

func mustBase(t *testing.T, dir string) string {
	t.Helper()
	base, err := gitDiffBase(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func TestReconcileRenamedNumstatGuards(t *testing.T) {
	adds := map[string]int{"new": 2}
	dels := map[string]int{"old": 3}
	from := map[string]string{"new": "old"}
	paths := map[string]bool{"new": true}
	merge := func(from map[string]string, paths map[string]bool, adds, dels map[string]int, merged map[string]string, unreliable, statusTruncated bool) (map[string]int, bool) {
		return reconcileRenamedNumstat(from, paths, adds, dels, merged, unreliable, statusTruncated)
	}
	if got, conflict := merge(from, paths, adds, dels, nil, false, false); got["new"] != 3 || conflict {
		t.Fatalf("stand-alone deletion not merged: %v conflict=%v", got, conflict)
	}
	if got, conflict := merge(from, paths, adds, dels, map[string]string{"new": "old"}, false, false); len(got) != 0 || conflict {
		t.Fatalf("already-paired rename merged twice: %v conflict=%v", got, conflict)
	}
	if got, conflict := merge(from, map[string]bool{"new": true, "old": true}, adds, dels, nil, false, false); len(got) != 0 || conflict {
		t.Fatalf("rebuilt source merged: %v conflict=%v", got, conflict)
	}
	if got, conflict := merge(from, paths, adds, dels, nil, true, false); len(got) != 0 || conflict {
		t.Fatalf("truncated numstat merged: %v conflict=%v", got, conflict)
	}
	if got, _ := merge(map[string]string{"new": "old", "other": "old"}, paths, adds, dels, nil, false, false); len(got) != 0 {
		t.Fatalf("multiply-claimed source merged: %v", got)
	}
	if got, conflict := merge(from, paths, map[string]int{"new": 2, "old": 1}, dels, nil, false, false); len(got) != 0 || conflict {
		t.Fatalf("modified source merged: %v conflict=%v", got, conflict)
	}
	// Cross-pairing: diff paired the target with a different source than
	// status claims; the stand-alone deletion has no exact home.
	if got, conflict := merge(from, paths, adds, dels, map[string]string{"new": "other"}, false, false); len(got) != 0 || !conflict {
		t.Fatalf("cross-pairing not flagged: %v conflict=%v", got, conflict)
	}
	// The claimed source was paired by diff into a different target.
	if got, conflict := merge(from, paths, adds, dels, map[string]string{"elsewhere": "old"}, false, false); len(got) != 0 || !conflict {
		t.Fatalf("source paired elsewhere not flagged: %v conflict=%v", got, conflict)
	}
	// A truncated status list cannot prove the unseen source absent.
	if got, conflict := merge(from, paths, adds, dels, nil, false, true); len(got) != 0 || !conflict {
		t.Fatalf("truncated-status merge not withheld/flagged: %v conflict=%v", got, conflict)
	}
	// ...but truncation alone, with the source visibly rebuilt, is exact.
	if got, conflict := merge(from, map[string]bool{"new": true, "old": true}, adds, dels, nil, false, true); len(got) != 0 || conflict {
		t.Fatalf("visible rebuilt source flagged under truncation: %v conflict=%v", got, conflict)
	}
	// Three-path rotation with diff pairing rotated the other way.
	rot := map[string]string{"b": "a", "c\tname": "b", "a": "c\tname"}
	rotMerged := map[string]string{"b": "c\tname", "c\tname": "a", "a": "b"}
	if got, conflict := merge(rot, map[string]bool{"a": true, "b": true, "c\tname": true}, nil, nil, rotMerged, false, false); len(got) != 0 || !conflict {
		t.Fatalf("rotated cross-pairing not flagged: %v conflict=%v", got, conflict)
	}
}

// Status pairs a→c and b→d, but the base diff pairs b→c and reports a's
// deletion and d's addition stand-alone. The counts cannot be attributed
// exactly to the status rows, so they must be marked unknown (the drawer
// shows "counts unavailable") instead of silently losing a's deletions —
// while the rows, their rename sources, and their detail diffs stay intact.
func TestGitCrossPairedRenamesMarkCountsUnknown(t *testing.T) {
	dir := initReviewRepo(t, "a", "a1\na2\na3\n")
	writeFile(t, filepath.Join(dir, "b"), "b1\nb2\n")
	runGit(t, dir, "add", "b")
	runGit(t, dir, "commit", "-qm", "add b")
	runGit(t, dir, "mv", "a", "c")
	runGit(t, dir, "mv", "b", "d")
	writeFile(t, filepath.Join(dir, "c"), "b1\nb2\n")
	writeFile(t, filepath.Join(dir, "d"), "d1\n")
	ctx := context.Background()
	info, err := gitInfo(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Changes) != 2 || info.Changes[0].Path != "c" || info.Changes[1].Path != "d" ||
		info.RenamedFrom["c"] != "a" || info.RenamedFrom["d"] != "b" {
		t.Fatalf("cross-paired rows/sources changed: %+v from=%v", info.Changes, info.RenamedFrom)
	}
	if !info.CountsUnknown || info.CountsTruncated || info.ListTruncated {
		t.Fatalf("cross-pairing not degraded: unknown=%v countsCut=%v listCut=%v rows=%+v totals=%+v",
			info.CountsUnknown, info.CountsTruncated, info.ListTruncated, info.Changes, info.totals)
	}
	lines, _, _, err := gitFileDiffFrom(ctx, dir, "c", stampFor(info, "c"))
	if err != nil || !hasDiffLine(lines, chrome.DiffDel, "a3") || !hasDiffLine(lines, chrome.DiffAdd, "b1") {
		t.Fatalf("c detail = %+v err=%v", lines, err)
	}
	lines, _, _, err = gitFileDiffFrom(ctx, dir, "d", stampFor(info, "d"))
	if err != nil || !hasDiffLine(lines, chrome.DiffDel, "b2") || !hasDiffLine(lines, chrome.DiffAdd, "d1") {
		t.Fatalf("d detail = %+v err=%v", lines, err)
	}
}

// A status list truncated before a rebuilt source's row cannot prove the
// source absent, so the visible rename row must not gain the source's
// deletions. Every cut at or before that row degrades the counts; the full
// read keeps the exact rebuilt-source accounting.
func TestGitRenameStatusTruncatedWithholdsSourceDeletions(t *testing.T) {
	dir := initReviewRepo(t, "old", "a\nb\nc\n")
	runGit(t, dir, "mv", "old", "new")
	writeFile(t, filepath.Join(dir, "new"), "x\ny\n")
	writeFile(t, filepath.Join(dir, "old"), "new file\n")
	ctx := context.Background()
	raw := gitCommandOutput(ctx, dir, maxGitDiffBytes, "status", "--porcelain=v1", "-z", "-b", "--untracked-files=all")
	pairEnd := strings.Index(string(raw.data), "new\x00old\x00")
	untracked := strings.Index(string(raw.data), "?? old\x00")
	if raw.err != nil || pairEnd < 0 || untracked < 0 {
		t.Fatalf("fixture status = %q err=%v", raw.data, raw.err)
	}
	pairEnd += len("new\x00old\x00")

	full, err := gitInfo(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Changes) != 2 || full.CountsUnknown || full.ListTruncated {
		t.Fatalf("full read = %+v unknown=%v listCut=%v", full.Changes, full.CountsUnknown, full.ListTruncated)
	}
	for _, tc := range []struct {
		name   string
		budget int
	}{
		{"just after rename pair", pairEnd},
		{"mid untracked record", untracked + 3},
		{"at untracked record start", untracked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := gitInfoWithin(ctx, dir, tc.budget, maxGitDiffBytes)
			if err != nil {
				t.Fatal(err)
			}
			if !info.ListTruncated || info.CountsTruncated || len(info.Changes) != 1 ||
				info.Changes[0].Path != "new" || info.Changes[0].Adds != 2 || info.Changes[0].Dels != 0 {
				t.Fatalf("cut read = %+v listCut=%v countsCut=%v", info.Changes, info.ListTruncated, info.CountsTruncated)
			}
			if !info.CountsUnknown {
				t.Fatalf("ambiguous attribution at cut not degraded: %+v totals=%+v", info.Changes, info.totals)
			}
			if info.RenamedFrom["new"] != "old" {
				t.Fatalf("rename source lost at cut: %v", info.RenamedFrom)
			}
		})
	}
}
