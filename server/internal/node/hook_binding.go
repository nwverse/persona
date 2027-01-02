package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) hookDriver() codexhooks.Driver {
	return codexhooks.Driver{
		Book:        &n.hookBook,
		Registry:    n.codexPool,
		Host:        terminalPaneHost{n},
		Home:        n.home,
		Dir:         n.dir,
		Binary:      n.bin,
		DefaultHome: n.codexHome(),
		Scoped:      n.sessionScope != nil,
	}
}

func (p terminalPaneHost) PaneBlocked(pane string) bool { return p.n.paneHerdrSessionBlocked(pane) }
func (p terminalPaneHost) Allows(cwd string) bool       { return p.n.sessionScopeAllows(cwd) }
func (p terminalPaneHost) Signal(kind string) {
	if sig, ok := p.n.watcherSignal(kind); ok {
		sig.Poke(false)
	}
}

func (n *Node) boundaryRequest(ctx context.Context, req sockRequest) nodeclient.CodexBoundaryReply {
	n.mu.Lock()
	p := n.processes.Provisional(req.SessionID)
	n.mu.Unlock()
	c := p.NativeCodex()
	if c == nil {
		return nodeclient.NewCodexBoundaryReply(false, nodeclient.CodexBoundaryUnavailable)
	}
	id, cwd, model, origin := p.StartedAs()
	started := p.StartedWith()
	src := codexdialog.BoundarySource{Session: id, Directory: cwd, Origin: origin, Main: model.IsMain,
		Restricted: started.Visitor || started.Guest || model.IsRouter(), Launched: started.WritePolicy, Connection: c}
	return codexdialog.CheckBoundary(ctx, src, req.Input, boundaryChecks{n: n, conn: c})
}

type boundaryChecks struct {
	n    *Node
	conn *nodeassistant.CodexConn
	terminalText
}

func (b boundaryChecks) BoundarySnapshot(ctx context.Context) (policy proto.AssistantWriteBoundary, generation int64, known, gated bool) {
	snap := b.n.commandLink().Snapshot(ctx)
	policy, generation, known = snap.Boundary()
	cfg := snap.Config()
	return policy, generation, known, len(cfg.Gates) > 0 || len(cfg.Policy.Rules) > 0
}
func (b boundaryChecks) BoundaryMain(id string) bool {
	_, main := b.n.writeBoundaryMain(id)
	return main
}
func (b boundaryChecks) WithOwner(ctx context.Context) context.Context {
	return context.WithValue(ctx, codexApprovalOwner{}, b.conn)
}
func (b boundaryChecks) ToolID(id, use string) string {
	return codexInteractionID(id, "pre-tool", use, "", "")
}
func (b boundaryChecks) MainTitle(id, cwd string) string { return b.n.assistantTitle(id, cwd) }

func (b boundaryChecks) CheckCommand(ctx context.Context, cmd string, ix proto.Interaction) (string, string, error) {
	return b.n.commandGate().Check(ctx, ix.SessionID, ix.ExecutionCwd, cmd, ix)
}

func (b boundaryChecks) CheckPaths(ctx context.Context, ix proto.Interaction, paths []string) (proto.Resolution, bool, error) {
	d := b.n.FileBoundaryDecision(ctx, ix.SessionID, ix.ExecutionCwd, ix.ToolName, ix.ToolInput, paths)
	return b.n.ResolveWriteBoundary(ctx, ix, d)
}
