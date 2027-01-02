package node

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownershipView struct {
	n    *Node
	list *listRound
}

// A conflicting public id or an assistant-owned source cannot be resumed
// as an independent terminal session.
func (p ownershipView) Reserved(id, thread string) bool {
	return p.n.CodexBlocked(id) || p.n.isAssistantSessionIn(id, p.list) || p.n.ownedAssistantSource(thread)
}

func (p *codexRound) DirectoryEntries(dir string) ([]string, error) {
	return p.rolloutFacts().files().DirNames(dir)
}

func (p *codexRound) Origin(path string) codexdesktop.Origin { return readCodexOriginIn(path, p) }
func (p *codexRound) RealPath(path string) string {
	return p.rolloutFacts().files().RealPath(path)
}

func (p *codexRound) Resolve(path string) (string, error) {
	return resolveCodexRolloutPath(path, p.rolloutFacts().files())
}

func (p *codexRound) Stat(path string) (os.FileInfo, error) {
	return p.rolloutFacts().files().Stat(path)
}

type sidebarView struct {
	n *Node
	*codexRound
}

func (p sidebarView) Origin(src codexdaemon.Source) codexdesktop.Origin {
	return codexThreadOriginIn(src, p.codexRound)
}

func (p sidebarView) Cwd(src codexdaemon.Source) (string, bool) {
	t, ok := codexAppThreadOfIn(src, p.codexRound.rolloutFacts())
	return t.Cwd, ok
}

func (p sidebarView) History(src codexdaemon.Source) string {
	return p.n.codexAppHistoryPath(src, p.codexRound.rolloutFacts())
}

func (p sidebarView) Listed(src codexdaemon.Source) bool {
	return p.codexRound.appState(src.Home()).Listed(src.Thread())
}

func (n *Node) inspectRound(pass *codexRound) codexhandoff.Inspection {
	v := codexhandoff.Inspection{Files: pass, App: sidebarView{n, pass}, Ownership: ownershipView{n, nil}, History: pass.rolloutFacts().reads()}
	if pass != nil {
		v.Locks = &pass.writerLocks
	}
	return v
}

func (n *Node) inspectList(pass *listRound) codexhandoff.Inspection {
	v := n.inspectRound(pass.codexFacts())
	v.Ownership = ownershipView{n, pass}
	return v
}

type handoffCatalog struct{ n *Node }

func turnFacts(meta metadata.Meta) codexhandoff.Turn {
	m := meta.Tail()
	return codexhandoff.Turn{Cwd: m.Cwd, Failure: m.TurnErr.Code + " " + m.TurnErr.Text, Open: m.TurnOpen && !m.TurnClosed}
}

func (p handoffCatalog) Turn(path string, st os.FileInfo) codexhandoff.Turn {
	return turnFacts(p.n.metadata().Read(path, st))
}

func (p handoffCatalog) List() []proto.Session { return p.n.codexSessions(map[string]bool{}) }
func (p handoffCatalog) OpenFiles(ps []codexdiscovery.Process) (map[int][]string, bool) {
	return scanOpenRollouts(ps)
}

type launchHosts struct{ n *Node }

func (p launchHosts) Select(ctx context.Context) (context.Context, error) {
	return p.n.takeoverHost(ctx)
}

func (p launchHosts) Check(kind string) error { return p.n.checkStartHost(kind) }
func (p launchHosts) Launcher(kind string) (host.Launcher, error) {
	return p.n.launcherFor(kind)
}
func (p launchHosts) Resumable(ctx context.Context, id string) bool {
	kind := p.n.StartKind(p.n.WithResumeHost(ctx, id))
	if runtimeowner.IsEngine(kind) {
		return false
	}
	_, err := hostCapFor[host.Launcher](p.n, kind)
	return err == nil
}

type resumeTabs struct{ n *Node }

func (p resumeTabs) Workspace(ctx context.Context, l host.Launcher, cwd string) (string, error) {
	return p.n.workspaceFor(ctx, l, cwd)
}

func (p resumeTabs) Open(ctx context.Context, l host.Launcher, id, cwd string, argv []string, ws string) error {
	return p.n.resumeCodex(ctx, l, id, codexResume{launcher: "codex", cwd: cwd}, argv, "", ws, p.n.resumeTabName(id))
}

func (p resumeTabs) WaitBox(ctx context.Context, pane string, limit time.Duration) error {
	return p.n.codexStarter().WaitBox(ctx, pane, limit)
}

func (p resumeTabs) Bundled() string { return bundledCodexCLI() }

type resumedSession struct{ n *Node }

func (p resumedSession) Pane(id string) string { return p.n.paneOf(id) }
func (p resumedSession) Start(ctx context.Context, id string, saved record.View, params codexhandoff.ResumeRecord, text string, images []proto.Image) error {
	st := codexResumeOf(saved)
	st.launcher, st.cwd, st.mode = params.Launcher, params.Cwd, params.Mode
	return p.n.resumeOtherWith(ctx, id, st, text, images)
}

func (p resumedSession) ReadonlyError() error { return termflow.ReadonlyStartUnsupported() }
func (p resumedSession) Choose(ctx context.Context, kind string) context.Context {
	return startflow.WithHost(ctx, kind)
}

func (p resumedSession) External(id string) bool { return p.n.externalCodex(id) }

type takeoverScreens struct{ n *Node }

func (p takeoverScreens) ObservedPane(pane, session string) string {
	return p.n.herdrPaneIn(pane, session)
}

func (n *Node) handoff() codexhandoff.Driver {
	d := codexhandoff.Driver{
		Verify:      codexhandoff.NativeChecks{},
		Commands:    n.codexCommands(),
		Plans:       &n.handoffs,
		Pool:        n.codexPool,
		Identity:    n.identityReader(),
		Rows:        terminalPaneHost{n},
		Exec:        n.execution(),
		State:       n.state,
		Home:        n.home,
		Bin:         n.bin,
		HasHosts:    n.hosts != nil,
		HasRuntimes: n.runtimes != nil,
		Now:         n.inspectRound(nil),
		Sessions:    handoffCatalog{n},
		Hosts:       launchHosts{n},
		Tabs:        resumeTabs{n},
		ResumeIO:    resumedSession{n},
		OS:          n.writerSystem,
		Screen:      takeoverScreens{n},
	}
	if d.OS == nil {
		d.OS = d
	}
	return d
}
