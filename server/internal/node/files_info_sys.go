package node

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/fileinfo"
)

// fileInfoSys reads the platform owner/timestamp core. The implementation and its per-OS statx /
// birth-time handling live in machineops/local/fileinfo; this maps the exported core value onto the
// node fileOwner shape the Lark download gate and statDetail read.
func fileInfoSys(info os.FileInfo, path string) fileOwner {
	o := fileinfo.Sys(info, path)
	return fileOwner{
		uid:        o.UID(),
		gid:        o.GID(),
		ok:         o.OK(),
		ctime:      o.ChangeTime(),
		birth:      o.Birth(),
		birthKnown: o.BirthKnown(),
	}
}

// fileChangeTime is the platform status-change time (ctime).
func fileChangeTime(info os.FileInfo) time.Time { return fileinfo.ChangeTime(info) }
