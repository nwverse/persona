package assistant

// The independent session review's test entry points: what only the root's integration tests take of the review,
// because they run it through the whole Service (the fleet's fake hub, the cards, the HTTP routes). Production code
// does not call them.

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
