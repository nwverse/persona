package companions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

const opencodePackage = "persona-opencode-runtime"

func newOpencode(r *resources) *cliBridge {
	return &cliBridge{
		resources: r, id: "opencode", name: "opencode", label: "opencode runtime", binary: "opencode",
		external: "external opencode runtime", prefix: "builtin-opencode", disabled: "PERSONA_BUILTIN_OPENCODE",
		match:   runtimeowner.IsOpencodeRuntimeHello,
		findBin: func() string { return light.FindOpencodeExecutable(r.dirs, r.home) },
		command: r.opencodeCommand,
	}
}

func (r *resources) opencodeCommand(ctx context.Context, run Run, opencodeBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(opencodePackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no opencode runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(r.dataDir, "runtime-packages", opencodePackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write opencode runtime: %w", err)
	}
	js, err := r.findJS(ctx)
	if err != nil {
		return nil, err
	}
	args := light.OpencodeBridgeArgs(dir, run.dial, opencodeBin, instance, r.program)
	cmd := exec.Command(js.Path(), args...)
	cmd.Env = secgate.WithOpGuardEnv(js.Env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+run.dial)), r.dataDir)
	cmd.Dir = dir
	return cmd, nil
}
