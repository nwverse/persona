//go:build !darwin

package larkgate

import (
	"os"
	"time"
)

// FileOwner is the uid/gid and timestamps only the system stat keeps.
type FileOwner struct {
	uid, gid   int
	ok         bool
	ctime      time.Time
	birth      time.Time
	birthKnown bool
}

func Dataless(os.FileInfo) bool { return false }
