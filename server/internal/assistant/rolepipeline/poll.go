package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PollPending reconciles outstanding deliveries and pending recovery operations for each pipeline. Deliveries are
// reconciled even when task facts block automatic nudging so an interrupted start or send still settles.
func PollPending(ctx context.Context, pending map[string]*assistantwire.RolePipeline, now time.Time,
	todoFacts func(id string) (TaskFacts, bool),
	reconcileDelivery func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error,
	reconcileRecovery func(ctx context.Context, id string, now time.Time) error,
	logf func(string, ...any)) {
	for id, p := range pending {
		facts, ok := todoFacts(id)
		if !ok {
			continue
		}
		if p.Delivery == nil && FactsBlockAuto(facts) {
			continue
		}
		if err := reconcileDelivery(ctx, id, p, now); err != nil {
			logf("task %s: check handoff: %v", id, err)
		}
		if HasPendingRecovery(p) {
			if err := reconcileRecovery(ctx, id, now); err != nil {
				logf("task %s: check pending recovery: %v", id, err)
			}
		}
	}
}

// PollPendingTodo is PollPending for managers that resolve their task value on each pass.
func PollPendingTodo[T any](ctx context.Context, pending map[string]*assistantwire.RolePipeline, now time.Time,
	lookup func(string) (T, bool), factsOf func(T) TaskFacts,
	reconcileDelivery func(ctx context.Context, id string, t T, p *assistantwire.RolePipeline, now time.Time) error,
	reconcileRecovery func(ctx context.Context, id string, now time.Time) error, logf func(string, ...any)) {
	for id, p := range pending {
		t, ok := lookup(id)
		if !ok {
			continue
		}
		if p.Delivery == nil && FactsBlockAuto(factsOf(t)) {
			continue
		}
		if err := reconcileDelivery(ctx, id, t, p, now); err != nil {
			logf("task %s: check handoff: %v", id, err)
		}
		if HasPendingRecovery(p) {
			if err := reconcileRecovery(ctx, id, now); err != nil {
				logf("task %s: check pending recovery: %v", id, err)
			}
		}
	}
}

// PollPersonalTurns polls live personal Agent turns for the manager's personal-stage pipelines.
func PollPersonalTurns(ctx context.Context, on, ext bool, ids func(context.Context) ([]string, error), ensure func(context.Context) error,
	open func(string) bool, poll func(context.Context, string), logf func(string, ...any)) {
	if !on || !ext {
		return
	}
	list, err := ids(ctx)
	if err != nil {
		logf("personal stage poll: %v", err)
		return
	}
	if len(list) == 0 || ensure(ctx) != nil {
		return
	}
	for _, id := range list {
		if open(id) && ctx.Err() == nil {
			poll(ctx, id)
		}
	}
}

// DispatchParallelVerify starts one parallel verification stage's seats once per document generation. The start fence
// is keyed by the stage generation so an old in-flight dispatch cannot swallow a retried round's dispatch.
func DispatchParallelVerify(ctx context.Context, todoID string, stageIndex int,
	load func(context.Context) (*assistantwire.RolePipeline, error), logf func(string, ...any),
	tryStart func(ParallelStart) bool, endStart func(ParallelStart),
	dispatch func(context.Context, *assistantwire.RolePipeline)) {
	p, err := load(ctx)
	if err != nil {
		logf("task %s: load verification stage: %v", todoID, err)
		return
	}
	if !ParallelStageActive(p, stageIndex) {
		return
	}
	key := ParallelStart{TodoID: todoID, CreatedAt: p.CreatedAt.UTC(), Stage: stageIndex, Round: p.ReworkRounds,
		Generation: p.Stages[stageIndex].VerifyGeneration}
	if !tryStart(key) {
		return
	}
	defer endStart(key)
	dispatch(ctx, p)
}
