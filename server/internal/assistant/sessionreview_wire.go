package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The independent session review's side of the root package (agents_session_review.go): what it reads of the fleet's
// book (the review cards already published, the waiter of a card being listed), the narrow questions it asks the rest
// of the assistant, and the review ids aside.go makes.

// newSessionReviewUUID is a new session id of the form a reviewer's takes (aside.go's side chat).
func newSessionReviewUUID() string { return codereview.NewUUID() }

// sessionReviewInteractions are the pending review cards; complete is false when the book could not be read, and the
// cards already published are kept rather than withdrawn.
func (s *Service) sessionReviewInteractions(ctx context.Context) ([]proto.Interaction, bool) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		// Keep the cards already published rather than withdrawing a finished result during a store outage.
		s.fleet.mu.Lock()
		var kept []proto.Interaction
		seen := map[string]bool{}
		for _, p := range s.fleet.interactions {
			if p.ix.ToolName == sessionReviewTool {
				kept = append(kept, p.ix)
				seen[p.ix.ID] = true
			}
		}
		s.fleet.mu.Unlock()
		return collectPendingReviewCards(reviews, kept, seen), errors.Is(err, errSessionReviewStore)
	}
	return collectPendingReviewCards(reviews, nil, nil), true
}

// startListedReviewWaiter lists pending review id among the phone's asks and returns the waiter its registration
// closes; errGone when the review is no longer pending or no waiter was made.
func (s *Service) startListedReviewWaiter(ctx context.Context, id string) (*askedOne, error) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	e, ix, err := s.sessionReviewForAnswer(ctx, id)
	if err != nil {
		return nil, err
	}
	if e.State != sessionReviewPending || !time.Now().Before(ix.ExpiresAt) {
		return nil, errGone(id)
	}
	s.reconcilePhoneAsks([]proto.Interaction{ix}, func(string) bool { return false })
	s.fleet.askMu.Lock()
	defer s.fleet.askMu.Unlock()
	q := s.fleet.asked[id]
	if q == nil || q.ready == nil {
		return nil, errGone(id)
	}
	return q, nil
}

// awaitListedSessionReview lists pending review id as a card and waits until the card queue has registered it: the
// registration's error, ctx's when it ends first, or errGone when the review is no longer pending.
func (s *Service) awaitListedSessionReview(ctx context.Context, id string) error {
	q, err := s.startListedReviewWaiter(ctx, id)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-q.ready:
	}
	return q.registrationErr
}

// sessionReviewMachine is the id of the fleet's machine id names; false when the fleet has none.
func (s *Service) sessionReviewMachine(id string) (string, bool) {
	m, ok := s.fleetMachine(id)
	return m.ID, ok
}

// resolveSessionReviewAnswer resolves review card id with r as the owner's answer, remembered, with no standing
// authorization.
func (s *Service) resolveSessionReviewAnswer(ctx context.Context, id string, r proto.Resolution,
	approver *assistantwire.HandoffApprover) error {
	return s.resolveAnswer(ctx, id, r, true, nil, approver)
}

// sessionReviewAnswerRefusal is why a review card refuses r before anything is sent: it takes no edited text and no
// sender, and the card routes answer both errors with 400 (fleet_routes.go).
func (s *Service) sessionReviewAnswerRefusal(r proto.Resolution) error {
	if r.EditedText != "" {
		return errInvalidEditedAnswer
	}
	if r.SelectedSender != "" {
		return errInvalidSenderSelection
	}
	return nil
}
