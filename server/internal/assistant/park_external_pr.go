package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

// admitPRWait applies draft/closed admission rules to a new PR-bound wait, not to one on the PR the current park (prior)
// waits on: the PR sweep owns its facts. Provider failures defer to observation; a draft terminal wait gets a warning.
func (s *Service) admitPRWait(ctx context.Context, e *todobook.ParkEvidence, prior *todobook.TaskReview) (string, error) {
	if e == nil || prior != nil && prior.Evidence != nil && prwait.SamePR(prior.Evidence.URL, e.URL) {
		return "", nil
	}
	b := prwait.NewBinding(e.URL, e.Kind, e.PREvent, e.Watch != nil)
	d := prwait.Check(ctx, b, func(c context.Context, repo string, n int) (prwait.Status, error) {
		f, ok := s.forge().(prStatusForge)
		if !ok {
			return prwait.Status{}, errPRWaitForgeUnavailable
		}
		st, err := f.PRStatus(c, repo, n)
		if err != nil {
			s.logf("PR wait admission: %s#%d status unavailable: %v", repo, n, err)
			return prwait.Status{}, err
		}
		return prwait.NewStatus(st.State, st.Draft), nil
	})
	return d.Warn(), prwait.RefusalError(d)
}

var errPRWaitForgeUnavailable = fmt.Errorf("PR status forge unavailable")

const (
	prEventMerged           = prwait.PREventMerged
	prEventTerminalOrReview = prwait.PREventTerminalOrReview
)

func externalParkAcceptsStatus(cur todobook.Todo, held *todobook.TaskReview, status stages.TodoPRStatus) bool {
	source := todobook.ExternalParkPRURL(held)
	if !taskOpen(cur) || source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false
	}
	p := cur.Supervision.Parking()
	if p == nil || !p.At.Equal(held.At) || todobook.ExternalParkPRURL(p) != source ||
		todobook.ParkPREvent(p) != todobook.ParkPREvent(held) ||
		p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
		return false
	}
	if f := todobook.PrFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
		return false
	}
	return true
}

func (s *Service) applyExternalParkPRStatus(ctx context.Context, t todobook.Todo, held *todobook.TaskReview, status stages.TodoPRStatus, delivers, conflictRouted, reviewRouted bool, wake func(supervisequeue.Signal)) (bool, error) {
	source := todobook.ExternalParkPRURL(held)
	if source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false, nil
	}
	observation := todobook.ExternalPRObservation{URL: source, State: status.State, CheckedAt: status.CheckedAt,
		HeadOID: status.HeadOID, Conflicts: status.Conflicts, Delivers: delivers, Review: status.SubmittedReview}
	hint := ""
	if status.State == "closed" { // closed unmerged: name the linked PRs that may continue it (#14049)
		hint = s.closedPRSuccessors(ctx, t, status.URL)
	}
	if t.Supervision.ExternalPRWakeFrom(held, status) {
		wake(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(t.Supervision), Detail: hint})
		return true, nil
	}
	out, changed, _, err := s.book().ObserveParkPR(ctx, t.ID, source, held, observation, status, conflictRouted, reviewRouted, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		return false, err
	}
	if changed && out.Ledger().State == todobook.ReviewPending {
		v := out.Ledger()
		wake(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), Detail: hint})
		return true, nil
	}
	return false, nil
}
