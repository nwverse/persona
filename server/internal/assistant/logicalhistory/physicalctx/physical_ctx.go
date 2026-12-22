// Package physicalctx defines the only bases for a raw call to a logical conversation's physical segment. A plain
// context.Context is not enough: callers must use the switch-protocol, read-only or held-lease constructor.
//
//persona:layer library
package physicalctx

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ctx is the only basis for the raw physical boundary. The zero Ctx is no basis.
type Ctx struct {
	ctx   context.Context
	basis physicalBasis
	// epoch is the logical epoch the call acts at, sent to the node as segment_epoch for its monotonic fence
	// (RetiredAtEpoch / MinSegmentEpoch); 0 sends none.
	epoch int64
	// lease is the execution lease a leased call runs under; its local validity is checked before dispatch.
	lease *logicalhistory.HeldLease
}

type physicalBasis struct{ kind uint8 }

var (
	physicalNoBasis = physicalBasis{}
	// physicalLeased: the caller holds a live execution lease at epoch.
	physicalLeased = physicalBasis{1}
	// physicalSwitchProtocol: a step of the durable switch protocol, fenced by its conversation_switches row and the
	// node's segment fence (check, prepare, retire, restore, close).
	physicalSwitchProtocol = physicalBasis{2}
	// physicalReadOnly: a call that changes nothing a lease guards (history pages, receipts, watches).
	physicalReadOnly = physicalBasis{3}
)

// ErrNoBasis reports a missing or method-forbidden physical-call basis.
var ErrNoBasis = errors.New("logical physical call without a basis")

// SwitchProtocol is the Ctx of a switch-protocol step at epoch (0 when it names none).
func SwitchProtocol(ctx context.Context, epoch int64) Ctx {
	return Ctx{ctx: ctx, basis: physicalSwitchProtocol, epoch: epoch}
}

// ReadOnly is the Ctx of a call that changes no execution state.
func ReadOnly(ctx context.Context) Ctx {
	return Ctx{ctx: ctx, basis: physicalReadOnly}
}

// Leased is the Ctx of a call running under a held execution lease; the lease owns the context and its epoch fence.
func Leased(lease *logicalhistory.HeldLease) Ctx {
	return Ctx{ctx: lease.LeaseCtx(), basis: physicalLeased, epoch: lease.LeaseEpoch(), lease: lease}
}

var physicalMethods = map[physicalBasis]map[string]bool{
	physicalSwitchProtocol: {
		"assistant.segment.check": true, "assistant.segment.prepare": true, "assistant.segment.receipt": true,
		"assistant.segment.retire": true, "assistant.segment.restore": true, "session.close": true,
		"session.watch": true, "session.unwatch": true,
	},
	physicalReadOnly: {
		assistantwire.DeviceSessionItems: true, "session.item": true, "session.image": true, assistantwire.DeviceAssistantHandoff: true,
		"assistant.execution":            true,
		"assistant.segment.turn":         true,
		proto.MethodSessionInputPreviews: true, proto.MethodSessionItemsWindow: true, "assistant.segment.input": true,
		"session.watch": true, "session.unwatch": true,
		assistantwire.DeviceSessionBranches: true, assistantwire.DeviceSessionBranchSubtree: true,
	},
}

// Admit checks pc may carry method, returning the context to call with.
func (pc Ctx) Admit(method string) (context.Context, error) {
	if pc.ctx == nil || pc.basis == physicalNoBasis {
		return nil, ErrNoBasis
	}
	if pc.basis == physicalLeased {
		if pc.lease == nil || !pc.lease.ValidNow() {
			return nil, logicalhistory.ErrLogicalLeaseLost
		}
		if err := context.Cause(pc.ctx); err != nil {
			return nil, err
		}
		return pc.ctx, nil
	}
	if !physicalMethods[pc.basis][method] {
		return nil, ErrNoBasis
	}
	return pc.ctx, nil
}

// FenceParams adds the node's optional monotonic fence: segment_epoch on the calls a late duplicate could harm.
// A node from before ignores it. sendMethod reports whether method starts a conversation turn in the root.
func (pc Ctx) FenceParams(method string, params any, sendMethod func(string) bool) any {
	if pc.epoch <= 0 {
		return params
	}
	if method != "assistant.segment.restore" && method != "assistant.segment.retire" && !sendMethod(method) {
		return params
	}
	p, ok := params.(map[string]any)
	if !ok {
		return params
	}
	if _, set := p["segment_epoch"]; set {
		return params
	}
	out := make(map[string]any, len(p)+1)
	for k, v := range p {
		out[k] = v
	}
	out["segment_epoch"] = pc.epoch
	return out
}
