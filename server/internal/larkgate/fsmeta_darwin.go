//go:build darwin

package larkgate

import (
	"os"
	"syscall"
	"time"
)

type FileOwner struct {
	uid, gid   int
	ok         bool
	ctime      time.Time
	birth      time.Time
	birthKnown bool
}

const SfDataless = 0x40000000

func Dataless(st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Flags&SfDataless != 0
}

func FileInfoSys(info os.FileInfo, _ string) FileOwner { return FileOwner{} }

func FileChangeTime(info os.FileInfo) time.Time { return time.Time{} }
