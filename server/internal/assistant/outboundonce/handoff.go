package outboundonce

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// HandoffRequest holds the immutable call inputs for one outbound privacy confirmation check.
type HandoffRequest struct {
	machine        string
	self           string
	targetMachine  string
	targetSession  string
	newDescendant  bool
	desktop        *proto.Session
	tool           string
	text           string
	summary        string
	input          json.RawMessage
	ownerConfirmed bool
	cardSource     string
}

func NewHandoffRequest(machine, self, targetMachine, targetSession string, newDescendant bool, desktop *proto.Session, tool, text, summary string, input json.RawMessage, ownerConfirmed bool, cardSource string) HandoffRequest {
	return HandoffRequest{machine, self, targetMachine, targetSession, newDescendant, desktop, tool, text, summary, input, ownerConfirmed, cardSource}
}

// PrivacyOutcome reports the decision and matched metadata from privacy.Decide so the confirmation
// card explains the exact reason confirmation was required.
type PrivacyOutcome struct {
	allowed           bool
	matchedCategories []string
	infoKnown         bool
}

func NewPrivacyOutcome(allowed bool, matchedCategories []string, infoKnown bool) PrivacyOutcome {
	return PrivacyOutcome{allowed, matchedCategories, infoKnown}
}

// HandoffPorts supplies the live manager state callbacks needed by ConfirmHandoff.
type HandoffPorts struct {
	selfSpace           func() (string, bool)
	spaceDefaultConfirm func(space string) bool
	trackFloor          func(space string) ([]string, bool)
	resolveHome         func() string
	session             func(machine, session string) (proto.Session, bool)
	targetLabel         func(targetMachine, targetSession string) string
	evaluate            func(normalizedText, space string, known bool) PrivacyOutcome
	lang                func() i18n.Lang
	newID               func() string
	ask                 func(ix proto.Interaction) (proto.Resolution, error)
	validAnswer         func(ix proto.Interaction, r proto.Resolution) bool
	logf                func(format string, args ...any)
}

func NewHandoffPorts(
	selfSpace func() (string, bool),
	spaceDefaultConfirm func(string) bool,
	trackFloor func(string) ([]string, bool),
	resolveHome func() string,
	session func(string, string) (proto.Session, bool),
	targetLabel func(string, string) string,
	evaluate func(string, string, bool) PrivacyOutcome,
	lang func() i18n.Lang,
	newID func() string,
	ask func(proto.Interaction) (proto.Resolution, error),
	validAnswer func(proto.Interaction, proto.Resolution) bool,
	logf func(string, ...any),
) HandoffPorts {
	return HandoffPorts{selfSpace, spaceDefaultConfirm, trackFloor, resolveHome, session, targetLabel, evaluate, lang, newID, ask, validAnswer, logf}
}

// ConfirmHandoff runs the complete outbound confirmation flow: owner-confirmed short-circuit,
// unified privacy evaluation, card construction with destination/content/reason details,
// in-flight deduplication, and post-wait live source re-verification.
func (o *Once) ConfirmHandoff(ctx context.Context, req HandoffRequest, p HandoffPorts) (bool, string, error) {
	space, known := p.selfSpace()
	defaultConfirm := p.spaceDefaultConfirm(space)
	if req.ownerConfirmed && req.desktop == nil && known && !defaultConfirm {
		return true, "", nil
	}
	normText := NormalizeOutboundText(req.tool, req.text, req.input)
	outcome := PrivacyOutcome{infoKnown: known}
	if req.desktop == nil {
		outcome = p.evaluate(normText, space, known)
		if outcome.allowed {
			return true, "", nil
		}
	}
	home := req.machine
	if home == "" && req.self != "" {
		home = p.resolveHome()
	}
	wasPresent := false
	if req.self != "" && home != "" {
		_, wasPresent = p.session(home, req.self)
	}
	proposal := NewProposal(req.self, req.tool, req.text, req.summary, req.input, req.desktop)
	return o.ConfirmProposal(ctx, proposal, space, req.cardSource, req.targetMachine, req.targetSession, func() (bool, string, error) {
		l := p.lang()
		floor, _ := p.trackFloor(space)
		details := NewCardDetails(req.tool, p.targetLabel(req.targetMachine, req.targetSession), req.summary, normText, req.input, space, known, defaultConfirm, slices.Contains(floor, "health"), floor, outcome.matchedCategories, outcome.infoKnown)
		reasonToken := ReasonToken(details)
		if p.logf != nil {
			p.logf("confirm outbound: tool=%s reason=%s desktop=%t", req.tool, reasonToken, req.desktop != nil)
		}
		warning := FormatCardSummary(l, details)
		ix := proposal.Permission(p.newID(), home, l, warning, req.desktop != nil && (!known || defaultConfirm))
		if req.desktop == nil && reasonToken != "" {
			ix.Reason = "only_owner_knows: authorize sensitive information across this data boundary (" + reasonToken + ")"
		}
		if c, ok := p.session(home, req.self); ok {
			ix.Cwd = c.Cwd
		}
		r, err := p.ask(ix)
		if err != nil {
			return false, "", err
		}
		if !p.validAnswer(ix, r) {
			return false, r.Outcome(), nil
		}
		if req.self != "" && home != "" {
			if row, present := p.session(home, req.self); present {
				if spacework.SpaceOf(row) != space {
					return false, proto.OutcomeUnanswered, nil
				}
			} else if wasPresent || known {
				return false, proto.OutcomeUnanswered, nil
			}
		}
		return true, r.Outcome(), nil
	})
}
