package assistant

import (
	"context"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// Parks that wait on a GitHub issue (#14050).
//
// A park whose evidence names a GitHub issue (an external event or someone else closing it) used to wait for its date
// even after the issue closed: only PR evidence was watched (externalParkPRURL). The minute PR pass now also reads
// such an issue, at most once per deployRecheck, and a closed one ends the park and wakes its supervisor with a review
// signal, as a terminal PR does. The observation stays on the park's review, so the same park is not woken twice.

// sweepParkIssues reads the issue each open parked task waits on and wakes the supervisor of one whose issue closed.
func (s *Service) sweepParkIssues(ctx context.Context, now time.Time) {
	f, ok := s.forge().(issueStateForge)
	if !ok || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	tasks := s.book().ParkedIssues()
	for _, t := range tasks {
		if ctx.Err() != nil {
			return
		}
		held := t.Supervision.Parking()
		url := todobook.ParkIssueURL(held)
		if o := held.ExternalIssue; o != nil && o.URL == url && now.Sub(o.CheckedAt) < deployRecheck || !s.parkReadDue(t.ID+"|park-issue", now) {
			continue
		}
		m := todobook.CiIssueURL.FindStringSubmatch(url)
		number, _ := strconv.Atoi(m[2])
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		state, err := f.IssueState(cctx, m[1], number)
		cancel()
		if err != nil {
			s.logf("task %s: parked issue %s: %v", t.ID, url, err)
			continue
		}
		s.applyParkIssueState(ctx, t.ID, held, url, state, now)
	}
}

// parkReadDue throttles external reads, including failed ones.
func (s *Service) parkReadDue(key string, now time.Time) bool {
	p := &s.deploy
	p.mu.Lock()
	defer p.mu.Unlock()
	if last, ok := p.seen[key]; ok && now.Sub(last.statusAt) < deployRecheck {
		return false
	}
	if p.seen == nil || len(p.seen) > 2000 {
		p.seen = map[string]prSeen{}
	}
	p.seen[key] = prSeen{statusAt: now}
	return true
}

// applyParkIssueState keeps issue url's state on park held of task id, and ends the park once it is closed.
func (s *Service) applyParkIssueState(ctx context.Context, id string, held *todobook.TaskReview, url, state string, now time.Time) {
	out, changed, err := s.book().ObserveParkIssue(ctx, id, held.At, url, state, now, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		s.logf("task %s: parked issue %s: %v", id, url, err)
		return
	}
	if changed && out.Ledger().State == todobook.ReviewPending {
		v := out.Ledger()
		s.signal(supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigReview, Key: reviewKey(&v), ParkWake: true,
			Detail: "The issue this park waits on is closed: " + url + ". Reassess the task against its criteria."})
	}
}
