package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/compat"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// permissionGate gives hooks.DecidePermission this node's sessions, rules and cards. It decides nothing itself, the
// order least of all.
type permissionGate struct {
	bashGate // the session's state, assistant and guest
	req      sockRequest
}

func (g permissionGate) IsInbox(in hookwire.Input) bool {
	return g.n.assistantOrigin(string(in.SessionID)) == originInbox
}
func (g permissionGate) IsVisitor(in hookwire.Input) bool {
	return g.n.sessionFlags().Visitor(string(in.SessionID)) || g.n.sessionFlags().Router(string(in.SessionID))
}
func (g permissionGate) IsReadOnly(in hookwire.Input) bool {
	return g.n.isDispatchReadonly(string(in.SessionID))
}
func (g permissionGate) TaintEnforced(in hookwire.Input) bool {
	return g.n.TaintConfirms(string(in.SessionID))
}

// Card shows a folded call (#23568) as the tool it carries: a folded meta-call arrives as persona_tool_call (or the
// historical persona_call alias) with an {name, arguments} envelope, and the card's title, summary and risk
// classification are the real inner tool's, so the user sees the actual action.
func (g permissionGate) Card(ctx context.Context, in hookwire.Input, ix proto.Interaction) (proto.Interaction, string, bool) {
	n, sid, input := g.n, string(in.SessionID), json.RawMessage(in.ToolInput)
	folded := compat.IsFoldMetaTool(in.ToolName)
	inner, args, ok := compat.FoldInnerCall(in.ToolName, input)
	ix.Kind, ix.Summary = proto.IxPermission, hooks.ToolSummary(in.ToolName, input)
	ix.LoopPathsVerified, ix.ReadPathsVerified, ix.ExternalReadVerified = secgate.ReadPathsWithDispatch(in.ToolName, input, in.Cwd, ix.Cwd, n.isDispatchReadonly(sid), n.commandGate().ReadonlyClassifier(ctx, sid, nil))
	ix.WorkspaceWriteVerified = !folded && !n.isDispatchReadonly(sid) && ix.Cwd == in.Cwd && secgate.WorkspaceWrite(in.PermissionMode, in.ToolName, input, in.Cwd)
	if ok {
		ix.ToolName, ix.ToolInput, ix.Summary = compat.FoldCanonicalName(in.ToolName, input), args, hooks.ToolSummary(inner, args)
	}
	return ix, inner, folded
}
func (g permissionGate) SharedMemory(in hookwire.Input) string {
	_, cwd := g.n.AssistantOriginCwd(string(in.SessionID))
	if !inboxpolicy.IsMemoryWriteTool(in.ToolName) {
		return ""
	}
	if !hooks.InboxMemoryWrite(g.n.inboxPolicyEngine(), nodeassistant.WorkspaceToolPath(in.ToolName, json.RawMessage(in.ToolInput)), firstNonEmpty(in.Cwd, cwd), cwd) {
		return ""
	}
	g.n.logf("assistant %s: %s to shared auto-memory denied in Inbox conversation", short(string(in.SessionID)), in.ToolName)
	return hooks.InboxMemoryWriteRefusal
}
func (g permissionGate) OwnWorkspace(in hookwire.Input) bool {
	isGuest, _, _, _, _ := g.n.guests(nil).Resolve(string(in.SessionID), in.Cwd)
	origin, cwd := g.n.AssistantOriginCwd(string(in.SessionID))
	if cwd == "" {
		cwd = g.n.assistantHome(string(in.SessionID), "")
	}
	return nodeassistant.AllowOwnWorkspace(in.PermissionMode, in.ToolName, json.RawMessage(in.ToolInput), isGuest, origin, cwd)
}
func (g permissionGate) OutsideRead(in hookwire.Input) bool {
	isGuest, _, _, _, _ := g.n.guests(nil).Resolve(string(in.SessionID), in.Cwd)
	origin, cwd := g.n.AssistantOriginCwd(string(in.SessionID))
	if cwd == "" {
		cwd = g.n.assistantHome(string(in.SessionID), "")
	}
	return nodeassistant.AllowReadOutside(in.ToolName, json.RawMessage(in.ToolInput), isGuest, origin, cwd, g.n.home, g.n.workRoots.StateAndWorkDirs(g.n.home, g.n.dir))
}
func (g permissionGate) DocumentPreview(ctx context.Context, in hookwire.Input) bool {
	return larkgateport.IsReadOnlyPrepareMCPTool(in.ToolName, json.RawMessage(in.ToolInput)) && g.n.DocPreparePermAllowed(ctx, string(in.SessionID), in.Cwd)
}

// The grants are the node's own session × name table (hooks.FoldGrantTable).
func (g permissionGate) FoldGranted(in hookwire.Input, inner string) bool {
	granted := g.n.flow.Folds().Allow(string(in.SessionID), inner)
	if granted {
		g.n.logf("fold grant allows %s through %s in session %s", inner, in.ToolName, short(string(in.SessionID)))
	}
	return granted
}
func (g permissionGate) GrantFold(in hookwire.Input, inner string) {
	g.n.flow.Folds().Grant(string(in.SessionID), inner)
	g.n.logf("fold always-grant %s for session %s", inner, short(string(in.SessionID)))
}
func (g permissionGate) ClearFoldGrants(in hookwire.Input) {
	g.n.flow.Folds().ClearSession(string(in.SessionID))
}
func (g permissionGate) Ask(ctx context.Context, card proto.Interaction) (proto.Resolution, bool, error) {
	return g.n.ask(ctx, card)
}
func (g permissionGate) FollowApproval(in hookwire.Input) {
	g.n.WatchAllow(string(in.SessionID), g.n.allowPane(g.req, string(in.SessionID)), g.n, g.n.logger)
}
func (g permissionGate) LeavePlanMode(in hookwire.Input) {
	g.n.state.ClearPlanSelfEntered(string(in.SessionID))
}
func (g permissionGate) SaveReceipt(in hookwire.Input, card proto.Interaction, res proto.Resolution) {
	g.n.toolGate.Receipts().Save(card, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
}

func (n *Node) DialogChanged() {
	if n.events != nil {
		n.events.Poke(true)
	}
}

// allowPane is the pane a hook's session runs in: the hook's own when this machine's hosts can drive it, else the
// agent's.
func (n *Node) allowPane(req sockRequest, session string) string {
	if req.Pane != "" && n.DrivesPane(req.Pane) {
		return req.Pane
	}
	if a, ok := n.agent(session); ok {
		return a.PaneID
	}
	return ""
}
