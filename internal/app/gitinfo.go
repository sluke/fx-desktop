package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"fx-desktop/internal/workspace"
)

// GitInfo is the working-tree state of a project, read from git. Changes is
// capped so a huge repository cannot flood the rail.
type GitInfo struct {
	Branch   string
	Changes  []workspace.Change
	Base     string
	RepoRoot string
	totals   *workspace.ChangeTotals
	// Recreated names paths that are deleted in the index and exist again
	// in the work tree. Those paths need a diff against their base entry.
	Recreated   map[string]bool
	Untracked   map[string]bool
	RenamedFrom map[string]string
	// Modified is each changed path's last write time, and LastCommit is when
	// git last recorded a commit. Together they are the reviewed watermark
	// §5 and §12.0 define: a change older than both has already been through a
	// commit or a review, so the rail does not raise it again.
	Modified   map[string]time.Time
	LastCommit time.Time
	// ListTruncated means `git status` hit the read budget: Changes is a
	// prefix of the tree's changes, so a path that is absent from it has not
	// been shown to be clean. CountsTruncated means only the numstat read was
	// cut: every changed path is listed, but some line counts are missing.
	// The two are kept apart because only the first makes absence uncertain
	// (r10 §3). CountsUnknown means line counts could not be read at all and
	// must not be shown as zero.
	ListTruncated   bool
	CountsTruncated bool
	CountsUnknown   bool
}

// incomplete reports whether either read was cut short — what the drawer's
// "list incomplete" caption says.
func (g *GitInfo) incomplete() bool {
	return g != nil && (g.ListTruncated || g.CountsTruncated)
}

// unreviewed reports whether any change is newer than the watermark — the
// later of the last commit and the last time the user opened the drawer. A
// path git status named but whose timestamp could not be read (a deletion,
// an unreadable file) counts as unreviewed: the user has not seen it, and
// guessing "reviewed" would hide a change.
func (g *GitInfo) unreviewed(since time.Time) bool {
	if g == nil || len(g.Changes) == 0 {
		return false
	}
	watermark := g.LastCommit
	if since.After(watermark) {
		watermark = since
	}
	for _, ch := range g.Changes {
		t, ok := g.Modified[ch.Path]
		if !ok || t.After(watermark) {
			return true
		}
	}
	return false
}

// errNoRepo is the workspace's own answer that it is not a git work tree. It
// is not a failure: the panels say "Not a git repository" and stay calm.
var errNoRepo = errors.New("not a git repository")

// gitRepoRoot is the work tree root for dir. Git porcelain paths are always
// relative to this directory, even when the UI opened a subdirectory.
func gitRepoRoot(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := finishGit(ctx, cmd)
	if err != nil {
		return "", err
	}
	line := string(out)
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return filepath.Clean(line), nil
}

// finishGit bounds an inherited stdout pipe. Cancelling the context kills the
// git process, but a grandchild can keep the pipe open; WaitDelay stops that
// from turning into a successful result. A cancelled context is returned as
// ctx.Err() and the bytes are not a result.
func finishGit(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, err
	}
	return out, err
}

// gitLiteralPathspec tells git to match one pathname literally, not as a glob.
func gitLiteralPathspec(path string) string {
	return ":(literal)" + path
}

// gitDiffBase pins the commit object behind HEAD, or the empty tree when
// the repository has no commits yet.
func gitDiffBase(ctx context.Context, root string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	verify := exec.CommandContext(ctx, "git", "rev-parse", "-q", "--verify", "HEAD")
	verify.Dir = root
	if out, err := finishGit(ctx, verify); err == nil {
		if id := strings.TrimSpace(string(out)); id != "" {
			return id, nil
		}
		return "", errors.New("git returned an empty HEAD object id")
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	} else {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || (exitErr.ExitCode() != 1 && exitErr.ExitCode() != 128) {
			return "", err
		}
	}
	cmd := exec.CommandContext(ctx, "git", "hash-object", "-t", "tree", "--stdin")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader("")
	out, err := finishGit(ctx, cmd)
	if err != nil {
		return "", err
	}
	line := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
	if line == "" {
		return "", errors.New("git returned an empty tree id")
	}
	return line, nil
}

