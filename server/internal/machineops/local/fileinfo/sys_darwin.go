//go:build darwin

package fileinfo

import (
	"os"
	"syscall"
	"time"
)

// Sys reads the owner, status change time and the creation time macOS keeps for every file.
func Sys(info os.FileInfo, _ string) Owner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Owner{}
	}
	return Owner{UID: int(st.Uid), GID: int(st.Gid), OK: true,
		ChangeTime: ChangeTime(info), Birth: time.Unix(st.Birthtimespec.Unix()), BirthKnown: true}
}

// ChangeTime is the ctime from stat.
func ChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctimespec.Unix())
	}
	return time.Time{}
}
