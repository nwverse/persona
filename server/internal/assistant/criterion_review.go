package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func projectCriterionReviews(t *todobook.Todo) {
	if t.Supervision == nil {
		return
	}
	for i, c := range t.Supervision.Criteria {
		t.Supervision.Criteria[i] = todobook.CriterionView(*t, c)
	}
}

// observeCriterionPR adds reference facts without changing delivery roles or the supervision activity clock.
func (s *Service) observeCriterionPR(ctx context.Context, id string, status stages.TodoPRStatus) {
	task, ok := s.book().Now(id)
	if !ok || !slices.ContainsFunc(criterionPRs(task), func(u string) bool { return triageNormalizePRURL(u) == triageNormalizePRURL(status.URL) }) {
		return
	}
	state := assistantwire.CriterionObservedStateReview
	if status.State == "merged" || status.State == "closed" {
		state = assistantwire.CriterionObservedState(status.State)
	} else if status.Conflicts {
		state = "conflicts"
	}
	observation := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: status.URL, CurrentHeadOid: status.HeadOID, ObservedAt: status.CheckedAt.UTC().Format(time.RFC3339Nano), ObservedState: state}
	if err := s.recordCriterionObservation(ctx, id, observation); err != nil {
		s.logf("task %s: criterion observation: %v", id, err)
	}
}

func criterionPRs(t todobook.Todo) []string {
	var urls []string
	observed := map[string]string{}
	if t.Supervision == nil {
		return urls
	}
	for _, c := range t.Supervision.Criteria {
		for _, a := range todobook.CriterionView(t, c).Artifacts {
			if a.Kind == assistantwire.CriterionArtifactKindPr && !slices.Contains(urls, a.URL) {
				urls = append(urls, a.URL)
				observed[a.URL] = a.ObservedAt
			}
		}
	}
	// Goal-only tasks register products on their review rather than a formal criterion ledger.
	if n := len(t.Supervision.Reviews); n > 0 {
		for _, check := range t.Supervision.Reviews[n-1].Checks {
			for _, a := range todobook.ArtifactViews(t, check.Artifacts, &t.Supervision.Reviews[n-1].At) {
				if a.Kind == assistantwire.CriterionArtifactKindPr && !slices.Contains(urls, a.URL) {
					urls = append(urls, a.URL)
					observed[a.URL] = a.ObservedAt
				}
			}
		}
	}
	slices.SortStableFunc(urls, func(a, b string) int { return strings.Compare(observed[a], observed[b]) })
	return urls
}

func (s *Service) refreshServingCriterionBuilds(ctx context.Context) {
	reader, ok := s.hub.(interface {
		ServingBuild(context.Context) (string, error)
	})
	if !ok {
		return
	}
	build, err := reader.ServingBuild(ctx)
	if err != nil || build == "" {
		return
	}
	hub, err := s.runningHubCommit(ctx)
	if err != nil {
		return
	}
	s.observeCriterionDeployment(ctx, build, hub, time.Now().UTC())
}

// Legacy callers can report identity without claiming commit containment.
func (s *Service) observeCriterionBuild(ctx context.Context, build string, at time.Time) {
	s.observeCriterionDeployment(ctx, build, "", at)
}
