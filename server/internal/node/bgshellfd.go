package node

// Which background command each of Claude Code's task shells runs (#24262). The shell's command line does not name the
// task, but Claude Code hands it the task's own output file as stdout and stderr: fd 1 of the shell is
// ".../tasks/<task id>.output", the file the tool result names ("Output is being written to: …"). Linux reads it from
// /proc; elsewhere one lsof answers for every shell the node has not seen before (bgWatch caches it by pid). Windows
// has no such shell to read.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// shellStdout is the file each of pids writes its stdout to (fd 1). A pid missing from the result could not be read: it
// is gone, it is not a file, or there is no way to read it here.
func shellStdout(pids []int) map[int]string {
	out := map[int]string{}
	if len(pids) == 0 || runtime.GOOS == "windows" {
		return out
	}
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			if path, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/1"); err == nil && filepath.IsAbs(path) {
				out[pid] = strings.TrimSuffix(path, " (deleted)")
			}
		}
		return out
	}
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// lsof exits 1 when one of the pids has gone since the ps; the others are still listed.
	b, _ := exec.CommandContext(ctx, "lsof", "-w", "-a", "-p", strings.Join(list, ","), "-d", "1", "-Fpn").Output()
	return parseLsofNames(b)
}

// parseLsofNames reads lsof -F p/n output: each process's "p<pid>" line, then "n<path>" for its descriptor.
func parseLsofNames(b []byte) map[int]string {
	out := map[int]string{}
	pid := 0
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case pid > 0 && strings.HasPrefix(line, "n") && filepath.IsAbs(line[1:]):
			if _, seen := out[pid]; !seen {
				out[pid] = line[1:]
			}
		}
	}
	return out
}

// taskOutputName is the base name of a Claude Code task's output file ("b85polnoj.output") that path is, "" when it is
// none (a terminal, a pipe, a file of the command's own).
func taskOutputName(path string) string {
	base := filepath.Base(path)
	if filepath.Base(filepath.Dir(path)) != "tasks" || !strings.HasSuffix(base, ".output") || base == ".output" {
		return ""
	}
	return base
}
