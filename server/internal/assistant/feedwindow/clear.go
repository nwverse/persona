package feedwindow

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ClearFloor returns the logical conversation's clear floor timestamp and exclusive wire clear_floor_seq, both
// nil when it has none or the store does not keep logical conversations. Reading it changes nothing: a page and
// every continuation cursor resolve the same durable row, including after a restart.
func ClearFloor(ctx context.Context, store any, machine, conversation string) (*time.Time, *int, error) {
	st, ok := store.(interface {
		LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
	})
	if !ok {
		return nil, nil, nil
	}
	c, err := st.LogicalConversation(ctx, machine, conversation)
	if err != nil || c == nil {
		return nil, nil, err
	}
	return c.ClearFloorAt, c.ClearFloorSeq, nil
}

// ClearFloorAt returns the logical conversation's clear floor timestamp (see ClearFloor).
func ClearFloorAt(ctx context.Context, store any, machine, conversation string) (*time.Time, error) {
	at, _, err := ClearFloor(ctx, store, machine, conversation)
	return at, err
}

// ClearWindow returns ClearFloor together with the persisted feed clear fence (clear epoch
// and highest pre-clear feed causal sequence), so one call supplies every clear boundary.
func ClearWindow(ctx context.Context, store any, machine, conversation string) (*time.Time, *int, int64, int64, error) {
	at, seq, err := ClearFloor(ctx, store, machine, conversation)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	epoch, before, err := ClearFence(ctx, store, conversation)
	return at, seq, epoch, before, err
}
