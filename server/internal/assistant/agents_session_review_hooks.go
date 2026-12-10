package assistant

import "context"

// The independent session review's test entry points: what only the root's integration tests take of the review,
// because they run it through the whole Service (the fleet's fake hub, the cards, the HTTP routes). Production code
// does not call them.

// The book's setting, the prefix of a review's id, the send answer, the delivery mark and the two states a card's
// answer leaves, as the root's tests name them.
const (
	sessionReviewSettingKey     = sessionReviewSetting
	sessionReviewPrefixForTest  = sessionReviewIDPrefix
	sessionReviewSendAnswer     = sessionReviewAnswerSend
	sessionReviewDelivered      = sessionReviewDeliverySent
	sessionReviewStateSent      = sessionReviewSent
	sessionReviewStateDismissed = sessionReviewDismissed
)

// errSessionReviewConflictForTest is what a write that lost to another manager's returns.
var errSessionReviewConflictForTest = errSessionReviewConflict

// sessionReviewDocumentForTest is the book as the store keeps it.
type sessionReviewDocumentForTest = sessionReviewDocument

// sessionReviewForgetLoaded forgets what the book read, as a restart does: the next read loads it from the store again.
func (s *Service) sessionReviewForgetLoaded() {
	b := &s.sessionReviews
	b.mu.Lock()
	b.loaded = false
	b.mu.Unlock()
}

// sessionReviewTakingCount is how many runs a turn end is finishing now.
func (s *Service) sessionReviewTakingCount() int {
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.taking)
}

// sessionReviewAddForTest writes review e into the book, as a start does.
func (s *Service) sessionReviewAddForTest(ctx context.Context, e sessionReview) error {
	return s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		doc.Reviews = append(doc.Reviews, e)
		return nil
	})
}

// sessionReviewFailForTest ends running review run as failed for why.
func (s *Service) sessionReviewFailForTest(ctx context.Context, run sessionReview, why string) {
	s.failSessionReview(ctx, run, why)
}

// sessionReviewFinishForTest ends running review run with the reviewer's reply.
func (s *Service) sessionReviewFinishForTest(ctx context.Context, run sessionReview, reply string) {
	s.finishSessionReview(ctx, run, reply)
}

// sessionReviewFinishAnswerForTest records the owner's answer action to pending review e's card.
func (s *Service) sessionReviewFinishAnswerForTest(ctx context.Context, e sessionReview, action string) error {
	return s.finishSessionReviewAnswer(ctx, e, action)
}

// sessionReviewByIDForTest is review id among reviews.
func sessionReviewByIDForTest(reviews []sessionReview, id string) (sessionReview, bool) {
	return sessionReviewByID(reviews, id)
}

// sessionReviewRunningOnForTest is the review running on machine's session sid among reviews.
func sessionReviewRunningOnForTest(reviews []sessionReview, machine, sid string) (sessionReview, bool) {
	return sessionReviewRunningOn(reviews, machine, sid)
}
