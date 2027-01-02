package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// observeCriterionInboxEvents reuses PR details that an Inbox collection already fetched. It never calls a model,
// sends to an Agent, enters delivery/park processing or starts a provider request. A connector without head details
// leaves the evidence unknown rather than guessing from prose; old event replays cannot expire newer proof.
func (s *Service) observeCriterionInboxEvents(ctx context.Context, items []*record.InboxItem) {
	if len(items) == 0 {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	for _, it := range items {
		if it == nil || it.Source != "github" || it.Connector == nil {
			continue
		}
		head := strings.TrimSpace(string(it.Connector.HeadOID))
		if head == "" {
			continue
		}
		url := it.Connector.URL
		if url == "" {
			url = s.firstPRURL(it)
		}
		if url == "" {
			continue
		}
		state := assistantwire.CriterionObservedStateReview
		switch it.Connector.ThreadState {
		case "merged":
			state = assistantwire.CriterionObservedStateMerged
		case "closed":
			state = assistantwire.CriterionObservedStateClosed
		case "open", "":
			if it.Kind == "review_conflict" {
				state = assistantwire.CriterionObservedStateConflicts
			}
		default:
			continue
		}
		observedAt := it.UpdatedAt.UTC()
		if (it.Connector.ThreadState == "merged" || it.Connector.ThreadState == "closed") && it.DoneAt != nil && it.DoneAt.After(observedAt) {
			// Settling a thread copies its terminal PR state without advancing UpdatedAt. The durable DoneAt is the
			// time this terminal move was admitted, so a newer criterion recheck must not filter it as older history.
			observedAt = it.DoneAt.UTC()
		}
		if observedAt.IsZero() {
			observedAt = time.Now().UTC()
		}
		s.observeCriterionInboxPR(ctx, url, head, state, observedAt)
	}
}

func (s *Service) firstPRURL(it *record.InboxItem) string {
	prs, _, _ := s.inboxLinks().Subject(it).TaskURLs(false)
	if len(prs) > 0 {
		return prs[0]
	}
	return ""
}

func (s *Service) observeCriterionInboxPR(ctx context.Context, rawURL, head string, state assistantwire.CriterionObservedState, at time.Time) {
	tasks := s.book().CriterionPRTasks(rawURL, at)
	for _, task := range tasks {
		observation := assistantwire.CriterionArtifact{
			Kind: assistantwire.CriterionArtifactKindPr, URL: rawURL, CurrentHeadOid: head,
			ObservedState: state, ObservedAt: at.Format(time.RFC3339Nano),
		}
		if err := s.recordCriterionObservation(ctx, task.ID, observation); err != nil {
			s.logf("task %s: Inbox criterion observation: %v", task.ID, err)
		}
	}
}