// gitDiffBaseAndCommit reads HEAD's commit object id and commit timestamp in
// one git call, falling back to gitDiffBase (empty tree) when HEAD is unborn.
func gitDiffBaseAndCommit(ctx context.Context, root string) (string, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, err
	}
	cmd := exec.CommandContext(ctx, "git", "log", "-1", "--format=%H%n%ct", "HEAD")
	cmd.Dir = root
	if out, err := finishGit(ctx, cmd); err == nil {
		s := strings.TrimSpace(string(out))
		if hash, ts, ok := strings.Cut(s, "\n"); ok {
			hash = strings.TrimSpace(hash)
			if hash != "" {
				var commitTime time.Time
				if secs, err := strconv.ParseInt(strings.TrimSpace(ts), 10, 64); err == nil && secs > 0 {
					commitTime = time.Unix(secs, 0)
				}
				return hash, commitTime, nil
			}
		}
	} else if ctx.Err() != nil {
		return "", time.Time{}, ctx.Err()
	}
	base, err := gitDiffBase(ctx, root)
	if err != nil {
		return "", time.Time{}, err
	}
	return base, time.Time{}, nil
}

// gitInfo runs git status and git diff in dir. The error is errNoRepo when
// dir is not inside a work tree — a fact about the workspace, not a failure —
// and the underlying failure when git exists but the tree could not be read.
func gitInfo(ctx context.Context, dir string) (*GitInfo, error) {
	return gitInfoWithin(ctx, dir, maxGitDiffBytes, maxGitDiffBytes)
}

// gitInfoWithin is gitInfo with the two read budgets named, so a test can cut
// the status list and the line counts independently.
func gitInfoWithin(ctx context.Context, dir string, statusBudget, countsBudget int) (*GitInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	root, rootErr := gitRepoRoot(ctx, dir)
	if rootErr != nil {
		if !inGitTree(dir) {
			return nil, errNoRepo
		}
		return nil, rootErr
	}

	base, lastCommit, err := gitDiffBaseAndCommit(ctx, root)
	if err != nil {
		return nil, err
	}
	info := &GitInfo{Base: base, RepoRoot: root, LastCommit: lastCommit, totals: &workspace.ChangeTotals{}}
	// -z makes git emit each path as bytes instead of C-quoting it, and
	// separates the two paths of a rename with its own NUL. Quoted output
	// would name a file that does not exist (" leading", "quote\"x") and a
	// rename would read as one string with " -> " in the middle.
	var (
		status     gitCommandResult
		numstatRes gitCommandResult
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		status = gitCommandOutput(ctx, root, statusBudget, "status", "--porcelain=v1", "-z", "-b", "--untracked-files=all")
	}()
	go func() {
		defer wg.Done()
		numstatRes = gitCommandOutput(ctx, root, countsBudget, "diff", "--numstat", "-z", base)
	}()
	wg.Wait()
	if status.err != nil {
		if !inGitTree(dir) {
			return nil, errNoRepo
		}
		return nil, status.err
	}
	out := completeNULRecords(status.data, status.truncated)
	adds, dels, numstatRenames, countsCut, countsErr := parseGitNumstatDetailed(numstatRes)
	// The recreated-paths reread below reuses countsCut/countsErr for its own
	// diff, so capture this numstat read's reliability before it is replaced.
	numstatUnreliable := countsCut || countsErr != nil
	info.ListTruncated = status.truncated
	info.CountsTruncated = countsCut
	info.CountsUnknown = countsErr != nil
	info.Modified = map[string]time.Time{}

	type pathStatus struct {
		xy        string
		untracked bool
	}
	states := make(map[string]pathStatus)
	var paths []string
	records := strings.Split(string(out), "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		switch {
		case record == "":
			continue
		case strings.HasPrefix(record, "## "):
			info.Branch = gitBranch(record[3:])
			continue
		case len(record) < 4:
			continue
		}
		xy, path := record[:2], record[3:]
		if isGitRename(xy) {
			// -z puts the new path first and the old path in the next
			// record. The drawer works on the file that exists now.
			i++
			if i >= len(records) || records[i] == "" {
				if status.truncated {
					break
				}
				return nil, errors.New("git status omitted the source of a rename or copy")
			}
			if strings.Contains(xy, "R") {
				if info.RenamedFrom == nil {
					info.RenamedFrom = make(map[string]string)
				}
				info.RenamedFrom[path] = records[i]
			}
		}
		state, found := states[path]
		if !found {
			paths = append(paths, path)
		}
		if xy == "??" {
			state.untracked = true
		} else {
			state.xy = xy
		}
		states[path] = state
	}

	var recreated []string
	for _, path := range paths {
		state := states[path]
		if state.xy == "D " && state.untracked {
			recreated = append(recreated, path)
			if info.Recreated == nil {
				info.Recreated = make(map[string]bool)
			}
			info.Recreated[path] = true
		}
	}
	var recreatedAdds, recreatedDels map[string]int
	if len(recreated) > 0 {
		result, compared := gitRecreatedDiff(ctx, root, base, recreated, countsBudget, "--numstat", "-z")
		recreatedAdds, recreatedDels, countsCut, countsErr = parseGitNumstat(result)
		info.CountsTruncated = info.CountsTruncated || countsCut
		info.CountsUnknown = info.CountsUnknown || countsErr != nil || !compared
	}
	var renameDels map[string]int
	if len(info.RenamedFrom) > 0 {
		statusPaths := make(map[string]bool, len(paths))
		for _, path := range paths {
			statusPaths[path] = true
		}
		var conflict bool
		renameDels, conflict = reconcileRenamedNumstat(info.RenamedFrom, statusPaths, adds, dels, numstatRenames, numstatUnreliable, info.ListTruncated)
		if conflict {
			// Cross-paired or otherwise unattributable deletion counts must
			// not be shown as exact numbers (possibly zero); the drawer
			// already renders CountsUnknown as "counts unavailable".
			info.CountsUnknown = true
		}
	}
	for _, path := range paths {
		if fi, statErr := os.Lstat(filepath.Join(root, path)); statErr == nil {
			info.Modified[path] = fi.ModTime()
		}
		state := states[path]
		change := workspace.Change{Path: path, Kind: gitMark(state.xy), Adds: adds[path], Dels: dels[path] + renameDels[path]}
		switch {
		case info.Recreated[path]:
			change.Kind, change.Adds, change.Dels = "M", recreatedAdds[path], recreatedDels[path]
		case state.xy == "" && state.untracked:
			change.Kind, change.Adds, change.Dels = "A", 0, 0
			if info.Untracked == nil {
				info.Untracked = map[string]bool{}
			}
			info.Untracked[path] = true
		}
		info.Changes = append(info.Changes, change)
		info.totals.Adds += change.Adds
		info.totals.Dels += change.Dels
	}
	return info, nil
}

