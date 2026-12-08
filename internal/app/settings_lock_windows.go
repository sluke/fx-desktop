//go:build windows

package app

import (
	"os"
	"path/filepath"
)

// The packaged macOS app is the supported target today. Windows keeps the
// same atomic replacement and simply skips the POSIX advisory lock; a future
// Windows port should replace this with LockFileEx.
func lockSettingsFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return func() {}, nil
}

func openSettingsRead(path string) (*os.File, error) {
	return os.Open(path)
}
