package read

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"fx-desktop/internal/workspace"
)

// errNotMention is a path that is not a file to attach: missing, a directory,
// or not a mention at all. Resolve leaves those tokens as prose.
var errNotMention = errors.New("not a project file mention")

// openContained reads token only when the opened inode stays inside project.
// os.OpenRoot enforces kernel-level/component-wise containment without TOCTOU
// or lexical collapsing of symlink/../escape paths. On Unix openReadFlags
// includes O_NONBLOCK so static FIFOs fail immediately instead of blocking.
func openContained(project, token string, limit int) (data []byte, tooBig bool, err error) {
	if _, ok := workspace.ResolvePath(project, token); !ok {
		return nil, false, errNotMention
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	return openContainedInRoot(root, project, token, limit)
}

func openContainedInRoot(root *os.Root, project, token string, limit int) (data []byte, tooBig bool, err error) {
	// Pass the uncleaned relative path to os.Root so "a/../secret.txt" walks
	// component-by-component instead of lexically collapsing a symlinked "a".
	rel := filepath.FromSlash(token)

	file, err := root.OpenFile(rel, openReadFlags, 0)
	if err == nil {
		return readLimited(file, limit)
	}
	if errors.Is(err, fs.ErrNotExist) {
		if hasSymlinkComponent(root, rel) {
			return nil, false, &Refusal{fmt.Sprintf("@%s could not be read inside this project", token)}
		}
		return nil, false, errNotMention
	}
	if isNotDirErr(err) {
		return nil, false, errNotMention
	}
	if isRootEscapeErr(err) {
		// os.Root rejects absolute symlinks even when their target stays inside
		// the project. If the path has no ".." components, resolve lazily and
		// re-open the resulting relative path through root.
		if !hasDotDotSegment(rel) {
			if targetRel, ok, external := resolveInternalAbsoluteLink(project, rel); ok {
				f2, err2 := root.OpenFile(targetRel, openReadFlags, 0)
				if err2 == nil {
					return readLimited(f2, limit)
				}
				if isNotDirErr(err2) {
					return nil, false, errNotMention
				}
				if errors.Is(err2, fs.ErrNotExist) {
					return nil, false, &Refusal{fmt.Sprintf("@%s could not be read inside this project", token)}
				}
				return nil, false, err2
			} else if external {
				return nil, false, &Refusal{fmt.Sprintf("@%s is outside this project", token)}
			}
		}
		return nil, false, &Refusal{fmt.Sprintf("@%s is outside this project", token)}
	}
	return nil, false, err
}

func hasDotDotSegment(rel string) bool {
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == ".." {
			return true
		}
	}
	return false
}

func hasSymlinkComponent(root *os.Root, rel string) bool {
	parts := strings.Split(rel, string(filepath.Separator))
	prefix := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if prefix == "" {
			prefix = part
		} else {
			prefix = filepath.Join(prefix, part)
		}
		info, err := root.Lstat(prefix)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func isRootEscapeErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "escapes from parent")
}

func resolveInternalAbsoluteLink(project, rel string) (targetRel string, ok bool, external bool) {
	absProject, err := filepath.Abs(project)
	if err != nil {
		return "", false, false
	}
	realRoot, err := filepath.EvalSymlinks(absProject)
	if err != nil {
		return "", false, false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(realRoot, rel))
	if err != nil {
		return "", false, false
	}
	computed, err := filepath.Rel(realRoot, resolved)
	if err != nil || !filepath.IsLocal(computed) || filepath.Clean(computed) == "." {
		return "", false, true
	}
	return computed, true, false
}

func readLimited(file *os.File, limit int) (data []byte, tooBig bool, err error) {
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, errNotMention
	}
	if info.Size() > int64(limit) {
		return nil, true, nil
	}
	wantCap := limit + 1
	if sz := int(info.Size()); sz >= 0 && sz+1 < wantCap {
		wantCap = sz + 1
	}
	buf := make([]byte, 0, wantCap)
	r := io.LimitReader(file, int64(limit)+1)
	for {
		if len(buf) == cap(buf) {
			if len(buf) > limit {
				return nil, true, nil
			}
			grown := make([]byte, len(buf), min(cap(buf)*2+64, limit+1))
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, false, err
		}
	}
	if len(buf) > limit {
		return nil, true, nil
	}
	return buf, false, nil
}