// isGitRename reports a rename or copy in git's two-letter status. Both put
// an extra path in the -z stream after the one the UI shows.
func isGitRename(xy string) bool {
	return strings.ContainsAny(xy, "RC")
}

// inGitTree reports whether dir is inside a git work tree. A failed read is
// only "not a repository" where there truly is no repository: git's own
// message for that is localised, so the mark it looks for — a .git file or
// directory at dir or above it — is what decides. Anything else (git
// missing, the tree refused) is a real failure, and the panel says so.
func inGitTree(dir string) bool {
	for d := filepath.Clean(dir); ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

// gitLastCommit is when git last recorded a commit, zero when the repository
// has none yet — which reads as "nothing has been reviewed" rather than as
// "everything has".
func gitLastCommit(ctx context.Context, dir, base string) time.Time {
	log := exec.CommandContext(ctx, "git", "log", "-1", "--format=%ct", base)
	log.Dir = dir
	out, err := finishGit(ctx, log)
	if err != nil {
		return time.Time{}
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}
	}
	return time.Unix(secs, 0)
}

// maxReviewDiffLines bounds how much of one file's diff is read into memory.
// The drawer draws fewer still; past this the app stops reading rather than
// holding a megabyte of text it will never show.
const maxReviewDiffLines = workspace.MaxUnifiedDiffLines

// gitFileDiff reads one path's full change as classified lines, returning the
// lines, how many past the cap were not read, and an error.
//
// An untracked file has no diff against HEAD, so it is compared against
// /dev/null: the drawer then shows what would be added instead of an empty
// pane that looks like "nothing changed here".
func gitFileDiff(ctx context.Context, dir, path string) ([]workspace.DiffLine, int, bool, error) {
	return gitFileDiffFrom(ctx, dir, path, changeStamp{})
}

