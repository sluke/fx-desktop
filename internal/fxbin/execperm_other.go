//go:build !unix

package fxbin

import "os"

// IsExecutable preserves Windows and non-POSIX behaviour: any non-directory
// file is accepted as a candidate executable.
func IsExecutable(path string, info os.FileInfo) bool {
	return info != nil && !info.IsDir()
}
