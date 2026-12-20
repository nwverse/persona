package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procListsAll checks the proc mount first. With hidepid, a successful
// directory read can omit entire processes without reporting an error.
func procListsAll(info []byte) bool {
	mounted := false
	for line := range strings.SplitSeq(string(info), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[4] != "/proc" {
			continue
		}
		_, post, ok := strings.Cut(line, " - ")
		fs := strings.Fields(post)
		if !ok || len(fields) < 6 || len(fs) < 3 || fields[3] != "/" || fs[0] != "proc" {
			return false
		}
		for _, opts := range []string{fields[5], fs[2]} {
			for opt := range strings.SplitSeq(opts, ",") {
				if strings.HasPrefix(opt, "hidepid") && opt != "hidepid=0" && opt != "hidepid=off" {
					return false
				}
			}
		}
		mounted = true
	}
	return mounted
}

// inspectOpenPaths reports matches separately from coverage. A disappearing
// process, denied descriptor or cancelled scan cannot establish absence.
func inspectOpenPaths(ctx context.Context, root string, targets []string, excludePID int) (map[string]int, bool) {
	if len(targets) == 0 {
		return nil, false
	}
	wanted := make(map[string]string, len(targets)*3)
	remaining := 0
	for _, raw := range targets {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if _, exists := wanted[clean]; exists {
			continue
		}
		remaining++
		wanted[clean] = clean
		wanted[clean+"-wal"] = clean
		wanted[clean+"-shm"] = clean
	}
	if remaining == 0 {
		return nil, false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	complete, listedSelf := true, false
	selfPID := os.Getpid()
	found := make(map[string]int, remaining)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return found, false
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if pid == selfPID {
			listedSelf = true
			continue
		}
		if err != nil || pid <= 0 || (excludePID > 0 && pid == excludePID) {
			continue
		}
		fdDir := filepath.Join(root, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			complete = false
			continue
		}
		for _, fd := range fds {
			if ctx.Err() != nil {
				return found, false
			}
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				complete = false
				continue
			}
			cleanTarget := strings.TrimSuffix(target, " (deleted)")
			if canonical, ok := wanted[cleanTarget]; ok {
				if _, already := found[canonical]; !already {
					found[canonical] = pid
					if len(found) == remaining {
						return found, false
					}
				}
			}
		}
	}
	return found, complete && listedSelf && ctx.Err() == nil
}
