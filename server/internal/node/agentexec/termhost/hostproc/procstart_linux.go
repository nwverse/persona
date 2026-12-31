//go:build linux

package hostproc

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"syscall"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// ClaudeFileStart is the start mark a sessions/<pid>.json's procStart stands for on Linux.
func ClaudeFileStart(procStart string) string {
	if procStart == "" {
		return ""
	}
	return "linux:" + procStart
}

// ProcGone says pid is surely no longer the process seen with start: no /proc entry (or ESRCH
// while it goes), a zombie (killed, not reaped yet: its stat still reads with the old start), or
// another start (a reused pid). Any other read error (EMFILE, ENOMEM) says nothing: not gone.
func ProcGone(pid int, start string) bool {
	f, err := procinfo.Stat(pid)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
	}
	if len(f) < 20 {
		return false
	}
	if f[0] == "Z" || f[0] == "X" {
		return true
	}
	return start != "" && "linux:"+f[19] != start
}

// RunningPIDs is the pids /proc lists now (processes, not their threads); nil when it cannot be read.
func RunningPIDs() map[int]bool {
	f, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil
	}
	out := make(map[int]bool, len(names))
	for _, name := range names {
		if name == "" || name[0] < '1' || name[0] > '9' {
			continue
		}
		if pid, err := strconv.Atoi(name); err == nil {
			out[pid] = true
		}
	}
	return out
}
