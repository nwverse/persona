package node

import (
	"errors"
	"io/fs"
	"os"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	pathgate "github.com/nwverse/persona/server/internal/node/secgate/paths"
)

// resolvePath turns a path as the conversation wrote it into one on this machine: ~ is the home, a relative path is
// in cwd. "" when there is nothing to resolve it against. Path bytes are kept intact (#4567).
func (n *Node) resolvePath(path, cwd string) string {
	return filelocal.ResolveExactPath(path, n.home, cwd)
}

// explainDenied turns macOS refusing a protected folder into what to do about it; other errors pass through. Who has
// to be given Full Disk Access depends on what started this node (launchedVia).
func explainDenied(path, home string, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	exe, _ := os.Executable()
	via := launchedVia(os.Getenv)
	return machinefile.ExplainDeniedFor(path, home, via, fullDiskAccessProgram(via, home, os.Getenv("XPC_SERVICE_NAME"), exe), err)
}

// pathGuard binds the machine's directory registries and platform-specific error messages.
// Agent locations are queried on demand so a newly configured home is covered immediately.
func (n *Node) pathGuard() pathgate.Guard {
	return pathgate.New(n.home, n.dir, &n.dataDirs, &n.workRoots, &n.assistantManagerID, claudeDirHost{n}, explainDenied)
}

func (h claudeDirHost) AgentConfigDirs() (claude, codex, agy []string) {
	claude, codex = h.n.knownAgentDirs()
	return claude, codex, h.n.knownAgyDirs()
}
