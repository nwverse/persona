package assistant

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pending-review tasks stay in Working (never Needs you) and never push the user. The watch sends the
// task's supervisor one lightweight reminder after 2 hours, and once the configured SLA passes (default
// 24 hours; 0 disables reminders) reminds the main conversation once per round via supervisequeue dedup keys.

const pendingReviewNudgeAfter = supervisequeue.PendingReviewNudgeAfter

func (s *Service) signalPendingReviewNudge(ctx context.Context, t todobook.Todo, agents []proto.Session, lists machineSessions, now time.Time) {
	v := t.Supervision
	if ctx.Err() != nil || v == nil || t.DoneAt != nil || v.StateOf(t) != todobook.ReviewPending {
		return
	}
	if deliveryverify.SuppressAuthBlockedReviewWake(todoDeliveryVerification(t), func() bool { return s.githubAuthReady(ctx) }) {
		return
	}
	cfg := s.settings(ctx)
	slaHours := cfg.todosV2PendingReviewSLAHours()
	since := cardlessSince(t)
	if slaHours <= 0 || since.IsZero() {
		return
	}
	probe := supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReviewNudge}
	var supervisor string
	if lead, handled, _ := s.leaderRoute(probe); handled {
		supervisor = leaderRef(lead.MachineID, lead.SessionID)
	} else {
		supervisor = cmp.Or(s.digestTarget(ctx, cfg, probe), s.effectiveSupervisor(ctx, cfg, t))
	}
	sig, ok := supervisequeue.PlanPendingReviewNudge(t.ID, since, now, slaHours, cfg.Main, supervisor)
	if !ok {
		return
	}
	if a, readable, ok := s.accept.Read(t.ID); !readable {
		return
	} else if ok && !a.Stale(taskFacts(t)) && a.AcceptedAt.IsZero() {
		return
	}
	if !cardlessAgentsReachable(t, lists) || !cardlessWorkersStopped(agents) || s.reporterStopped(ctx, t.Origin) {
		return
	}
	if sig.PendingReviewMain() {
		sig.Detail = fmt.Sprintf("past %dh review threshold; supervisor %s", slaHours, short(sig.Recipient))
	}
	s.signal(sig)
}
