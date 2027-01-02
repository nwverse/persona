package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// externalHosting is a start of an external adapter in the stdio session host: the runner the caller prepared, as for
// every runner-hosted conversation, runs it, so the adapter outlives this node process and a hot exit hands it over like
// any runner (runtime external:<adapter id>, adapter state externalAdapterState). Until the conversation is live
// (finishExternalStartup), a cancelled startup kills it.
type externalHosting struct {
	target  externalAdapterTarget
	startup *nodeassistant.ExternalStartup // nil: nobody can cancel it
}

func (n *Node) hostExternal(ctx context.Context, runner *nodeassistant.Runner, id, launcher string) (*externalHosting, error) {
	target, ok := n.external.Lookup(launcher)
	if !ok {
		return nil, nodeassistant.ExternalRefusal(ctx, "adapter_unavailable")
	}
	runner.Hosts(externalRuntime(target.AdapterID))
	runner.OnCleanup(func() { externalTargets.Delete(id) })
	return &externalHosting{externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: target.AdapterID,
		target: target.ID, revision: target.Revision}, nodeassistant.ExternalStartupOf(ctx)}, ctx.Err()
}

func (h *externalHosting) launched(id string, r *nodeassistant.Runner) {
	externalTargets.Store(id, h.target)
	if h.startup != nil {
		h.startup.Launched(func() { _ = r.Signal(true) })
	}
}

func finishExternalStartup(ctx context.Context) error {
	if s := nodeassistant.ExternalStartupOf(ctx); s != nil {
		if err := s.Detach(); err != nil {
			return externalAdapterError(ctx, err)
		}
	}
	return nil
}
