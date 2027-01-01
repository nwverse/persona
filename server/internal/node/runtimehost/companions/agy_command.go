package companions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

const agyPackage = "persona-antigravity-runtime"

type Program interface {
	Executable() string
	Command(context.Context, Run, string, string) (*exec.Cmd, error)
}

type AgyProgram struct{ *resources }

func NewAgyProgram(cfg Config, env ProcessEnv) AgyProgram {
	return AgyProgram{&resources{Config: cfg, env: env}}
}
func (p AgyProgram) Executable() string { return FindAgyExecutable(p.home, p.dirs) }

func (p AgyProgram) Command(ctx context.Context, run Run, agyBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackageWithReservation(filepath.Join(p.dataDir, "runtime-packages", agyPackage+"-builtin"), pkg, true)
	if err != nil {
		return nil, fmt.Errorf("write Antigravity runtime: %w", err)
	}
	js, err := p.findJS(ctx)
	if err != nil {
		return nil, err
	}
	socketArg := run.dial
	if run.discovery {
		socketArg = ""
	}
	// The companion attaches `<this program> mcp` to its chats for Persona's tools (#14582).
	cmd := exec.Command(js.Path(), agy.BridgeArgs(dir, p.dataDir, socketArg, agyBin, instance, p.program)...)
	cmd.Env = secgate.WithOpGuardEnv(js.Env(p.Environment(ctx, run, os.Environ())), p.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// Environment constructs the companion control-plane environment from base, applying only the runtime socket and
// OS/login-shell proxy settings. Channel credentials are never injected into the companion process environment; they
// are delivered per session/probe to isolated ACP pools over the local runtime socket.
func (p AgyProgram) Environment(ctx context.Context, run Run, base []string) []string {
	env := slices.Clone(base)
	if run.dial != "" {
		env = agy.ApplyRuntimeEndpointEnv(env, run.dial, p.dataDir, run.discovery)
	}
	env = p.env.SystemProxy(ctx, env)
	return p.env.ShellProxy(ctx, env)
}

// PackageHash returns the hash of the node's built-in persona-antigravity-runtime package, or "" when none is loaded.
func PackageHash() string {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		return ""
	}
	return pkg.Hash
}
