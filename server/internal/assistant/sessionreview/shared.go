package sessionreview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errCodeReviewUnavailable = errors.New("session review coordinator is unavailable")

// answerRefusal reports why a review card refuses r before anything is sent (it accepts no edited text and no sender).
func answerRefusal(r proto.Resolution) error {
	if r.EditedText != "" {
		return cardanswer.ErrInvalidEditedAnswer
	}
	if r.SelectedSender != "" {
		return cardanswer.ErrInvalidSenderSelection
	}
	return nil
}

func (s *Component) models() *models.Component {
	if s.modelsOf == nil {
		return nil
	}
	return s.modelsOf()
}

func (s *Component) requestLang(ctx context.Context) i18n.Lang {
	if m := s.models(); m != nil {
		return m.RequestCtxLang(ctx)
	}
	return s.host.Lang(ctx)
}

func (s *Component) codeReviewCollaborators() (*codereview.Coordinator, codereview.RunnerHost, bool) {
	if s.codeReviewCoordOf == nil || s.codeReviewHostOf == nil {
		return nil, nil, false
	}
	coord, host := s.codeReviewCoordOf(), s.codeReviewHostOf()
	if coord == nil || host == nil {
		return nil, nil, false
	}
	return coord, host, true
}

func (s *Component) codeReviewCoord() *codereview.Coordinator {
	if s.codeReviewCoordOf == nil {
		return nil
	}
	return s.codeReviewCoordOf()
}

func (s *Component) storeInstalled() bool {
	if s.storeFn != nil {
		return s.storeFn.Load() != nil
	}
	return s.host != nil && s.host.Store() != nil
}

func (s *Component) publishSoon() {
	if s.publishSoonFn != nil {
		s.publishSoonFn()
	}
}

func (s *Component) reviewConfig(ctx context.Context) assistantwire.ReviewConfig {
	return s.host.Hello(ctx).Agents.Review
}

func (s *Component) reviewChange(ctx context.Context, machine, cwd string) (*proto.GitReview, string, error) {
	if s.codeReviewHostOf == nil {
		return nil, "", errCodeReviewUnavailable
	}
	host := s.codeReviewHostOf()
	if host == nil {
		return nil, "", errCodeReviewUnavailable
	}
	return codereview.ReviewChange(ctx, host, machine, cwd, codereview.GitTimeout)
}

func (s *Component) isHiddenReviewerBlocked(machine, sessionID string, c proto.Session) bool {
	if c.Status == proto.StatusBlocked || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
		return true
	}
	return s.host.HasPendingSessionInteraction(machine, sessionID)
}

// What the session review uses of the root package's small helpers, here so it does not reach back for them. Each is a
// copy of the root's (named after it), which keeps its own.

// settingComparer is a store that writes a setting only when its revision is still expected, as the real store does;
// the book writes plainly to a store without it (the root's standing_authorizations.go, standingCASStore).
type settingComparer interface {
	CompareSetting(context.Context, string, int64, any) (bool, error)
}

// errGone is an answer to a card or question that is not there any more (answered, withdrawn, expired): final, the
// hub does not keep it to try again (the root's agents_work_act.go).
func errGone(id string) error {
	return &rpc.Error{Code: assistantwire.CodeGone, Message: "no card or question " + id + " any more"}
}

// errText is err's text, or that the node made none (the root's supervise_autoreview.go).
func errText(err error) string {
	if err == nil {
		return "the node made none"
	}
	return err.Error()
}

// randomHex is n random bytes in hex (the root's service.go).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
