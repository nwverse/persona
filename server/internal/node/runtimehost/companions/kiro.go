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

const kiroPackage = "persona-kiro-runtime"

func newKiro(r *resources) *cliBridge {
	return &cliBridge{
		resources: r, id: "kiro", name: "Kiro", label: "kiro runtime", binary: "kiro-cli",
		external: "external Kiro companion", prefix: "builtin-kiro", disabled: "PERSONA_BUILTIN_KIRO",
		match:   runtimeowner.IsKiroRuntimeHello,
		findBin: func() string { return light.FindKiroExecutable(r.dirs, r.home) },
		command: r.kiroCommand,
	}
}

func (r *resources) kiroCommand(ctx context.Context, run Run, kiroBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(kiroPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Kiro runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(r.dataDir, "runtime-packages", kiroPackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write kiro runtime: %w", err)
	}
	js, err := r.findJS(ctx)
	if err != nil {
		return nil, err
	}
	args := light.KiroBridgeArgs(dir, run.dial, kiroBin, instance, r.program)
	cmd := exec.Command(js.Path(), args...)
	cmd.Env = secgate.WithOpGuardEnv(js.Env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+run.dial)), r.dataDir)
	cmd.Dir = dir
	return cmd, nil
}
