// Package fxprofile lists agent profiles fx can see. It reads profile.json
// and a short prompt preview. It does not write profiles or pass --profile
// to ask or acp; that flag is only for an interactive fx.
package fxprofile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"fx-desktop/internal/safedir"
)

const (
	// maxProfileBytes is fx's limit for profile.json.
	maxProfileBytes = 64 << 10
	// maxPromptFileBytes is fx's limit for prompt.md. A larger file is a
	// profile fx refuses, not a profile with a long preview.
	maxPromptFileBytes = 256 << 10
	// maxPromptPreviewBytes is what the panel shows. The reader never asks
	// for more than this: a 16 MiB prompt must not be loaded to show 4 KiB.
	maxPromptPreviewBytes = 4 << 10
	// profileDirBatch is how many directory entries one read asks for. A
	// 10,000-entry directory must not be allocated or sorted as one slice,
	// and a cancellation between batches must stop the walk (P5).
	profileDirBatch = 64
)

var (
	// maxProfileEntries bounds one agents-directory enumeration. A larger
	// folder is reported as partial, never presented as the whole set.
	maxProfileEntries = 10000
)

// scanStopped explains why a walk ended early. It is a Problem as well as a
// Partial flag, so a caller can say what was actually skipped (P5).
func scanStopped(dir string, err error) string {
	if err != nil {
		return dir + ": scan stopped: " + err.Error()
	}
	return dir + ": scan stopped at the entry budget"
}

// Profile is one readable agent profile.
type Profile struct {
	Name, Source, Path, Description, Permission, Model, Effort, PromptMode string
	Tools                                                                  []string
	Ignored                                                                bool
	RepoPermissionIgnored                                                  bool
	Problem, PromptPreview                                                 string
}

// ScanResult is one scan. Problems names roots that could not be enumerated;
// Partial is true when a deadline or cancellation stopped the walk. A caller
// must show these instead of presenting an empty list as "no profiles" (P4).
type ScanResult struct {
	Profiles []Profile
	Problems []string
	Partial  bool
}

// Scan is ScanContext without cancellation, for callers that only need the
// list.
func Scan(stateRoot, workspace string) []Profile {
	return ScanContext(context.Background(), stateRoot, workspace).Profiles
}

// ScanContext returns built-in profiles, then profiles under the fx state root
// and the workspace. A folder named main is listed as ignored because fx
// ignores it. The same name can appear from more than one source.
func ScanContext(ctx context.Context, stateRoot, workspace string) ScanResult {
	if ctx == nil {
		ctx = context.Background()
	}
	result := ScanResult{Profiles: []Profile{
		{Name: "main", Source: "built-in", Description: "fx itself, with every tool"},
		{Name: "agent", Source: "built-in", Description: "A copy of the agent that starts it"},
	}}
	// Cancellation is observed before any work and between the two roots:
	// a pre-cancelled scan has established only the built-ins (P5).
	if err := ctx.Err(); err != nil {
		result.Partial = true
		result.Problems = append(result.Problems, "profile scan stopped: "+err.Error())
		return result
	}
	if stateRoot != "" {
		profiles, problems, partial := readAgents(ctx, filepath.Join(stateRoot, "agents"), "user", nil, "", "")
		result.Profiles = append(result.Profiles, profiles...)
		result.Problems = append(result.Problems, problems...)
		result.Partial = result.Partial || partial
	}
	if err := ctx.Err(); err != nil {
		result.Partial = true
		result.Problems = append(result.Problems, "profile scan stopped before the workspace: "+err.Error())
		return result
	}
	if workspace != "" {
		root, err := os.OpenRoot(workspace)
		if err != nil {
			result.Problems = append(result.Problems, "workspace: "+err.Error())
		} else {
			defer root.Close()
			profiles, problems, partial := readAgents(ctx, filepath.Join(workspace, ".fx", "agents"), "workspace", root, workspace, filepath.Join(".fx", "agents"))
			result.Profiles = append(result.Profiles, profiles...)
			result.Problems = append(result.Problems, problems...)
			result.Partial = result.Partial || partial
		}
	}
	return result
}

