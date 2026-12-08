//go:build !unix

package fxprofile

import "os"

const (
	openReadFlags = os.O_RDONLY
	openDirFlags  = os.O_RDONLY
)

func isNotDirErr(err error) bool { return false }
