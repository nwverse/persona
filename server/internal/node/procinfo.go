package node

import (
	"os"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// alive says whether the process behind a pid file this user's claude or a compatible CLI wrote still runs.
func alive(pid int) bool { return osproc.AliveMine(pid) }

// parentPID is pid's parent process.
func parentPID(pid int) (int, error) { return procinfo.Parent(pid) }

// procStartMark is when pid started ("" where the system does not tell, or the process is gone): procinfo.StartMark.
func procStartMark(pid int) string { return procinfo.StartMark(pid) }

// procStartMarkOf is procStartMark where checks read it; tests replace it to simulate pid reuse.
var procStartMarkOf = procStartMark

// claudeFileStart is the start a sessions/<pid>.json's procStart stands for on this platform.
func claudeFileStart(procStart string) string { return hostproc.ClaudeFileStart(procStart) }

// procGone says pid is surely no longer the process seen with start.
func procGone(pid int, start string) bool { return hostproc.ProcGone(pid, start) }

// runningPIDs lists running pids from /proc on Linux (nil elsewhere); tests swap it to say who runs.
var runningPIDs = hostproc.RunningPIDs

// nodeLineage is this node's process and its ancestors (a variable for tests, whose runtimes run in the node's
// process).
var nodeLineage = func() []int { return toolgate.Lineage(os.Getpid(), parentPID) }