// readAgents lists one agents directory. root is nil for the user's own
// profiles, which may link anywhere; a workspace scan opens the directory and
// every profile file through os.Root so symlinks cannot escape the repository
// and no per-file EvalSymlinks syscall walk is needed on the fast path.
func readAgents(ctx context.Context, dir, source string, root *os.Root, workspacePath, agentsRel string) ([]Profile, []string, bool) {
	var out []Profile
	var problems []string
	// Every return goes through finish (C6): the rows already collected are
	// sorted and the partial flag is normalized on cancellation, entry-budget
	// and read-error paths too. Sorting never resumes a cancelled walk.
	finish := func(partial bool) ([]Profile, []string, bool) {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, problems, partial
	}
	if err := ctx.Err(); err != nil {
		problems = append(problems, scanStopped(dir, err))
		return finish(true)
	}
	var (
		f          *os.File
		agentsBase = agentsRel
		err        error
	)
	if root == nil {
		// A static FIFO (or a link to one) must fail before a blocking Open.
		// safedir checks the path, the open flags and the opened descriptor (S6).
		f, err = safedir.Open(dir)
	} else {
		var problem string
		f, agentsBase, problem, err = openWorkspaceDir(root, workspacePath, agentsRel)
		if problem != "" {
			problems = append(problems, problem)
			return finish(ctx.Err() != nil)
		}
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if ctx.Err() != nil {
				problems = append(problems, scanStopped(dir, ctx.Err()))
				return finish(true)
			}
			return finish(false)
		}
		problems = append(problems, fmt.Sprintf("%s: %v", dir, err))
		return finish(ctx.Err() != nil)
	}
	defer f.Close()
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			problems = append(problems, scanStopped(dir, err))
			return finish(true)
		}
		entries, readErr := f.ReadDir(profileDirBatch)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				problems = append(problems, scanStopped(dir, err))
				return finish(true)
			}
			if total >= maxProfileEntries {
				problems = append(problems, scanStopped(dir, nil))
				return finish(true)
			}
			total++
			name := entry.Name()
			profRel := ""
			if root == nil {
				if !entryIsDir(dir, entry) {
					continue
				}
			} else {
				var ok bool
				var problem string
				profRel, ok, problem = checkWorkspaceProfileDir(root, workspacePath, agentsBase, entry)
				if problem != "" {
					profile := Profile{Name: name, Source: source, Path: filepath.Join(dir, name), Problem: problem}
					if name == "main" {
						profile.Ignored = true
					}
					out = append(out, profile)
					continue
				}
				if !ok {
					continue
				}
			}
			profile := Profile{Name: name, Source: source, Path: filepath.Join(dir, name)}
			if !validName(name) {
				profile.Problem = "profile name is not one fx will load"
			}
			if name == "main" {
				profile.Ignored = true
				profile.Problem = "fx ignores a main folder"
			}
			readProfileRoot(&profile, root, workspacePath, profRel)
			out = append(out, profile)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", dir, readErr))
			return finish(true)
		}
	}
	if err := ctx.Err(); err != nil {
		problems = append(problems, scanStopped(dir, err))
		return finish(true)
	}
	return finish(false)
}

func openWorkspaceDir(root *os.Root, workspacePath, rel string) (f *os.File, baseRel, problem string, err error) {
	f, err = root.OpenFile(rel, openDirFlags, 0)
	if err == nil {
		info, statErr := f.Stat()
		if statErr != nil || !info.IsDir() {
			f.Close()
			if statErr != nil {
				return nil, "", "", statErr
			}
			return nil, "", "", safedir.ErrNotDirectory
		}
		return f, rel, "", nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		if hasSymlinkComponent(root, rel) {
			return nil, "", "a workspace profile must stay inside the repository", nil
		}
		return nil, "", "", err
	}
	if isRootEscapeErr(err) {
		if targetRel, ok := resolveInternalAbsolute(workspacePath, rel); ok {
			f2, err2 := root.OpenFile(targetRel, openDirFlags, 0)
			if err2 != nil {
				return nil, "", "", err2
			}
			info, statErr := f2.Stat()
			if statErr != nil || !info.IsDir() {
				f2.Close()
				if statErr != nil {
					return nil, "", "", statErr
				}
				return nil, "", "", safedir.ErrNotDirectory
			}
			return f2, targetRel, "", nil
		}
		return nil, "", "a workspace profile must stay inside the repository", nil
	}
	if isNotDirErr(err) {
		return nil, "", "", safedir.ErrNotDirectory
	}
	return nil, "", "", err
}

