//go:build !unix

package read

import "os"

const openReadFlags = os.O_RDONLY

func isNotDirErr(err error) bool { return false }
