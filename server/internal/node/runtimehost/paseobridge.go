package runtimehost

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// paseoPackage is the bridge's package (runtimepkg.Packages).
const paseoPackage = "persona-paseo-runtime"

// paseoBridge runs the bridge for a runtime host while the engine wants it.
type paseoBridge struct {
	lifecycle
	mon *light.PaseoMonitor
}

// setPaseoBridge runs the bridge (on) or stops it (off) for this runtime host. Called whenever a hub connection says
// which engine the machine uses.
func (rh *Host) setPaseoBridge(on bool) {
	if !on {
		rh.stopPaseoBridge("the engine is not Paseo any more")
		return
	}
	b := bridgeState[paseoBridge](rh, proto.EnginePaseo)
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done = cancel, done
	b.mon.Reset()
	go func() {
		defer close(done)
		b.mon.Loop(ctx, rh.runPaseoBridge, rh.logger.Printf)
	}()
}

func (rh *Host) stopPaseoBridge(reason string) {
	b := bridgeState[paseoBridge](rh, proto.EnginePaseo)
	b.stop(rh.logger, "paseo", reason)
}

// PaseoNote is node.info's note on a Paseo that answers while its bridge is not connected, "" while the bridge
// is not wanted or still has time to connect.
func (rh *Host) PaseoNote() string {
	b := bridgeState[paseoBridge](rh, proto.EnginePaseo)
	b.mu.Lock()
	active := b.cancel != nil
	b.mu.Unlock()
	return b.mon.Note(active)
}

// PaseoLaunch records both the published endpoint and the transport
// selected for the child. They differ for Windows named pipes.
type PaseoLaunch struct {
	path, dial, mcp string
	logger          *log.Logger
}

func (p PaseoLaunch) Command(ctx context.Context, agentSystemDirs []string, distroNodeDir string, processExecutable func(int) string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(paseoPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Paseo bridge (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(filepath.Dir(p.path), "runtime-packages", paseoPackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write the bridge: %w", err)
	}
	home := light.PaseoHome()
	js, err := light.FindPaseoJSRuntime(ctx, home, agentSystemDirs, distroNodeDir, light.Home(), launchhook.FnmNodePaths, processExecutable)
	if err != nil {
		return nil, err
	}
	p.logger.Printf("paseo bridge: Node.js %s, %s: %s", js.Version(), js.From(), js.Path())
	cmd := exec.Command(js.Path(), light.PaseoBridgeArgs(dir, p.dial, p.mcp, home)...)
	cmd.Env = secgate.WithOpGuardEnv(js.Env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+p.dial)), filepath.Dir(p.path))
	cmd.Dir = dir
	return cmd, nil
}

// runPaseoBridge runs the bridge once, until it exits or ctx ends.
func (rh *Host) runPaseoBridge(ctx context.Context) error {
	state := bridgeState[paseoBridge](rh, proto.EnginePaseo)
	cmd, err := rh.programs.Paseo(ctx, PaseoLaunch{rh.path, rh.DialPath(), rh.mcpConfig(), rh.logger})
	if err != nil {
		return err
	}
	return state.mon.RunChild(ctx, cmd, rh.logger.Printf)
}
