//go:build linux

package larkgate

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func FileInfoSys(info os.FileInfo, path string) FileOwner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileOwner{}
	}
	o := FileOwner{uid: int(st.Uid), gid: int(st.Gid), ok: true, ctime: FileChangeTime(info)}
	var sx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &sx); err == nil && sx.Mask&unix.STATX_BTIME != 0 {
		o.birth, o.birthKnown = time.Unix(sx.Btime.Sec, int64(sx.Btime.Nsec)), true
	}
	return o
}

func FileChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Unix())
	}
	return time.Time{}
}
