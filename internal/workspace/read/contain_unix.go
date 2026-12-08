//go:build unix

package read

import (
	"errors"
	"os"
	"syscall"
)

const openReadFlags = os.O_RDONLY | syscall.O_NONBLOCK

func isNotDirErr(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}
