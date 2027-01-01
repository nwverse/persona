package orca

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Orca's row of node.info's engines is kept current while the node is connected (#17037): node.info is asked once,
// when the node connects, and Orca is opened and quit while the node runs, which left every engine picker, the web's
// Orca worktree actions and the clients' "Orca isn't running" notice as they were until the node reconnected. So the
// node asks Orca again every orca.EngineEvery (one status.get on its local socket, or only a look for its metadata
// file when it is not there) and, when the row changed, tells the hub the engines again (engines.changed); the
// manager takes them into the machine and the clients get the machine as on any change.

// Prepare enables notifications from the module switch before the watch starts.
func (r *EngineReport) Prepare() { r.extraKick = make(chan struct{}, 1) }

func (r *EngineReport) ModulesChanged() {
	select {
	case r.extraKick <- struct{}{}:
	default:
	}
}

// Watch publishes changes in order for as long as the connection lasts.
func (r *EngineReport) Watch(ctx context.Context, peer *rpc.Peer, probeOrca func(context.Context) proto.Engine, extras func() (func(context.Context, string) proto.Engine, bool)) {
	t := time.NewTicker(r.PollInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Check(ctx, peer, probeOrca)
		case <-r.extraKick:
			r.checkExtras(ctx, peer, extras)
		}
	}
}

// Check asks Orca once and tells the hub the engines again when Orca's row changed (engines.changed).
func (r *EngineReport) Check(ctx context.Context, peer *rpc.Peer, read func(context.Context) proto.Engine) {
	probe, cancel := context.WithTimeout(ctx, EngineWait)
	e := read(probe)
	cancel()
	if ctx.Err() != nil {
		return // the connection ended meanwhile: what the ask found says nothing about Orca
	}
	r.reportEngines(peer, e)
}

func (r *EngineReport) checkExtras(ctx context.Context, peer *rpc.Peer, extras func() (func(context.Context, string) proto.Engine, bool)) {
	_, on := extras()
	probe, cancel := context.WithTimeout(ctx, EngineWait)
	defer cancel()
	read, _ := extras()
	tern := read(probe, proto.EngineTern)
	read, _ = extras()
	rex := read(probe, proto.EngineRex)
	if _, current := extras(); current == on && ctx.Err() == nil {
		r.reportEngines(peer, tern, rex)
	}
}

func (r *EngineReport) reportEngines(peer *rpc.Peer, rows ...proto.Engine) {
	if list := r.Replace(rows...); list != nil && peer != nil {
		_ = peer.Notify(proto.EventEnginesChanged, proto.EnginesChanged{Engines: list})
	}
}
