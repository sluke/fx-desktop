package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A staged deletion removes the path from the real index, so ordinary git
// diff won't see the replacement in the work tree. Seed a temporary index
// with just the matching base entries so Git can compare modes, symlinks,
// and contents using the same diff machinery as for tracked files.
func gitRecreatedDiff(ctx context.Context, root, base string, paths []string, budget int, diffArgs ...string) (gitCommandResult, bool) {
	var entries strings.Builder
	found := 0
	// Keep the command line bounded even for directories with many changes.
	for batch := range slices.Chunk(paths, 16) {
		res := gitCommandOutput(ctx, root, maxGitDiffBytes, append([]string{"--literal-pathspecs", "ls-tree", "-z", base, "--"}, batch...)...)
		if res.err != nil {
			return res, false
		}
		if res.truncated {
			return gitCommandResult{err: errors.New("git base entries exceeded the read budget")}, false
		}
		for entry := range strings.SplitSeq(string(res.data), "\x00") {
			_, path, ok := strings.Cut(entry, "\t")
			if ok && slices.Contains(batch, path) {
				entries.WriteString(entry)
				entries.WriteByte(0)
				found++
			}
		}
	}
	if found == 0 {
		return gitCommandResult{}, false
	}
	if found != len(paths) {
		return gitCommandResult{err: errors.New("git base entries for recreated paths are incomplete")}, false
	}
	work, err := os.MkdirTemp("", "fx-review-index-*")
	if err != nil {
		return gitCommandResult{err: err}, false
	}
	defer os.RemoveAll(work)
	index := "GIT_INDEX_FILE=" + filepath.Join(work, "index")
	seed := gitReadCommand(ctx, root, "-c", "core.splitIndex=false", "-c", "core.fsmonitor=false", "update-index", "-z", "--index-info")
	seed.Env = append(seed.Env, index)
	seed.Stdin = strings.NewReader(entries.String())
	if _, err := finishGit(ctx, seed); err != nil {
		return gitCommandResult{err: err}, false
	}
	cmd := gitReadCommand(ctx, root, append([]string{"diff", "--no-ext-diff", "--no-renames"}, diffArgs...)...)
	cmd.Env = append(cmd.Env, index)
	return gitReadOutput(ctx, cmd, budget), true
}
