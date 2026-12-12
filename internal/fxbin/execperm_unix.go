//go:build unix

package fxbin

import (
	"os"
	"syscall"
)

// IsExecutable reports whether path with stat info describes a regular file
// that the current process can execute on POSIX platforms.
func IsExecutable(path string, info os.FileInfo) bool {
	if info == nil || info.IsDir() {
		return false
	}
	if info.Mode().Perm()&0o111 == 0 {
		return false
	}
	return syscall.Access(path, 1) == nil
}
