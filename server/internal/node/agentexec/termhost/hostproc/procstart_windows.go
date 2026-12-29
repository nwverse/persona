//go:build windows

package hostproc

import (
	"strings"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// ClaudeFileStart is the start a sessions/<pid>.json's procStart stands for on Windows: the
// process's creation time as a FILETIME (100 ns ticks since 1601), which is what Claude Code
// writes there (procinfo.StartMark reads the same).
func ClaudeFileStart(procStart string) string {
	if procStart == "" || strings.Trim(procStart, "0123456789") != "" {
		return ""
	}
	return "windows:" + procStart
}

// ProcGone says pid is surely no longer the process seen with start: not running, or running with
// another start (a reused pid).
func ProcGone(pid int, start string) bool {
	cur := procinfo.StartMark(pid)
	if cur == "" {
		return !osproc.AliveMine(pid)
	}
	return start != "" && cur != start
}

// RunningPIDs returns nil on Windows so every sessions/<pid>.json is checked individually.
func RunningPIDs() map[int]bool { return nil }
