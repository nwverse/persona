package larkxdm

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

const reviewTimeout = 12 * time.Second

func (s *Service) reviewModel(ctx context.Context, question, answer string) (reviewDecision, error) {
	if s.review != nil {
		return s.review(ctx, question, answer)
	}
	ctx, cancel := context.WithTimeout(ctx, reviewTimeout)
	defer cancel()
	system := prompts.RenderLarkxDMReview(prompts.LarkxDMReview{Language: "same language as the visitor's question"})
	action, reason, err := s.host.ReviewModel(ctx, system, clipRunes(question, 2000), clipRunes(answer, 3000))
	if err != nil {
		return reviewDecision{}, err
	}
	if !validReviewDecision(action) {
		return reviewDecision{}, errors.New("invalid review action")
	}
	if reason == "" {
		reason = "model_" + action
	}
	return reviewDecision{Action: action, Reason: clipRunes(reason, 80)}, nil
}

// setReviewForTest replaces the model reviewer in focused tests.
func (s *Service) setReviewForTest(fn func(context.Context, string, string) (reviewDecision, error)) {
	s.review = fn
}
