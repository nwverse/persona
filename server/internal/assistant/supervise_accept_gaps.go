package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
)

var acceptanceEvidenceHasGap = acceptlanding.EvidenceHasGap

type acceptanceGapDisposition = acceptgap.Disposition

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptgap.NewDisposition(doneWhen, scope, followUpID)
	if followUpID != "" {
		followUp, _ := s.todoNow(followUpID)
		var criteria []string
		if followUp.Supervision != nil {
			criteria = followUp.Supervision.DoneWhen
		}
		d = d.WithFollowUp(followUp.Title, followUp.Notes, criteria...)
	}
	return d
}

// acceptedGapError guards explicit unmet criteria (!check.Met) and structured Closeout
// Missing/Waiting lines so they carry a recorded disposition; Met: true evidence wording is
// advisory only.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	for i, check := range checks {
		if check.Met && acceptanceEvidenceHasGap(check.Evidence) {
			s.logf("task %s: advisory acceptance evidence wording on met check %d: %s", t.ID, i+1, clip(oneLine(check.Evidence), 120))
		}
	}
	return acceptgap.AcceptedGapError(checks, s.acceptanceCloseoutGaps(ctx, t), note, reason, disposition, acceptlanding.DeclinesGap)
}

// acceptanceCloseoutGaps reads active worker agents' attributed latest-turn Closeout Missing
// and Waiting lines. A clipped final report is re-fetched in full so a line past the preview
// limit is still seen.
func (s *Service) acceptanceCloseoutGaps(ctx context.Context, t Todo) []acceptgap.Gap {
	var gaps []acceptgap.Gap
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		answer := ""
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		report := deliveryCloseout(acceptlanding.ReportLabels.Replace(answer))
		if report == "" {
			continue
		}
		if c, _, ok := closeout.Parse(report); ok {
			gaps = append(gaps, acceptgap.CloseoutGaps(c.Missing, c.Waiting)...)
		}
	}
	return gaps
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	return taskapp.CompleteReviewCriteriaError(doneWhen, acceptgap.CompleteCriteria(doneWhen, checks, note, reason, disposition, acceptlanding.DeclinesGap))
}
