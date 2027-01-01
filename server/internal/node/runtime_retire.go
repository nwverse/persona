package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

type runtimeRetirement struct {
	n                 *Node
	active            bool
	ExpectedRev       int64
	HasExpectedRev    bool
	ExpectedUpdatedAt time.Time
	LeasedRuntime     *runtimeConn
	LeasedGen         uint64
	HasLease          bool
}

func (guard runtimeRetirement) TryRetire(ctx context.Context, id string, cause proto.StopCause) (handled, done bool, token string, err error) {
	n := guard.n
	if !guard.active {
		h, gen, memRev, _, ok, rerr := n.runtimeCloseTarget(ctx, id, false, nil, 0, false)
		if rerr != nil {
			return true, false, "", rerr
		}
		if ok {
			dctx := runtimeextras.RetireDispatchCtx(ctx, isAgyDesktopSessionID(id), gen, false, memRev)
			done, token, err := n.closeRuntimeWithCauseToken(dctx, h, id, cause)
			return true, done, token, err
		}
		return false, false, "", nil
	} else {
		h, gen, memRev, _, ok, rerr := n.runtimeCloseTarget(ctx, id, true, guard.LeasedRuntime, guard.LeasedGen, guard.HasLease)
		if rerr != nil {
			return true, false, "", rerr
		}
		if !ok {
			if guard.HasLease && !h.hasLiveRow(id) {
				if route, has := sessionexec.RouteFrom(ctx); has {
					return true, false, "", sessionexec.RouteUnavailable(route)
				}
			}
			return true, false, "", sessionexec.Refusal(termflow.NotRetirable, "this runtime session is not retirable", nil)
		}
		done, token, err := n.retireRuntimeGuarded(ctx, h, gen, memRev, id, cause, guard)
		return true, done, token, err
	}
}

// runtimeCloseTarget returns the runtime that owns id when its listed row is closeable and still, without treating a
// runtime's row as a terminal session.
func (n *Node) runtimeCloseTarget(ctx context.Context, id string, reversibleOnly bool, leased *runtimeConn, leasedGen uint64, hasLease bool) (*runtimeConn, uint64, uint64, proto.Session, bool, error) {
	var h *runtimeConn
	var expectGen uint64
	if hasLease {
		h, expectGen = leased, leasedGen
	} else {
		h, expectGen, _, _ = n.runtimes.belongsGen(id)
	}
	if h == nil {
		return nil, 0, 0, proto.Session{}, false, nil
	}
	gen, memRev, err := n.validateDesktopTarget(ctx, id, h, expectGen, true, hasLease, true, true)
	if err != nil {
		return h, 0, 0, proto.Session{}, false, err
	}
	if a, ok := n.agent(id); ok && a.PaneID != "" {
		return nil, 0, 0, proto.Session{}, false, nil
	}
	h.mu.Lock()
	pane := h.panes[id]
	h.mu.Unlock()
	if pane != "" {
		return nil, 0, 0, proto.Session{}, false, nil
	}
	row, ok := h.row(id)
	if !ok || !runtimeextras.RuntimeCloseRowEligible(row, reversibleOnly) || n.isAssistantSession(id) || n.runtimeAssistant(id) {
		return h, gen, memRev, row, false, nil
	}
	return h, gen, memRev, row, true, nil
}

func (n *Node) checkRetireRuntimeIdle(ctx context.Context, id string) error {
	if err := n.stops().CheckAutomaticStop(ctx, id); err != nil {
		return err
	}
	if r := n.starts.get(id); r != nil && r.ended.IsZero() {
		return sessionexec.Refusal(termflow.NotRetirable, "still starting", nil)
	}
	if n.activeAskTable().Active(id) || n.hasPendingInteraction(id) || n.WaitsForInput(id) {
		return sessionexec.Refusal(termflow.NotRetirable, "session has pending interaction or input", nil)
	}
	return nil
}

func (n *Node) retireRuntimeGuarded(ctx context.Context, h *runtimeConn, expectGen, _ uint64, id string, cause proto.StopCause, guard runtimeRetirement) (bool, string, error) {
	if n.switching().UnderWay(id) {
		return false, "", sessionexec.Refusal(termflow.NotRetirable, "still starting", nil)
	}
	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	unwatch := n.execution().Input().WatchArrival(id, rcancel)
	defer unwatch()
	retireErr := func(err error) (bool, string, error) {
		if err != nil && ctx.Err() == nil && rctx.Err() != nil && !runtimeextras.IsRPCError(err) {
			return false, "", sessionexec.Refusal(termflow.NotRetirable, "input is pending or was received within the last 10 minutes", nil)
		}
		return false, "", err
	}
	unlock, err := n.execution().Writes().Enter(rctx, id)
	if err != nil {
		return retireErr(err)
	}
	defer unlock()
	if err := n.checkRetireRuntimeIdle(rctx, id); err != nil {
		return retireErr(err)
	}
	if guard.HasLease {
		if route, has := sessionexec.RouteFrom(ctx); has {
			if rh, targetSID, rgen, ok := n.runtimeForRouteGen(route); !ok || rh != h || targetSID != id || rgen != expectGen {
				return false, "", sessionexec.RouteUnavailable(route)
			}
		}
	}
	if _, _, err := n.validateDesktopTarget(rctx, id, h, expectGen, true, guard.HasLease, true, true); err != nil {
		return retireErr(err)
	}
	h2, gen2, memRev2, row, ok, rerr := n.runtimeCloseTarget(rctx, id, true, guard.LeasedRuntime, guard.LeasedGen, guard.HasLease)
	if rerr != nil {
		return retireErr(rerr)
	}
	if !ok || h2 != h || gen2 != expectGen {
		return false, "", sessionexec.Refusal(termflow.NotRetirable, "this runtime session is not retirable", nil)
	}
	if msg := runtimeextras.RetireRowVersionMismatch(row, guard.HasExpectedRev, guard.ExpectedRev, guard.ExpectedUpdatedAt); msg != "" {
		return false, "", sessionexec.Refusal(termflow.NotRetirable, msg, nil)
	}
	extra := runtimeextras.BuildRetireExtra(guard.HasExpectedRev, guard.ExpectedRev, guard.ExpectedUpdatedAt)
	dctx := runtimeextras.RetireDispatchCtx(rctx, isAgyDesktopSessionID(id), expectGen, guard.HasLease, memRev2)
	closed, token, err := n.closeRuntimeWithCauseToken(dctx, h2, id, cause, extra)
	if err != nil {
		return retireErr(err)
	}
	return closed, token, nil
}

