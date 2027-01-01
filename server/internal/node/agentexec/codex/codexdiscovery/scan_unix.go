//go:build !windows

package codexdiscovery

import "github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"

// Scan reports the visible Codex processes and whether the observation is complete.
func Scan() ([]Process, bool) {
	if procs, complete, listed := hostproc.UserProcessArgv(false); listed {
		processes, read := ScanFromArgv(procs, hostproc.ReadProcEnviron)
		return processes, complete && read
	}
	return ScanPS()
}
