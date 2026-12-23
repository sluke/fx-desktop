// Package read performs the workspace's file I/O: reading the files a message
// names and listing the project for the @ picker. It is separate from the
// workspace package's data model so the UI can depend on the model without
// depending on a process runner (§3.1).
package read

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"fx-desktop/internal/cmdlimit"
	"fx-desktop/internal/workspace"
)

// maxListFilesBytes bounds git ls-files output so pathological repositories
// cannot exhaust memory.
const maxListFilesBytes = 32 << 20

// Refusal is a message that cannot be sent as written, with the reason a
// person can act on: a file over the limit fx accepts, or one that is not
// text. It is an error rather than a string so a refused message and a
// cancelled read cannot be confused (§B3).
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// Resolve reads every file a message names with @path. A token that names
// nothing is left as the text it is: the picker only writes paths that exist,
// so one that does not is prose rather than a mistake to report. A token that
// names something fx could not be given is a *Refusal — the message is held
// with the reason, instead of arriving as a mention that carries nothing.
//
// A cancelled or expired ctx returns ctx.Err(), never a successful empty
// result: the caller must not send the message without the content it named.
// It performs file I/O, so callers run it off the UI thread; the context is
// checked before and after every file, but a blocking filesystem call cannot
// be interrupted, only abandoned.
func Resolve(ctx context.Context, project, text string) ([]workspace.Mention, error) {
	if project == "" {
		return nil, nil
	}
	tokens := workspace.MentionPaths(text)
	if len(tokens) == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var root *os.Root
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	var mentions []workspace.Mention
	total := 0
	for _, token := range tokens {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, ok := workspace.ResolvePath(project, token)
		if !ok {
			continue
		}
		if root == nil {
			var err error
			root, err = os.OpenRoot(project)
			if err != nil {
				return nil, &Refusal{fmt.Sprintf("@%s could not be read: %v", token, err)}
			}
		}
		data, tooBig, err := openContainedInRoot(root, project, token, workspace.MaxMentionBytes)
		if tooBig {
			return nil, &Refusal{fmt.Sprintf("@%s is larger than the %s fx reads from one file",
				token, workspace.HumanSize(workspace.MaxMentionBytes))}
		}
		if err != nil {
			if errors.Is(err, errNotMention) {
				continue
			}
			var refused *Refusal
			if errors.As(err, &refused) {
				return nil, err
			}
			return nil, &Refusal{fmt.Sprintf("@%s could not be read: %v", token, err)}
		}
		if !utf8.Valid(data) {
			return nil, &Refusal{fmt.Sprintf("@%s is not a text file, so it cannot go in a message", token)}
		}
		total += len(data)
		if total > workspace.MaxMentionTotalBytes {
			return nil, &Refusal{fmt.Sprintf("these files are more than the %s fx reads in one message",
				workspace.HumanSize(workspace.MaxMentionTotalBytes))}
		}
		mentions = append(mentions, workspace.Mention{Path: token, Abs: path, Text: string(data)})
	}
	// A cancellation that arrives after the last read must not turn into a
	// successful submission: the caller would send a message whose content it
	// is no longer allowed to use.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return mentions, nil
}

// ListFiles lists the files the @ picker offers: what git tracks, plus what it
// does not ignore. git already leaves out .git and the build output, so the
// picker offers the project rather than everything on disk.
func ListFiles(ctx context.Context, dir string) ([]workspace.File, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list := exec.CommandContext(ctx, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	list.Dir = dir
	// A child that exits while a grandchild still holds stdout used to make
	// Wait return success after the helper was killed, and the partial listing
	// was published. WaitDelay bounds that inherited pipe. A cancelled context
	// is never a successful file list, even when some bytes were already read.
	list.WaitDelay = 100 * time.Millisecond
	out, err := cmdlimit.Output(list, maxListFilesBytes, 0)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	// Convert stdout into a single backing string so every File.Path slices it
	// instead of making one heap string allocation per tracked file.
	rawText := string(out)
	count := strings.Count(rawText, "\x00")
	files := make([]workspace.File, 0, count)
	seen := make(map[string]struct{}, count)
	for len(rawText) > 0 {
		var path string
		if idx := strings.IndexByte(rawText, 0); idx >= 0 {
			path, rawText = rawText[:idx], rawText[idx+1:]
		} else {
			path, rawText = rawText, ""
		}
		if len(path) == 0 {
			continue
		}
		if _, dup := seen[path]; dup {
			continue
		}
		seen[path] = struct{}{}
		labelPath := workspace.MentionLabel(path)
		lowerPath := strings.ToLower(labelPath)
		var name, dir, lowerName string
		if slash := strings.LastIndexByte(labelPath, '/'); slash >= 0 {
			dir = labelPath[:slash]
			name = labelPath[slash+1:]
		} else {
			name = labelPath
		}
		if slash := strings.LastIndexByte(lowerPath, '/'); slash >= 0 {
			lowerName = lowerPath[slash+1:]
		} else {
			lowerName = lowerPath
		}
		files = append(files, workspace.File{
			Path:      path,
			Name:      name,
			Dir:       dir,
			LowerName: lowerName,
			LowerPath: lowerPath,
		})
	}
	return files, nil
}
