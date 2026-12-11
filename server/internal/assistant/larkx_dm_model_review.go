package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

const larkxDMReviewTimeout = 12 * time.Second

// reviewLarkxDMWithModel asks the configured cheap task model for a structured second opinion. The deterministic
// rules have already run; this cannot expand the context or authorize delivery when it fails.
func (s *Service) reviewLarkxDMWithModel(ctx context.Context, question, answer string) (larkxDMReview, error) {
	if s.larkxDMReview != nil {
		return s.larkxDMReview(ctx, question, answer)
	}
	ctx, cancel := context.WithTimeout(ctx, larkxDMReviewTimeout)
	defer cancel()
	var out struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	system := prompts.RenderLarkxDMReview(prompts.LarkxDMReview{Language: answerLanguage(s.hello(ctx).Locale)})
	user, _ := json.Marshal(map[string]string{"question": clipRunesTo(question, 2000), "answer": clipRunesTo(answer, 3000)})
	if err := s.models().PurposeModel("inbox.triage").JSONMaxNoThinking(ctx, system, string(user), 300, &out); err != nil {
		return larkxDMReview{}, err
	}
	if !validLarkxDMReviewDecision(out.Action) {
		return larkxDMReview{}, errors.New("invalid review action")
	}
	if out.Reason == "" {
		out.Reason = "model_" + out.Action
	}
	return larkxDMReview{Action: out.Action, Reason: clipRunesTo(out.Reason, 80)}, nil
}
