package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

// ask forwards an interaction to the hub and blocks until the phone answers, it expires, or the hook is cancelled.
// It fails with hooks.ErrDisconnected when the hub connection ends first: a resumable hook then asks the next node.
func (n *Node) ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	hooks.AfterEvent(ctx)
	if c, ok := ctx.Value(codexApprovalOwner{}).(*nodeassistant.CodexConn); ok {
		return n.askCodexOwner(ctx, c, ix)
	}
	return n.askOnce(ctx, ix)
}

func (n *Node) askOnce(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	var origin string
	if ix.SessionID != "" && n.peer != nil {
		defer n.Enter(ctx, ix)()
		origin = n.assistantOrigin(ix.SessionID)
		if origin == "" {
			if parent, _, ok := runtimeowner.SplitRuntimeChild(ix.SessionID); ok {
				origin = n.assistantOrigin(parent)
			}
		}
	}
	return n.toolGate.Authorizer().Authorize(ctx, n.peer, ix, origin)
}

// Enter marks ix's session as holding an in-flight interaction.create RPC. When the session is currently
// listed via claudeSessions (outside Persona's managed panes), entering flushes sessions.changed (Capabilities.Approve
// = true) to the wire before interaction.create reaches the hub so clients do not lock the card, and leaving pokes a
// refresh once the last active interaction for that session finishes.
func (n *Node) Enter(ctx context.Context, ix proto.Interaction) func() {
	id := ix.SessionID
	first, leave := n.flow.Asks().Enter(ctx, ix)
	if first && n.isOutsideListed(id) {
		n.inventory.BumpGeneration(&n.outsideListGen)
		n.flushOutsideSessions(ctx)
	}
	return func() {
		if leave() && n.isOutsideListed(id) {
			n.inventory.BumpGeneration(&n.outsideListGen)
			n.pokeOutsideSessionsAsync()
		}
	}
}
