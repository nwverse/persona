package assistant

import (
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

type reworkReviewerKey struct{}

// The session list may change while a supervisor fetches it or checks an archived session's stop cause.
func beginResumeReview(reviewer string) todobook.ResumeReview {
	return todobook.NewResumeReview(todobook.WithResumeReviewReviewer(reviewer), todobook.WithResumeReviewListedAt(time.Now()))
}
