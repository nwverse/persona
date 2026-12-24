//go:build !windows

package codehandoff

import (
	"io/fs"
	"syscall"
)

// keepsModes: the file system tells an executable file from another.
const keepsModes = true

// aloneOnDisk reports whether a file has no other name (hard link).
func aloneOnDisk(st fs.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && sys.Nlink == 1
}