func gitFileDiffFrom(ctx context.Context, dir, path string, target changeStamp) ([]workspace.DiffLine, int, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	root := target.repoRoot
	var err error
	if root == "" {
		root, err = gitRepoRoot(ctx, dir)
		if err != nil {
			return nil, 0, false, err
		}
	}
	base := target.base
	if base == "" {
		base, err = gitDiffBase(ctx, root)
		if err != nil {
			return nil, 0, false, err
		}
	}

	var untracked bool
	if !target.recreated {
		if target.listed {
			untracked = target.untracked
		} else {
			untracked, err = gitIsUntracked(ctx, root, path)
			if err != nil {
				return nil, 0, false, err
			}
		}
	}
	if target.recreated || (untracked && !target.listed) {
		res, compared := gitRecreatedDiff(ctx, root, base, []string{path}, maxGitDiffBytes, "--no-color")
		if res.err != nil || compared {
			return gitDiffLines(res)
		}
		if target.recreated {
			return nil, 0, false, errors.New("git base entry for recreated path is missing")
		}
	}
	var args []string
	if untracked && target.kind != "D" {
		full := filepath.Join(root, path)
		args = []string{"diff", "--no-color", "--no-index", "--", os.DevNull, full}
	} else {
		args = []string{"diff", "--no-color", base, "--", gitLiteralPathspec(path)}
		if target.renamedFrom != "" {
			args = append(args, gitLiteralPathspec(target.renamedFrom))
		}
	}
	return gitDiffLines(gitCommandOutput(ctx, root, maxGitDiffBytes, args...))
}

func gitDiffLines(res gitCommandResult) ([]workspace.DiffLine, int, bool, error) {
	out := res.data
	cmdErr := res.err
	// `git diff` exits 1 when it found differences, and `--no-index` does too.
	if cmdErr != nil {
		var exitErr *exec.ExitError
		if errors.As(cmdErr, &exitErr) && exitErr.ExitCode() == 1 {
			if len(out) == 0 {
				return nil, 0, false, nil
			}
		} else {
			return nil, 0, false, cmdErr
		}
	}
	if res.truncated {
		lines, _ := workspace.ClassifyUnifiedDiff(string(out))
		return lines, 0, true, nil
	}
	lines, omitted := workspace.ClassifyUnifiedDiff(string(out))
	return lines, omitted, false, nil
}

// gitIsUntracked reports whether a path exists outside the current index.
// A staged deletion can leave such a path even if it exists in the base.
func gitIsUntracked(ctx context.Context, dir, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cmd := gitReadCommand(ctx, dir, "ls-files", "--error-unmatch", "--", gitLiteralPathspec(path))
	res := gitReadOutput(ctx, cmd, 64<<10)
	if res.err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var exitErr *exec.ExitError
	if !errors.As(res.err, &exitErr) || exitErr.ExitCode() != 1 {
		return false, res.err
	}
	if _, statErr := os.Lstat(filepath.Join(dir, path)); statErr != nil {
		return false, nil
	}
	return true, nil
}

// gitBranch reads the branch from the "## main...origin/main" header.
func gitBranch(head string) string {
	for _, prefix := range []string{"No commits yet on ", "Initial commit on "} {
		head = strings.TrimPrefix(head, prefix)
	}

	if i := strings.Index(head, "..."); i >= 0 {
		head = head[:i]
	}
	if i := strings.IndexAny(head, " ["); i >= 0 {
		head = head[:i]
	}
	return strings.TrimSpace(head)
}

// gitMark reduces a porcelain XY pair to one explorer mark.
func gitMark(xy string) string {
	switch {
	case strings.Contains(xy, "D"):
		return "D"
	case strings.Contains(xy, "R"):
		return "R"
	case strings.Contains(xy, "A"), strings.Contains(xy, "?"):
		return "A"
	default:
		return "M"
	}
}

// parseGitNumstat maps Git's NUL-terminated numstat records to paths.
func parseGitNumstat(res gitCommandResult) (map[string]int, map[string]int, bool, error) {
	adds, dels, _, cut, err := parseGitNumstatDetailed(res)
	return adds, dels, cut, err
}

// parseGitNumstatDetailed is parseGitNumstat plus the rename pairings the
// diff itself reported: merged maps a rename record's target path to its
// source path. A rename git's diff recognized arrives as one record naming
// both paths, with its counts already attributed to the target; a rename it
// did not recognize arrives as an independent add of the new path and an
// independent deletion of the old one, with no entry in merged.
func parseGitNumstatDetailed(res gitCommandResult) (adds, dels map[string]int, merged map[string]string, cut bool, err error) {
	adds = map[string]int{}
	dels = map[string]int{}
	merged = map[string]string{}
	if res.err != nil && !res.truncated {
		var exitErr *exec.ExitError
		if !errors.As(res.err, &exitErr) || exitErr.ExitCode() != 1 || len(res.data) == 0 {
			return adds, dels, merged, false, res.err
		}
	}
	out := completeNULRecords(res.data, res.truncated)
	records := strings.Split(string(out), "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if record == "" {
			continue
		}
		first := strings.IndexByte(record, '\t')
		if first < 0 {
			continue
		}
		second := strings.IndexByte(record[first+1:], '\t')
		if second < 0 {
			continue
		}
		second += first + 1
		path := record[second+1:]
		addN := plusOrZero(record[:first])
		delN := plusOrZero(record[first+1 : second])
		if path == "" {
			if i+2 >= len(records) {
				break
			}
			source := records[i+1]
			path = records[i+2]
			i += 2
			if path != "" && source != "" {
				merged[path] = source
			}
		}
		if path == "" {
			continue
		}
		adds[path] += addN
		dels[path] += delN
	}
	return adds, dels, merged, res.truncated, nil
}

