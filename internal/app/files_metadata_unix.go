//go:build darwin || linux

package app

import (
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func entryModified(dir *os.File) func(fs.DirEntry) time.Time {
	// Query just the timestamp relative to the already opened directory.
	// Like DirEntry.Info, this reads a symlink's own timestamp.
	fd := int(dir.Fd())
	return func(entry fs.DirEntry) time.Time {
		var stat unix.Stat_t
		for {
			err := unix.Fstatat(fd, entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW)
			if err == unix.EINTR {
				continue
			}
			if err != nil {
				return time.Time{}
			}
			return time.Unix(stat.Mtim.Unix())
		}
	}
}
