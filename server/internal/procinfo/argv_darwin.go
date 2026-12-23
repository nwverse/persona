package procinfo

import (
	"time"

	"golang.org/x/sys/unix"
)

// UserArgv returns a nil map only when the caller must fall back to listing
// processes another way. A partial walk still carries every observed writer.
func UserArgv(uid uint32, read func(int) ([]string, error), live func(int) bool) (map[int][]string, bool) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", int(uid))
	if err != nil {
		return nil, false
	}
	return collectArgv(procs, read, live)
}

func collectArgv(procs []unix.KinfoProc, read func(int) ([]string, error), live func(int) bool) (map[int][]string, bool) {
	out := make(map[int][]string, len(procs))
	var retry []int
	for i := range procs {
		pid := int(procs[i].Proc.P_pid)
		if pid <= 0 || procs[i].Proc.P_stat == szomb {
			continue
		}
		if args, err := read(pid); err == nil {
			out[pid] = args
		} else if live(pid) {
			retry = append(retry, pid)
		}
	}
	// During exec or exit, kern.procargs2 can fail while kern.proc.pid still
	// reports a live process. Retry only the missing entries, sharing the
	// delay across the walk. An unreadable live process still vetoes the scan.
	if len(retry) > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	complete := true
	for _, pid := range retry {
		if args, err := read(pid); err == nil {
			out[pid] = args
		} else if live(pid) {
			complete = false
		}
	}
	return out, complete
}