type runtimeRetireCloseKey struct{}

func (n *Node) runtimeClose(ctx context.Context, h *runtimeConn, id string, extra ...map[string]any) (bool, string, error) {
	payload, params, err := runtimeextras.MarshalRetirePayload(id, extra...)
	if err != nil {
		return false, "", err
	}
	dctx := runtimeextras.RuntimeDispatchFrom(ctx)
	gen, memRev, err := n.validateDesktopTarget(ctx, id, h, dctx.Gen(), dctx.HasGen(), dctx.Leased(), true, true)
	if err != nil {
		return false, "", err
	}
	if _, idleRetire := payload["idle_retire"]; idleRetire {
		if err := n.checkRetireRuntimeIdle(ctx, id); err != nil {
			return false, "", err
		}
	}
	dispatchCtx := runtimeextras.RetireDispatchCtx(ctx, isAgyDesktopSessionID(id), gen, dctx.Leased(), memRev)
	callCtx := context.WithValue(dispatchCtx, runtimeRetireCloseKey{}, true)
	res, err, handled := n.runtimeHandle(callCtx, h, "session.close", params)
	if !handled {
		return false, "", sessionexec.Refusal(termflow.NotRetirable, "this runtime session has no close", nil)
	}
	if err != nil {
		return false, "", err
	}
	return true, runtimeextras.RetireResultToken(res), nil
}

func (n *Node) closeRuntimeWithCauseToken(ctx context.Context, h *runtimeConn, id string, cause proto.StopCause, extra ...map[string]any) (closed bool, token string, err error) {
	before := proto.StopUnknown
	if cause == proto.StopUser {
		before = cause
	}
	undo, err := n.runtimeStopCause(ctx, h, id, before, cause == proto.StopUser)
	defer func() {
		if closed {
			_, _ = n.runtimeStopCause(ctx, h, id, cause, false)
		} else if cause == proto.StopUser {
			undo() // it still runs
		} // A failed automatic close leaves unknown, as it did before #45338 and as a terminal's does, not the old cause.
	}()
	if err != nil {
		return false, "", err
	}
	return n.runtimeClose(ctx, h, id, extra...)
}

// runtimeStopCause records runtime close provenance. A session Persona started keeps its session record and the
// durable save/readback path; a runtime-owned session Persona only observes has no record by design, so its cause is
// kept on the connection rather than creating ownership.
//
// undo takes back this one write: the connection and the record each get the cause they had, unless something newer (a
// run, another stop, the runtime's own report) has replaced it there.
func (n *Node) runtimeStopCause(ctx context.Context, h *runtimeConn, id string, cause proto.StopCause, durable bool) (undo func(), err error) {
	dctx := runtimeextras.RuntimeDispatchFrom(ctx)
	closeGen := h.closeGenOf(id)
	connCause, onConn := h.stopCause(id)
	if n.runtimes != nil {
		if !n.runtimes.setStopCauseAtGen(h, id, dctx.Gen(), dctx.HasGen(), cause) {
			return func() {}, nil
		}
	} else {
		h.setStopCause(id, cause)
	}
	var at int64 // the record's version of this write; 0 without a record
	var recordCause proto.StopCause
	undo = func() {
		h.mu.Lock()
		if h.stopCauses[id] == cause && h.closeGen[id] == closeGen { // another close that went through keeps its cause
			if onConn {
				h.stopCauses[id] = connCause
			} else {
				delete(h.stopCauses, id)
			}
		}
		h.mu.Unlock()
		if at != 0 {
			n.state.RestoreStopCause(id, recordCause, cause, at)
		}
	}
	if _, owned := n.state.Get(id); !owned {
		return undo, nil
	}
	wrote := func(v int64, was proto.StopCause) { at, recordCause = v, was }
	if durable && cause == proto.StopUser {
		return undo, n.SaveStopCause(ctx, id, cause, wrote)
	}
	wrote(n.state.Stopped(id, cause))
	return undo, nil
}
