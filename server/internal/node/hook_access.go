package node

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/node/turnresume"
)

func (g permissionGate) ResumeRefusal(id string) (string, bool) {
	return turnresume.PreToolDeny(g.n, id)
}
func (g permissionGate) VisibleTool(ctx context.Context, id, name, authority string) bool {
	return g.n.catalog().VisibleThrough(ctx, g.n.canonicalAssistantSession(id), name, authority)
}
func (g permissionGate) RestrictedTool(sid, tool string) string {
	if nodekit.VisitorHookAllowsTool(tool) {
		return ""
	}
	flags := g.n.sessionFlags()
	if !flags.Visitor(sid) && !flags.Router(sid) {
		return ""
	}
	if !flags.Visitor(sid) {
		return nodekit.RouterToolDeniedMessage
	}
	return nodekit.VisitorToolDeniedMessage
}
func (g permissionGate) ComputerTool(ctx context.Context, in hookwire.Input) (string, bool) {
	tool := cuaToolOf(in.ToolName)
	if tool == "" {
		return "", false
	}
	why := cuaVerdict(ctx, tool, json.RawMessage(in.ToolInput))
	if why != "" {
		g.n.logf("refused %s for %s: protected app, or the screen not checked", in.ToolName, in.SessionID)
	}
	return why, true
}
func (g permissionGate) PasswordCommand(cmd string) bool { return secrets.RunsOp(cmd) }
func (g permissionGate) DocumentWrite(raw json.RawMessage) bool {
	return larkgateport.MaybeContainsCLIDocWrite(raw)
}
func (g permissionGate) Loaded() bool               { return g.n.RecordsLoaded() }
func (g permissionGate) Tainted(id string) bool     { return g.n.hasSessionContentTaint(id) }
func (g permissionGate) Constrained(id string) bool { return g.n.hasSessionBoundaryConstraints(id) }
func (g permissionGate) CardDirectory(in hookwire.Input) (string, string) {
	n, sid := g.n, string(in.SessionID)
	if ref, ok := n.Assistants().Current(sid); ok {
		idn, _ := n.Assistants().Read(ref)
		return identity.CardCwd(idn.Cwd, in.Cwd), secgate.ExecutionCwdFor(in.HookEventName, in.ToolName, in.Cwd)
	}
	return in.Cwd, ""
}
func (g permissionGate) TranscriptTitle(sid string) string {
	n := g.n
	if p := n.TranscriptPath(sid); p != "" {
		if st, err := os.Stat(p); err == nil {
			return n.metadata().Read(p, st).Tail().Title
		}
	}
	return ""
}
