package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's row of node.info's engines is kept current while the node is connected (#17037): node.info is asked once,
// when the node connects, and Orca is opened and quit while the node runs, which left every engine picker, the web's
// Orca worktree actions and the clients' "Orca isn't running" notice as they were until the node reconnected. So the
// node asks Orca again every orca.EngineEvery (one status.get on its local socket, or only a look for its metadata
// file when it is not there) and, when the row changed, tells the hub the engines again (engines.changed); the
// manager takes them into the machine and the clients get the machine as on any change.

// engineReport is the engines node.info said last on this connection, updated as Orca and the extra engines change.
// The canonical delta tracker lives in agentexec/termhost/orca.EngineReport.
type engineReport struct {
	orca.EngineReport
	extraKick chan struct{} // the hub's module switch changed
}

// said keeps list as what the hub was told (node.info) and returns it. Kept as a lowercase forwarder for node.go.
func (r *engineReport) said(list []proto.Engine) []proto.Engine { return r.Said(list) }

// watchEngineReports publishes changes in order for as long as the connection lasts.
func (n *Node) watchEngineReports(ctx context.Context) {
	t := time.NewTicker(n.engRep.PollInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n.checkOrcaEngine(ctx)
		case <-n.engRep.extraKick:
			n.checkExtraEngineReport(ctx)
		}
	}
}

// checkOrcaEngine asks Orca once and tells the hub the engines again when Orca's row changed (engines.changed).
func (n *Node) checkOrcaEngine(ctx context.Context) {
	probe, cancel := context.WithTimeout(ctx, orca.EngineWait)
	e := orcaEngine(probe, orcaClient())
	cancel()
	if ctx.Err() != nil {
		return // the connection ended meanwhile: what the ask found says nothing about Orca
	}
	n.reportEngines(e)
}

func (n *Node) checkExtraEngineReport(ctx context.Context) {
	_, on := extraEngines()
	probe, cancel := context.WithTimeout(ctx, orca.EngineWait)
	defer cancel()
	tern, rex := ternEngine(probe), rexEngine(probe)
	if _, current := extraEngines(); current == on && ctx.Err() == nil {
		n.reportEngines(tern, rex)
	}
}

func (n *Node) reportEngines(rows ...proto.Engine) {
	if list := n.engRep.Replace(rows...); list != nil && n.peer != nil {
		_ = n.peer.Notify(proto.EventEnginesChanged, proto.EnginesChanged{Engines: list})
	}
}

// Cross-engine engine_missing reasons (the hub's rpc-errors.engine_<reason>, #17057): Orca-specific reasons live in
// agentexec/termhost/orca.
const (
	engineUnavailable       = "unavailable"
	engineStartFailed       = "start_failed"
	engineResumeUnavailable = "resume_unavailable"
	engineNotEnabled        = "not_enabled"
	engineNone              = "none"
)

// orcaMissing is the refusal of a start Orca could not take, err being why (orcaUnreachable): engine_missing naming
// Orca and what to do on the computer (open it, install it, update it), not herdr's words (#17037). The message is
// the default language's; the hub words it in the reader's by its data (engine, reason: apierr's engine_missing).
// Orca's own error is the detail. Nothing was started or typed.
func orcaMissing(err error) error {
	found, _ := orcaInstalled()
	return orca.EngineMissingError(err, orca.EngineMissingReason(err, found))
}
