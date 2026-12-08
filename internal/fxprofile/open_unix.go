//go:build unix

package fxprofile

import (
	"errors"
	"os"
	"syscall"
)

const (
	openReadFlags = os.O_RDONLY | syscall.O_NONBLOCK
	openDirFlags  = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_DIRECTORY
)

func isNotDirErr(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}
