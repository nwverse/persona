package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) projectRoots() *codexhierarchy.ProjectRoots {
	return codexhierarchy.SharedProjectRoots(func(clean string) (string, string) {
		return codexhierarchy.ResolveRoot(clean, realPath, git)
	})
}

func (n *Node) codexProjectRoot(cwd string, cache map[string]string) string {
	return n.projectRoots().Resolve(cwd, cache)
}

// decorateCodexSessionIn supplies node-owned origin/App facts to the hierarchy
// and space decoration rules in codexhierarchy.
func (n *Node) decorateCodexSessionIn(s *proto.Session, src codexdaemon.Source, legacy string, projects map[string]string, pass *codexRound) {
	origin := codexThreadOriginIn(src, pass)
	app := pass.appState(src.Home())
	_, hasAppRow := codexAppThreadOfIn(src, pass.rolloutFacts())
	appListed := app.Listed(src.Thread())
	facts := codexhierarchy.NewSessionFacts(src.Home(), src.Thread(), legacy, origin, hasAppRow, appListed, app)
	codexhierarchy.DecorateSession(s, facts, projects, n.codexProjectRoot, codexDesktopProjectID)
}

// programRun: a one-shot run a program started (`codex exec`, an SDK; an evaluation opens dozens at once, #2131),
// known only from its rollout: not one of the user's agents. A thread a shared app-server holds is drivable and stays,
// as does a run the Codex App lists in its sidebar.
func (n *Node) programRun(id string, src codexdaemon.Source, pass *codexRound) bool {
	if src.Path() == "" || !readCodexOriginIn(src.Path(), pass).Exec() {
		return false
	}
	if _, _, err := n.codexPool.Owner(id); err != codexdaemon.ErrNoOwner {
		return false
	}
	return !pass.Chat(src)
}
