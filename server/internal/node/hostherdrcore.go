package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// This file is the node-side shim for the Herdr-core terminal-host cluster,
// which now lives in server/internal/node/agentexec/termhost/herdr. The node keeps
// the type alias so every existing reference and the host registry keep
// working, and wires the platform capabilities the execution package cannot
// own: the process scan, the agy presence probe and the Windows login shell.

// herdrCoreHost is the moved herdr.CoreHost.
type herdrCoreHost = herdr.CoreHost

// newHerdrCoreHost builds the Herdr-core host with the node's platform adapters.
func newHerdrCoreHost(c *herdrcore.Client) *herdrCoreHost {
	return herdr.NewCoreHost(c,
		herdr.WithProcLister(nodeHostProcLister),
		herdr.WithPresenceSession(agyPresenceSession),
		herdr.WithWindowsLoginShell(windowsLoginShell),
	)
}

// nodeHostProcLister adapts the node's rich process table to the typed hostproc
// projection the execution domain consumes.
func nodeHostProcLister(ctx context.Context) (map[int]hostproc.Proc, error) {
	procs, err := listProcs(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]hostproc.Proc, len(procs))
	for pid, p := range procs {
		out[pid] = hostproc.NewProc(p.ppid, p.tty, p.cmd)
	}
	return out, nil
}

// herdrCorePaneEnv is the variable herdr-core sets in every terminal: its address.
const herdrCorePaneEnv = nodeclient.HerdrCorePaneEnv

// herdrAppDoc is the Herdr app's layout document on the core.
const herdrAppDoc = "herdr-app"

const (
	herdrSpaceLabel = "herdr.space"
	herdrTabLabel   = "herdr.tab"
	herdrWhereLabel = "where"
)

// dirSpace prefixes the space of a terminal the Herdr app does not place (started with hc run): its directory.
const dirSpace = "dir:"

// herdrSeenLabel is the turn the app last showed of a terminal; a new one has shown none.
const herdrSeenLabel = "herdr.seen"

// fromTerminal is the node-side projection with the node's agy presence probe.
func fromTerminal(t herdrcore.Terminal) host.Agent {
	return herdr.FromTerminal(t, agyPresenceSession)
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// shellProgram reports whether a foreground program's name or path identifies a shell.
func shellProgram(name string) bool { return host.ShellProgram(name) }

// isShell reports whether the foreground program is a shell (a login shell's name starts with "-").
func isShell(fg *herdrcore.Foreground) bool {
	return shellProgram(fg.Name) || windowsPowerShellProgram(fg.Name) ||
		len(fg.Argv) > 0 && (shellProgram(fg.Argv[0]) || windowsPowerShellProgram(fg.Argv[0]))
}
