package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/physicalctx"
)

// PhysicalCtx is the only way to reach logicalPhysical, the raw boundary that sends a call to a logical
// conversation's physical segment (#18578). A plain context.Context does not compile there: a caller has to say on
// what basis it may reach the node, and the three constructors below are the only bases there are. A test
// (TestPhysicalCtxIsTheOnlyRouteToANode) keeps composite literals of PhysicalCtx inside this file, so new code cannot
// mint one that skips the lease or the epoch check.
//
// The zero PhysicalCtx is no basis at all; logicalPhysical refuses it.
//
// physicalLeased: the caller holds a live execution lease at epoch.
// physicalSwitchProtocol: a step of the durable switch protocol, fenced by its conversation_switches row and the
// node's segment fence (check, prepare, retire, restore, close).
// physicalReadOnly: a call that changes nothing a lease guards (history pages, receipts, watches).
// epoch is the logical epoch the call acts at, sent to the node as segment_epoch for its monotonic fence
// (RetiredAtEpoch / MinSegmentEpoch); 0 sends none.
// lease is the execution lease a leased call runs under; its local validity is checked before dispatch.
// physicalMethods is what each basis may call besides a leased call, which may call anything.
// admit checks pc may carry method, returning the context to call with.
// fenceParams adds the node's optional monotonic fence: segment_epoch on the calls a late duplicate could harm.
// A node from before ignores it.
var errNoPhysicalBasis = physicalctx.ErrNoBasis

// switchProtocolPhysical is the PhysicalCtx of a switch-protocol step at epoch (0 when it names none).
func switchProtocolPhysical(ctx context.Context, epoch int64) physicalctx.Ctx {
	return physicalctx.SwitchProtocol(ctx, epoch)
}

// readOnlyPhysical is the PhysicalCtx of a call that changes no execution state.
func readOnlyPhysical(ctx context.Context) physicalctx.Ctx {
	return physicalctx.ReadOnly(ctx)
}

// leasedPhysical is the PhysicalCtx of a call running under a held execution lease; the lease owns the context and
// its epoch fence.
func leasedPhysical(lease *logicalhistory.HeldLease) physicalctx.Ctx {
	return physicalctx.Leased(lease)
}
