package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

const (
	parkPRReviewAfter = 72 * time.Hour
)

func parkFollowUpSignals(t todobook.Todo, now time.Time) []supervisequeue.Signal {
	p := todobook.TodoParking(t)
	if p != nil && p.AgentWait != nil && p.AgentWait.RefusalPending {
		return []supervisequeue.Signal{{Todo: t.ID, Kind: supervisequeue.SigParkedDue, Key: todobook.ParkKey(p) + supervisequeue.WakeRefusalSuffix}}
	}
	if p == nil || p.Handoff != nil || p.Evidence == nil || p.AgentWait != nil {
		// An Agent-owned wait owns its wake until the condition or timeout. Only parked_due may return it to its
		// supervisor early; ordinary contact and review nagging would recreate the polling pressure this avoids.
		return nil
	}
	var signals []supervisequeue.Signal
	e := p.Evidence
	if c := e.Contact; c != nil && c.Status == "sent" && !c.SentAt.IsZero() && c.Request != "" && parkwatch.SourceURL(c.URL) {
		var after time.Duration
		switch e.Kind {
		case "person_reply":
			after = 24 * time.Hour
		case "merge_review":
			after = 72 * time.Hour
		}
		if after > 0 && !now.Before(c.SentAt.Add(after)) {
			signals = append(signals, supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigParkContactDue, Key: todobook.ParkKey(p),
				Detail: "The recorded request is due for follow-up. Check its receipt and reassess the wait: " + c.URL})
		}
	}
	o := p.ExternalPR
	if o != nil && o.Delivers && o.URL == todobook.ExternalParkPRURL(p) && o.State == "open" && o.HeadOID != "" && // its own PR
		o.CurrentHeadReviewed != nil && !*o.CurrentHeadReviewed && !o.ReadySince.IsZero() &&
		o.CheckedAt.Sub(o.ReadySince) >= parkPRReviewAfter && !now.Before(o.CheckedAt) &&
		now.Sub(o.CheckedAt) <= deployRecheck+time.Minute {
		signals = append(signals, supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigParkPRReviewDue, Key: todobook.ParkKey(p) + "@" + o.HeadOID,
			Detail: fmt.Sprintf("The bound PR is ready and head %s still has no submitted review: %s. Ready on this head since at least %s; checked %s. Reassess the wait.",
				o.HeadOID, o.URL, o.ReadySince.Format(time.RFC3339), o.CheckedAt.Format(time.RFC3339))})
	}
	return signals
}

func parkDueExhausted(p *todobook.TaskReview, now time.Time) bool {
	return p != nil && p.Handoff == nil && !p.DueAt.IsZero() && p.DueResends >= maxParkedDueResends &&
		!now.Before(laterTime(p.DueAt, p.Until).Add(parkedDueResendAfter))
}

// The queue receipt drives retries. This separate timestamp means an input actually reached the supervisor.
func (s *Service) parkedDueDelivered(ctx context.Context, list []supervisequeue.Signal) {
	for _, g := range list {
		if g.Kind != supervisequeue.SigParkedDue {
			continue
		}
		out, _, err := s.book().ParkedDueDelivered(ctx, g.Todo, g.Key, g.RenderedDetail, agentWaitFallbackPrefix, s.supervisionDB(), s.todoDB() != nil)
		if err == nil {
			s.ledgerCommitEffects(ctx, g.Todo, out)
			s.notifyLedgerProgress(out.Progress())
		}
		if err != nil {
			s.logf("task %s: confirm parked reminder delivery: %v", g.Todo, err)
		}
	}
}
