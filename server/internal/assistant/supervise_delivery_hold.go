package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

// An Agent's closeout (or the done judge) can hold a supervised task's delivery for the owner (unblock: user) when
// nothing is up for the owner to answer: often the Agent only announces a later step. currentDelivery reads such a
// hold as the supervisor's (stages.UnblockSupervisor), so it stays out of the owner's Needs you, and deliveryHoldSignal hands
// it to the supervisor once to open a real needs_user decision, park the wait, or send the work on (#13191).

// deliveryHoldSettle: how long an unreviewed owner hold waits for its supervisor's own review before the hub hands it
// over (the same settle as an undecidable needs_user).
var deliveryHoldSettle = decisionSettle

// deliveryHoldSignal: supervised task t's delivery is held for the owner by an Agent or the judge, no review came since,
// and its supervisor was not told yet: the signal that hands it over, once (kept on the hold, so a restart does not
// tell it again; a newer hold after a review is told anew).
func (s *Service) deliveryHoldSignal(ctx context.Context, t todobook.Todo, now time.Time) (supervisequeue.Signal, bool) {
	d := t.Delivery
	if t.DoneAt != nil || !d.Held() || !d.SupervisorTold.IsZero() || now.Sub(d.At) < deliveryHoldSettle {
		return supervisequeue.Signal{}, false
	}
	if c := currentDelivery(t); c == nil || c.Unblock != stages.UnblockSupervisor {
		return supervisequeue.Signal{}, false
	}
	if s.reporterStopped(ctx, t.Origin) {
		return supervisequeue.Signal{}, false // signal would drop it under /stop (#3308): keep it untold until the user speaks
	}
	if !s.markDeliveryHoldTold(ctx, t.ID, d.At, now) {
		return supervisequeue.Signal{}, false
	}
	s.logf("task %s: its delivery waits for the owner with no card: to its supervisor to decide", t.ID)
	return supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigDeliveryHold, Key: "delivery_hold@" + d.At.UTC().Format(time.RFC3339Nano),
		Minutes: int(now.Sub(d.At).Minutes()), Detail: clip(oneLine(d.Gate), 300)}, true
}

// deliveryHoldStands: the hold signal g told is still the supervisor's to decide (checked again before it goes out).
func deliveryHoldStands(t todobook.Todo, g supervisequeue.Signal) bool {
	c := currentDelivery(t)
	return t.DoneAt == nil && t.Delivery != nil && c != nil && c.Unblock == stages.UnblockSupervisor && "delivery_hold@"+t.Delivery.At.UTC().Format(time.RFC3339Nano) == g.Key
}

// deliveryHoldAcceptError refuses accepting task t while a live supervisor-level delivery hold still stands (#32651).
func deliveryHoldAcceptError(t todobook.Todo, outcome string, userCheck, withdraw, leader bool, note, reason string) error {
	if c := currentDelivery(t); (t.DoneAt == nil || t.FollowUpStartFailed()) && outcome != acceptance.OutcomeCannot && !userCheck && !withdraw && t.Delivery != nil && c != nil {
		return supervisepure.DeliveryHoldAcceptErrorFor(t.ID, c.Held(), c.Unblock, c.Gate, !t.Delivery.SupervisorTold.IsZero(), leader, note, reason)
	}
	return nil
}

// markDeliveryHoldTold keeps when task id's hold recorded at was handed to its supervisor; false when it was told
// already, replaced meanwhile, or could not be kept (then it is not told: the next pass tries again).
func (s *Service) markDeliveryHoldTold(ctx context.Context, id string, at, now time.Time) bool {
	return s.stages().MarkHoldTold(ctx, id, at, now, func(st stages.TodoStage) { s.book().ShowDelivery(id, st.Delivery) })
}
