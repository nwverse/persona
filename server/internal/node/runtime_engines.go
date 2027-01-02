package node

import (
	"context"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cindy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/proto"
)

type runtimePrograms struct{}

var (
	orcaBridgePoll     = 1500 * time.Millisecond
	orcaBotsPoll       = 20 * time.Second
	orcaBookPath       = orca.BookPath
	paseoBridgeCommand = func(ctx context.Context, p runtimehost.PaseoLaunch) (*exec.Cmd, error) {
		return p.Command(ctx, agentSystemDirs, distroNodeDir, processExecutable)
	}
)

func (runtimePrograms) Paseo(ctx context.Context, p runtimehost.PaseoLaunch) (*exec.Cmd, error) {
	return paseoBridgeCommand(ctx, p)
}
func (runtimePrograms) Orca() (*orcahost.Runtime, string, time.Duration, time.Duration) {
	return orcaClient(), orcaBookPath(), orcaBridgePoll, orcaBotsPoll
}
func (runtimePrograms) CindyBin() string { return cindy.FindBin() }

// paseoEngine is the Paseo engine as found on this machine for node.info: available when the bridge is connected or
// the Paseo daemon answers; its version is Paseo's (what the bridge said in its hello).
func (n *Node) paseoEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EnginePaseo, Name: proto.EngineNames[proto.EnginePaseo]}
	var h *runtimeowner.Conn
	if n.runtimes != nil {
		h = n.runtimes.Runtime(proto.EnginePaseo)
	}
	if h != nil {
		e.Version = h.Facts().Hello().Version
		e.Available = true
		e.Note = light.PaseoVersionNote(e.Version)
		return e
	}
	e.Available = light.Reachable(ctx, light.PaseoHome())
	if n.runtimeHost != nil && e.Available {
		e.Note = n.runtimeHost.PaseoNote()
	}
	return e
}

// cindyEngine is the Cindy engine as found on this machine for node.info: available when its runtime bridge is
// connected, its host / desktop endpoint or database is present, or the `cindy` application is installed.
func (n *Node) cindyEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EngineCindy, Name: proto.EngineNames[proto.EngineCindy]}
	var h *runtimeowner.Conn
	if n.runtimes != nil {
		h = n.runtimes.Runtime(cindy.RuntimeID)
	}
	dirs := cindy.DataDirs()
	bin := cindy.FindBin()
	if h != nil {
		e.Version = h.Facts().Hello().Version
		if e.Version == "" {
			e.Version = cindy.InstalledVersion(bin, dirs)
		}
		e.Available = true
		return e
	}
	if ep, ok := cindy.DiscoverEndpoint(ctx, dirs); ok {
		e.Available = true
		e.Version = ep.Version
	}
	if bin != "" {
		e.Available = true
	}
	if e.Version == "" && (e.Available || bin != "") {
		e.Version = cindy.InstalledVersion(bin, dirs)
	}
	if n.runtimeHost != nil && e.Available {
		if s := n.runtimeHost.CindyStatus(); s != "" {
			e.Note = "Cindy 在运行，但 Persona 连不上它：" + s
		}
	}
	return e
}

// t3codeEngine is T3 Code as found on this machine.
func (n *Node) t3codeEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EngineT3Code, Name: proto.EngineNames[proto.EngineT3Code]}
	if n.runtimes != nil {
		h := n.runtimes.Runtime(t3code.RuntimeID)
		if h != nil {
			e.Version = h.Facts().Hello().Version
			e.Available = true
			return e
		}
	}
	st, running := t3code.ServerOf(t3code.Home())
	bin := t3code.Bin()
	e.Available = running || bin != ""
	if running {
		e.Version = st.ServerVersion
		switch {
		case bin == "":
			e.Note = "T3 Code 在运行，但这台电脑上找不到 t3 命令行"
		case n.runtimeHost != nil:
			if s := n.runtimeHost.T3CodeStatus(); s != "" {
				e.Note = "T3 Code 在运行，但 Persona 连不上它：" + s
			}
		}
	}
	return e
}

// processExecutable is the executable a process of this user runs, as the kernel says ("" when it cannot be told):
// /proc/<pid>/exe on Linux, KERN_PROCARGS2's executable path on macOS (processExecPath). Never the process's name,
// which it may change: Paseo's supervisor calls itself "Paseo Supervisor". Tests replace it.
var processExecutable = func(pid int) string {
	p, err := processExecPath(pid)
	if err != nil || !filepath.IsAbs(p) {
		return ""
	}
	return p
}
