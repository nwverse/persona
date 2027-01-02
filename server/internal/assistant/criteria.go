package assistant

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type criterionReport = assistantwire.CriterionReport

func cleanCriterionReports(reports []criterionReport, doneWhen []string) ([]criterionReport, error) {
	return taskapp.CleanCriterionReports(reports, doneWhen)
}

func (s *Service) recordCriterionReports(ctx context.Context, t todobook.Todo, machine, session string, reports []criterionReport, at time.Time) (string, error) {
	if len(reports) == 0 {
		return "", nil
	}
	if t.Supervision != nil && slices.ContainsFunc(t.Supervision.Criteria, func(c db.TodoCriterion) bool { return c.ReturnPending }) {
		for _, r := range reports {
			if r.Number < 1 || r.Number > len(t.Supervision.Criteria) || !t.Supervision.Criteria[r.Number-1].ReturnPending {
				return "", supervisequeue.InvalidReport(fmt.Errorf("criteria: owner requested rework only on returned entries"))
			}
		}
	}
	var warns []string
	for i := range reports {
		var err error
		if reports[i].Artifacts, err = cleanCriterionArtifactsForSession(t, machine, session, reports[i].Artifacts, s.settings(ctx).PRValidation, &warns); err != nil {
			return "", supervisequeue.InvalidReport(fmt.Errorf("criteria[%d].%w", reports[i].Number, err))
		}
	}
	out, changed, moved, err := s.book().RecordCriterionReports(ctx, t.ID, at, machine, session, reports, t, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err == nil && !changed {
		return "", fmt.Errorf("task or done_when changed: read the current task and report again")
	}
	if err == nil && moved {
		s.progressMade(machine, session, at)
	}
	return taskapp.FormatArtifactWarnings(warns), err
}
