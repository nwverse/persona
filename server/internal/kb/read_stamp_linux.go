package kb

import (
	"io/fs"
	"syscall"
)

// Directory links also track child directories on filesystems that support
// it. ctime covers renames even if a writer restores the modification time.
func directoryChange(info fs.FileInfo) (uint64, int64) {
	st := info.Sys().(*syscall.Stat_t)
	return uint64(st.Nlink), st.Ctim.Nano()
}
