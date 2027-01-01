package desktop

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
)

// CodexSources are read-only results produced by the Codex registry and
// AppDB owners. The desktop discovery rules never own or refresh that state.
type CodexSources interface {
	CodexHomeInventory() (primary string, extra []string, budget time.Duration)
	ReadCodexProjects(home string, deadline time.Time) (readable bool, projects map[string]appdb.CodexAppProject, order []string, err error)
}

// DesktopPorts are read-only results produced by other node owners: directory
// admission, physical path resolution, the repository-root cache and the
// session record. No method here decides a desktop workspace rule.
type DesktopPorts interface {
	CwdBlocked(root string) bool
	ResolveCwd(cwd string) string
	SessionLauncher(id string) (launcher, configDir string, ok bool)
}

// Service discovers desktop projects and decorates desktop sessions.
type Service struct {
	home          string
	sessionScoped bool
	desktopOpens  bool
	codex         CodexSources
	ports         DesktopPorts
}

// New binds the node-owned home, scope and platform capability flag to the
// read-only result ports.
func New(home string, sessionScoped, desktopOpens bool, codex CodexSources, ports DesktopPorts) *Service {
	return &Service{home: home, sessionScoped: sessionScoped, desktopOpens: desktopOpens, codex: codex, ports: ports}
}
