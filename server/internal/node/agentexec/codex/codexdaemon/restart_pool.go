package codexdaemon

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// The shared daemon can outlive every task worktree. Codex creates its own home if needed.
func (n *Registry) DaemonDir() string {
	return StableDir([]string{n.home, n.dir}, light.DirExists)
}

// UsesSharedDaemon reports whether a start with argv runs its thread on the shared daemon (plain codex or an alias without the
// flags that keep it in its own process, and not on an app-server of its own). A managed launcher (personad launch)
// passes its provider with -c and runs in its own process.
func UsesSharedDaemon(argv []string, bin string) bool {
	if len(argv) > 0 && filepath.Base(argv[0]) != "codex" && !shellcmd.AssignRe.MatchString(argv[0]) {
		return false
	}
	return OnSharedDaemon(argv, bin, codexstart.OwnProcess(argv), codexstart.OnRemote(argv))
}
