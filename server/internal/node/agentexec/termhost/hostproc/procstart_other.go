//go:build !linux && !windows

package hostproc

import "github.com/nwverse/persona/server/internal/osproc"

// ClaudeFileStart has nothing to compare with off Linux and Windows.
func ClaudeFileStart(string) string { return "" }

// ProcGone reports whether pid is no longer alive off Linux and Windows.
func ProcGone(pid int, _ string) bool { return !osproc.AliveMine(pid) }

// RunningPIDs returns nil off Linux so every sessions/<pid>.json is checked individually.
func RunningPIDs() map[int]bool { return nil }
