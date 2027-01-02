package node

import (
	"context"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"

	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/startfile"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

// noticeSettle is the screen observation window after dismissing a notice.
var noticeSettle = time.Second

func (n *Node) paneIO() termflow.PaneIO {
	view := terminalPaneHost{n}
	return termflow.NewPaneIO(n.hosts, view)
}

func (n *Node) terminalInput() termflow.Input {
	pane := n.paneIO()
	return termflow.NewInput(pane, n, n.execution(), n.switching(), &n.lostFirst, botmuxRejection, noticeSettle)
}

func (n *Node) terminalRoutes() termflow.Routes {
	input := n.terminalInput()
	return termflow.NewRoutes(input, n, n.listPolicy.Suggestions())
}

func (n *Node) sender() termflow.Sender {
	routes := n.terminalRoutes()
	resume := termflow.NewResume(n.hosts, &n.panes, n, n)
	return termflow.NewSender(routes, resume, n.terminalEdits(), n.stops(), &n.checkpoints, &n.sessionLaunch, n.books().Switches(), n, n, n, n)
}

func (n *Node) startShell(launch host.Launcher) startfile.Shell {
	_, core := launch.(*termherdr.CoreHost)
	_, classic := launch.(*herdrHost)
	_, orca := launch.(*orcaHost)
	return startfile.New(launch, n.dir, agentUnsetNames(), core || classic || orca)
}

func (n *Node) starter(ctx context.Context, launch host.Launcher) termflow.Starter {
	var workspace sessionexec.WorkspaceLaunch
	if b := localws.LaunchFrom(ctx); b != nil {
		workspace = b
	}
	return termflow.NewStarter(launch, n, n.startShell(launch), workspace, adoptedPane(ctx) != nil)
}

func (*Node) StartScope(anchor string, shells ...string) string {
	return agentScopeLines(agentScopeUnit(anchor, strconv.FormatInt(time.Now().UnixNano(), 36)), shells...)
}
