package nodecmd

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func runCursorHooksCommand(args []string, out io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := identity.DataDir(home)
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	bin = localpath.AgentProgram(bin, home, dir)
	bin = doctor.ResolveNodeProgram(context.Background(), nodeclient.SocketPath(), home, dir, bin)
	stable := func(bin, dir, home string) string {
		return runtimeextras.StableAgyHookBin(bin, dir, home, doctor.ExecName(nodeproto.ProgramPersonaNode),
			!doctor.SplitProgramsDisabled() && doctor.IsDaemonProgram(bin), doctor.IsExecutableFileInfo)
	}
	return cursor.RunHooksCommand(cursor.HooksFile(home), bin, dir, home, args, out, stable)
}
