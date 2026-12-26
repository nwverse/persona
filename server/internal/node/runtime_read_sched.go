package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
)

// runtimeReadGate aliases runtimereg.ReadGate so node.go keeps its field type
// while the scheduling gate and backfill predicates live in agentexec/runtimereg.
type runtimeReadGate = runtimereg.ReadGate

func (n *Node) enterRuntimeForeground(h *runtimeConn) func() {
	var releaseGlobal, releaseLocal func()
	if n != nil {
		releaseGlobal = n.runtimeBackfillGate.EnterForeground()
	}
	if h != nil {
		releaseLocal = h.readSched.EnterForeground()
	}
	return func() {
		if releaseLocal != nil {
			releaseLocal()
		}
		if releaseGlobal != nil {
			releaseGlobal()
		}
	}
}

func (n *Node) acquireRuntimeBackfill(ctx context.Context, h *runtimeConn) (func(), error) {
	if h == nil {
		if n == nil {
			return func() {}, nil
		}
		return n.runtimeBackfillGate.AcquireBackfill(ctx, runtimereg.NodeBackfillLimit)
	}
	var global *runtimereg.ReadGate
	if n != nil {
		global = &n.runtimeBackfillGate
	}
	return runtimereg.AcquireBackfillPaired(ctx, &h.readSched, runtimereg.RuntimeBackfillLimit, global, runtimereg.NodeBackfillLimit)
}
