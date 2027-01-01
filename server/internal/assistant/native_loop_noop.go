package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// nativeLoopNoopEvidence projects a supervised task's progress and criteria onto the ledger's rule. An unsupervised
// task has none: its loop rounds get their receipts.
func nativeLoopNoopEvidence(t Todo, fire proto.Item, reply string) string {
	v := t.Supervision
	if v == nil {
		return ""
	}
	var progress time.Time
	if v.Progress != nil {
		progress = v.Progress.At
	}
	return turns.NativeLoopNoopEvidence(fire, reply, progress, v.Criteria)
}

func (s *Service) nativeLoopNoopSignal(ctx context.Context, t Todo) (supervisequeue.Signal, bool) {
	if t.DoneAt != nil || t.Supervision == nil {
		return supervisequeue.Signal{}, false
	}
	switch t.Supervision.StateOf(t) {
	case reviewClosing, todobook.ReviewNeedsUser, todobook.ReviewUserCheck:
		return supervisequeue.Signal{}, false
	}
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if !turns.LoopNoopStreakActive(ok, e, t.ReopenedAt, func(machine, session string) bool {
		return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.Active() && a.MachineID == machine && a.SessionID == session
		})
	}) {
		return supervisequeue.Signal{}, false
	}
	return supervisequeue.Signal{
		Todo: t.ID, Kind: supervisequeue.SigLoopNoop, Machine: e.Machine, Session: e.Session,
		Key:    "loop-noop@" + e.LoopNoop.Since.UTC().Format(time.RFC3339Nano),
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.native_loop_noop"),
	}, true
}

func (s *Service) signalNativeLoopNoop(ctx context.Context, t Todo) {
	if g, ok := s.nativeLoopNoopSignal(ctx, t); ok {
		s.signal(g)
	}
}

// A later supervisor decision supersedes the round that was already running.
func (s *Service) finishNativeLoopPark(ctx context.Context, t Todo, began time.Time) {
	held := t.Supervision.Parking()
	if held == nil || held.At.After(began) {
		return
	}
	if _, _, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		park := cur.Supervision.Parking()
		return cur.DoneAt == nil && park != nil && park.At.Equal(held.At)
	}, func(v *Supervision) bool {
		if p := v.Parking(); p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
			return false
		}
		v.Waits, v.State = nil, ""
		if v.Round > 0 {
			v.State = todobook.ReviewRework
		}
		return true
	}); err != nil {
		s.logf("task %s: finish a native loop's park: %v", t.ID, err)
	}
}