func checkWorkspaceProfileDir(root *os.Root, workspacePath, agentsBase string, entry os.DirEntry) (profRel string, isDir bool, problem string) {
	profRel = filepath.Join(agentsBase, entry.Name())
	if entry.IsDir() {
		return profRel, true, ""
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return "", false, ""
	}
	info, err := root.Stat(profRel)
	if err == nil {
		return profRel, info.IsDir(), ""
	}
	if isRootEscapeErr(err) {
		if targetRel, ok := resolveInternalAbsolute(workspacePath, profRel); ok {
			info2, err2 := root.Stat(targetRel)
			if err2 == nil {
				return targetRel, info2.IsDir(), ""
			}
		}
		return "", false, "a workspace profile must stay inside the repository"
	}
	return "", false, "a workspace profile must stay inside the repository"
}

// entryIsDir follows a directory symlink for user profiles.
func entryIsDir(dir string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, entry.Name()))
	return err == nil && info.IsDir()
}

func readProfile(profile *Profile, repoRoot string) {
	if repoRoot == "" {
		readProfileRoot(profile, nil, "", "")
		return
	}
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		if profile.Problem == "" {
			profile.Problem = "a workspace profile must stay inside the repository"
		}
		return
	}
	defer root.Close()
	rel, err := filepath.Rel(repoRoot, profile.Path)
	if err != nil || !filepath.IsLocal(rel) {
		if profile.Problem == "" {
			profile.Problem = "a workspace profile must stay inside the repository"
		}
		return
	}
	readProfileRoot(profile, root, repoRoot, rel)
}

func readProfileRoot(profile *Profile, root *os.Root, workspacePath, profRel string) {
	workspace := root != nil
	var data []byte
	var found, tooLarge bool
	var problem string
	if workspace {
		data, found, tooLarge, problem = readBoundedRoot(root, workspacePath, filepath.Join(profRel, "profile.json"), maxProfileBytes, 0)
	} else {
		data, found, tooLarge, problem = readBoundedLocal(filepath.Join(profile.Path, "profile.json"), maxProfileBytes, 0)
	}
	switch {
	case problem != "":
		if profile.Problem == "" {
			profile.Problem = problem
		}
		return
	case !found:
		if profile.Problem == "" {
			profile.Problem = "profile.json is missing"
		}
		return
	case tooLarge:
		profile.Problem = "profile.json is larger than fx accepts"
		return
	}
	var doc struct {
		Description    string   `json:"description"`
		Tools          []string `json:"tools"`
		PermissionMode string   `json:"permission_mode"`
		Model          string   `json:"model"`
		Effort         string   `json:"effort"`
		Prompt         string   `json:"prompt"`
	}
	if json.Unmarshal(data, &doc) != nil {
		profile.Problem = "profile.json is not readable"
		return
	}
	profile.Description = strings.TrimSpace(doc.Description)
	profile.Tools = doc.Tools
	profile.Model = strings.TrimSpace(doc.Model)
	profile.Effort = strings.TrimSpace(doc.Effort)
	profile.PromptMode = strings.TrimSpace(doc.Prompt)
	if profile.Description == "" && profile.Problem == "" {
		profile.Problem = "a profile without a description does not load"
	}
	if doc.PermissionMode != "" {
		if workspace {
			profile.RepoPermissionIgnored = true
		} else if doc.PermissionMode == "ask" || doc.PermissionMode == "auto" || doc.PermissionMode == "full-access" {
			profile.Permission = doc.PermissionMode
		} else if profile.Problem == "" {
			profile.Problem = "permission mode is not one fx accepts"
		}
	}

	var preview []byte
	var previewCut bool
	if workspace {
		preview, found, previewCut, problem = readBoundedRoot(root, workspacePath, filepath.Join(profRel, "prompt.md"), maxPromptPreviewBytes, maxPromptFileBytes)
	} else {
		preview, found, previewCut, problem = readBoundedLocal(filepath.Join(profile.Path, "prompt.md"), maxPromptPreviewBytes, maxPromptFileBytes)
	}
	if problem != "" {
		profile.Problem = problem
		return
	}
	if !found {
		return
	}
	if previewCut {
		preview = validPrefix(preview)
	}
	profile.PromptPreview = strings.TrimSpace(string(preview))
}

