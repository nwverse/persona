package work

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// CommitReview commits the book review or rehome cancellation inside the completion serialization. It performs only
// the locked write (close or tool section plus rows.Review); the root runs the close pre-effects and publishes the
// returned outcome's ledger, review effects and progress after the lock section returns.
func (s *State) CommitReview(ctx context.Context, in todobook.ReviewInput) (out todobook.ReviewOutcome, err error) {
	if in.Close() != nil {
		out, err = s.commitCloseReview(ctx, in)
	} else {
		out, err = s.commitToolReview(ctx, in)
	}
	return out, err
}

func (s *State) commitCloseReview(ctx context.Context, in todobook.ReviewInput) (todobook.ReviewOutcome, error) {
	// The accepted-close write keeps its original C section in an explicit closure.
	return func() (todobook.ReviewOutcome, error) {
		if in.Close() != nil && in.Close().Accepted() {
			s.completionMu.Lock()
			defer s.completionMu.Unlock()
		}
		return s.commitReviewWrite(ctx, in)
	}()
}

func (s *State) commitToolReview(ctx context.Context, in todobook.ReviewInput) (todobook.ReviewOutcome, error) {
	s.completionMu.Lock()
	defer s.completionMu.Unlock()
	return s.commitReviewWrite(ctx, in)
}

func (s *State) commitReviewWrite(ctx context.Context, in todobook.ReviewInput) (todobook.ReviewOutcome, error) {
	if in.Close() != nil {
		s.cfg.host.RefreshLogical()
	}
	// ReviewInput carries the host, store and write flag: rows.Review handles the native rehome-cancel branch
	// (beginLedger with NeedsWrite and the close commit).
	return s.rows().Review(ctx, in)
}

// AcquireReview takes the per-source review lock and returns its release function.
func (s *State) AcquireReview(id string) func() {
	s.acquireReview(id)
	return func() { s.releaseReview(id) }
}

// acquireReview takes the per-source review/handoff lock using the same blocking count semantics as the root
// cardLocks table.
func (s *State) acquireReview(id string) {
	s.reviewsMu.Lock()
	lock := s.reviews[id]
	if lock == nil {
		lock = &reviewLock{}
		s.reviews[id] = lock
	}
	lock.n++
	s.reviewsMu.Unlock()
	lock.mu.Lock()
}

// releaseReview releases a lock taken by acquireReview and removes its table entry when no holder or waiter remains.
func (s *State) releaseReview(id string) {
	s.reviewsMu.Lock()
	defer s.reviewsMu.Unlock()
	lock := s.reviews[id]
	if lock == nil {
		return
	}
	lock.mu.Unlock()
	lock.n--
	if lock.n == 0 {
		delete(s.reviews, id)
	}
}