// reconcileRenamedNumstat returns, per status rename target, the deletion
// count of its source that the base-to-worktree numstat reported as a
// stand-alone deletion instead of folding into a rename record, plus
// whether any rename's counts could not be attributed exactly (conflict),
// in which case the caller marks the counts unknown rather than showing a
// possibly-wrong number as fact.
//
// Status and diff judge rename similarity independently: a staged rename
// whose content was then rewritten wholesale is a rename to status but an
// add-plus-delete pair to diff, so the deletion of the old path would
// otherwise vanish from the row and the totals. Only a source with its own
// stand-alone deletion record, claimed by exactly one rename and having no
// status entry of its own, is merged. The reverse index over diff pairings
// keeps this linear in the number of renames, and each numstat record is
// consumed at most once: a record already folded into a diff pairing is
// never merged again, and a stand-alone record is merged only by its single
// claiming target.
//
// Two situations are conflicts rather than merges. When diff paired a
// target with a different source than status claims (cross-pairing, e.g.
// a→c and b→d in status but b→c plus stand-alone records in diff), the
// counts already attributed to the target compare against the wrong source
// and the claimed source's stand-alone deletion has no exact home. And when
// the status list itself was truncated, an unseen source cannot be proved
// absent — it may be a rebuilt file whose own row lies past the cut — so a
// would-be merge is withheld and flagged. A truncated or failed numstat
// read likewise withholds every merge, but that incompleteness is already
// reported through CountsTruncated/CountsUnknown, so it is not a conflict.
func reconcileRenamedNumstat(renamedFrom map[string]string, statusPaths map[string]bool, adds, dels map[string]int, merged map[string]string, unreliable, statusTruncated bool) (extra map[string]int, conflict bool) {
	if unreliable || len(renamedFrom) == 0 {
		return nil, false
	}
	extra = map[string]int{}
	claims := make(map[string]int, len(renamedFrom))
	for target, source := range renamedFrom {
		if source != "" && source != target {
			claims[source]++
		}
	}
	// Reverse index: diff source -> diff target, built once so the
	// "already paired elsewhere" check is a key lookup, not a scan.
	mergedBySource := make(map[string]string, len(merged))
	mergedDupSource := map[string]bool{}
	for target, source := range merged {
		if prev, dup := mergedBySource[source]; dup && prev != target {
			mergedDupSource[source] = true
			continue
		}
		mergedBySource[source] = target
	}
	for target, source := range renamedFrom {
		if source == "" || source == target {
			continue
		}
		if diffSource, paired := merged[target]; paired {
			if diffSource != source {
				conflict = true
			}
			continue
		}
		if mergedDupSource[source] {
			conflict = true
			continue
		}
		if _, pairedElsewhere := mergedBySource[source]; pairedElsewhere {
			conflict = true
			continue
		}
		if claims[source] != 1 {
			if claims[source] > 1 && dels[source] > 0 {
				conflict = true
			}
			continue
		}
		if statusPaths[source] {
			continue
		}
		d, ok := dels[source]
		if !ok || d == 0 || adds[source] != 0 {
			continue
		}
		if statusTruncated {
			conflict = true
			continue
		}
		extra[target] = d
	}
	return extra, conflict
}

// completeNULRecords drops a trailing partial record when the read stopped
// mid-token. A cut NUL stream must not be parsed as a finished path.
func completeNULRecords(data []byte, truncated bool) []byte {
	if !truncated || len(data) == 0 || data[len(data)-1] == 0 {
		return data
	}
	for i := len(data) - 1; i >= 0; i-- {
		if data[i] == 0 {
			return data[:i+1]
		}
	}
	return nil
}

func plusOrZero(s string) int {
	if s == "-" {
		return 0
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