// readBounded reads at most limit+1 bytes, so the caller can tell "larger
// than the limit" from "exactly the limit". It never blocks on a FIFO and
// verifies the opened descriptor is a regular file.
func readBounded(path string, limit int64, workspace bool, repoRoot string) (data []byte, found bool, tooLarge bool, problem string) {
	if !workspace {
		return readBoundedLocal(path, limit, 0)
	}
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, true, false, "a workspace profile must stay inside the repository"
	}
	defer root.Close()
	rel, err := filepath.Rel(repoRoot, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, true, false, "a workspace profile must stay inside the repository"
	}
	return readBoundedRoot(root, repoRoot, rel, limit, 0)
}

func readBoundedRoot(root *os.Root, workspacePath, rel string, limit, maxFileSize int64) (data []byte, found bool, tooLarge bool, problem string) {
	name := filepath.Base(rel)
	f, err := root.OpenFile(rel, openReadFlags, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if hasSymlinkComponent(root, rel) {
				return nil, true, false, "a workspace profile must stay inside the repository"
			}
			return nil, false, false, ""
		}
		if isRootEscapeErr(err) {
			if targetRel, ok := resolveInternalAbsolute(workspacePath, rel); ok {
				f, err = root.OpenFile(targetRel, openReadFlags, 0)
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						return nil, true, false, "a workspace profile must stay inside the repository"
					}
					return nil, true, false, "could not read " + name
				}
			} else {
				return nil, true, false, "a workspace profile must stay inside the repository"
			}
		} else {
			return nil, true, false, "could not read " + name
		}
	}
	return readOpenedRegular(f, name, limit, maxFileSize)
}

func readBoundedLocal(path string, limit, maxFileSize int64) (data []byte, found bool, tooLarge bool, problem string) {
	name := filepath.Base(path)
	f, err := os.OpenFile(path, openReadFlags, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, false, ""
		}
		return nil, true, false, "could not read " + name
	}
	return readOpenedRegular(f, name, limit, maxFileSize)
}

func readOpenedRegular(f *os.File, name string, limit, maxFileSize int64) (data []byte, found bool, tooLarge bool, problem string) {
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, true, false, name + " must be a regular file"
	}
	if maxFileSize > 0 && opened.Size() > maxFileSize {
		return nil, true, false, name + " is larger than fx accepts"
	}
	wantCap := int(limit) + 1
	if sz := int(opened.Size()); sz >= 0 && sz+1 < wantCap {
		wantCap = sz + 1
	}
	buf := make([]byte, 0, wantCap)
	r := io.LimitReader(f, limit+1)
	for {
		if len(buf) == cap(buf) {
			if int64(len(buf)) > limit {
				break
			}
			grown := make([]byte, len(buf), min(cap(buf)*2+64, int(limit)+1))
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, true, false, "could not read " + name
		}
	}
	if int64(len(buf)) > limit {
		return buf[:limit], true, true, ""
	}
	return buf, true, false, ""
}

func isRootEscapeErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "escapes from parent")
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

func resolveInternalAbsolute(workspacePath, rel string) (string, bool) {
	absRoot, err := filepath.Abs(workspacePath)
	if err != nil {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(realRoot, rel))
	if err != nil {
		return "", false
	}
	computed, err := filepath.Rel(realRoot, resolved)
	if err != nil || !filepath.IsLocal(computed) || filepath.Clean(computed) == "." {
		return "", false
	}
	return computed, true
}

// validPrefix trims an incomplete trailing UTF-8 sequence left when the byte
// preview budget splits a multi-byte rune. It inspects at most 4 trailing bytes
// in O(1) time and leaves earlier invalid bytes untouched (P4).
func validPrefix(p []byte) []byte {
	n := len(p)
	if n == 0 {
		return p
	}
	start := n - 1
	for start > 0 && n-start < utf8.UTFMax && (p[start]&0xc0) == 0x80 {
		start--
	}
	r, size := utf8.DecodeRune(p[start:])
	if r == utf8.RuneError && size == 1 && !utf8.FullRune(p[start:]) {
		return p[:start]
	}
	return p
}

func validName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if unicode.IsLower(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}
