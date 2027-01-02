package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgate/approval"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC(nodeproto.InspectBatch, (*Node).inspectActionBatch)
	nodeRPC(nodeproto.ApproveBatch, (*Node).approveActionBatch)
	nodeRPC(assistantwire.MethodAssistantLarkInvalidate, (*Node).invalidateAssistantLark)
	larkgate.SetModuleSet(nodeModules) // the lark module's own rules go by the node's live module set
}

func (n *Node) invalidateAssistantLark(ctx context.Context, _ buswire.None) (buswire.None, error) {
	n.toolGate.Invalidate()
	n.commands.Invalidate()
	if n.runtimes.WriteProfilesConnected() {
		go n.commandLink().Config(context.WithoutCancel(ctx))
	}
	return buswire.None{}, nil
}

// BatchIdentity reads policy validity under the machine identity lock, after
// transport and session checks. A stale connection cannot lend a newer identity.
func (n *Node) BatchIdentity(checkPolicy bool) (machine string, valid bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.machineID, checkPolicy && !n.commands.Policy().Snapshot().Invalid()
}

func (n *Node) BatchAccess(session string) (origin, mode string, guest bool) {
	origin, cwd := n.AssistantOriginCwd(session)
	guest, _, _, _, _ = n.guests(nil).Resolve(session, cwd)
	mode, _ = n.modesOf(session)
	return origin, mode, guest
}

func (n *Node) inspectActionBatch(ctx context.Context, b proto.ActionBatch) ([]proto.ActionContext, error) {
	link := n.commandLink()
	return link.Batches().Prepare(ctx, link.Snapshot(ctx), b, false)
}
func (n *Node) approveActionBatch(ctx context.Context, b proto.ActionBatch) (bool, error) {
	link := n.commandLink()
	_, err := link.Batches().Prepare(ctx, link.Snapshot(ctx), b, true)
	return err == nil, err
}

func larkShellOutput(ctx context.Context, script string) []byte {
	cmd := loginShell(ctx, script)
	run := oneShot(cmd)
	cmd.WaitDelay = time.Second
	out, _ := run.Output()
	return out
}

// commandGate assembles per-request owners without caching session permissions.
func (n *Node) commandGate() approval.Gate {
	return approval.New(n.commandLink(), n.commands.Lookup(larkShellOutput), n.ask).
		WithSessions(n, n.guests(nil), n.state).
		WithFiles(n.home, n.dir, &n.workRoots, n.inboxPolicyEngine()).
		WithTools(n, n)
}

func (n *Node) CommandContext(session string, withOrigin bool) (mode, origin, launchCwd string) {
	mode, _ = n.modesOf(session)
	if withOrigin {
		origin, launchCwd = n.AssistantOriginCwd(session)
	}
	return
}

func (n *Node) CommandRole(id string) (assistant, detachable bool) {
	assistant = n.isAssistantSession(id)
	return assistant, assistant && n.state != nil
}
func (n *Node) CommandPivot(session string) (*proto.ContentTaint, string) {
	return n.sessionContentTaint(session), n.canonicalAssistantSession(session)
}

func (n *Node) InboxCommandRead(ctx context.Context, command, cwd, launchCwd string, cfg proto.AssistantLark, v larkgate.LarkVerdict) bool {
	return cuaBashVerdict(ctx, command) == "" && secrets.OpRefusal(command) == "" && n.inboxLocalReadOnlyBash(command, cwd, launchCwd, cfg, v)
}
func (n *Node) DocPreparePermAllowed(ctx context.Context, sid, cwd string) bool {
	if n.peer == nil || startflow.Reserved(sid) || n.processes.RoundParent(n.state, sid) != "" || runtimeowner.IsAgyDesktopSessionID(sid) || n.sessionFlags().Visitor(sid) || n.sessionFlags().Router(sid) {
		return false
	}
	if n.state != nil {
		if st, ok := n.state.Get(sid); ok && st.EngineRuntime() == agyDesktopRuntimeID {
			return false
		}
	}
	toolSet := ""
	if ref, ok := n.Assistants().Current(sid); ok {
		if idn, _ := n.Assistants().Read(ref); idn.ToolSet != "" {
			toolSet = idn.ToolSet
		}
	}
	guest, _, _, _, _ := n.guests(nil).Resolve(sid, cwd)
	return !guest && toolSet == "" && n.catalog().VisibleThrough(ctx, n.canonicalAssistantSession(sid), larkgateport.OutboundDocPrepareToolName, larkgateport.OutboundDocPrepareToolName)
}

func (n *Node) commandLaunch() approval.Launch {
	return approval.NewLaunch(n.commandLink(), n.commands.Lookup(larkShellOutput), n.home, n.dir).
		WithSkills(&n.preparations, n.logger, n.processCategories)
}
