//go:build !darwin && !linux

package app

import (
	"io/fs"
	"os"
	"time"
)

func entryModified(*os.File) func(fs.DirEntry) time.Time {
	return func(entry fs.DirEntry) time.Time {
		if info, err := entry.Info(); err == nil {
			return info.ModTime()
		}
		return time.Time{}
	}
}
