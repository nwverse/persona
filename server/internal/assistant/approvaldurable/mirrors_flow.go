// Persona: layer application

package approvaldurable

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// MirrorProfile is the settings snapshot one mirror decision is made from.
type MirrorProfile interface {
	MirrorValues() (main string, enabled *bool, tools *[]string)
	ConfirmedMain(ctx context.Context) string
}

// MirrorFacts are the root policy/settings/extension/hello facts the mirror
// rules need. The package never reads the Service itself.
type MirrorFacts interface {
	MirrorProfile(ctx context.Context) MirrorProfile
	MirrorAccess(ctx context.Context, ix proto.Interaction) (deniesRead, inAssistant bool)
	MirrorExtension(name string) (known, readOnly bool)
	MirrorSupport(ctx context.Context) (bool, error)
}

// Mirrors owns display-copy eligibility, construction and intent restore for
// approval cards. It holds read-only catalogues and the card book, never the
// authoritative card state.
type Mirrors struct {
	base       platform.Base
	facts      MirrorFacts
	cards      *cardbook.Book
	inboxReads map[string]bool
	phoneReads map[string]bool
	history    time.Duration
}

// NewMirrors assembles the mirror projection.
func NewMirrors(base platform.Base, facts MirrorFacts, cards *cardbook.Book, inboxReads, phoneReads map[string]bool, history time.Duration) Mirrors {
	return Mirrors{
		base:  base,
		facts: facts, cards: cards, inboxReads: inboxReads, phoneReads: phoneReads, history: history,
	}
}

func (m Mirrors) profile(ctx context.Context) MirrorProfile {
	return m.facts.MirrorProfile(ctx)
}

func (m Mirrors) eligible(ctx context.Context, ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission || ix.Private || ix.OwnerProposal || ix.SessionID == "" || ix.MirrorOf != "" {
		return false
	}
	deniesRead, inAssistant := m.facts.MirrorAccess(ctx, ix)
	return MirrorEligible(ix, deniesRead, inAssistant)
}

func (m Mirrors) allowed(ctx context.Context, ix proto.Interaction) bool {
	profile := m.profile(ctx)
	main, enabled, customPtr := profile.MirrorValues()
	_ = main
	name := settings.ApprovalMirrorToolName(ix.ToolName)
	custom := []string(nil)
	hasCustom := customPtr != nil
	if hasCustom {
		custom = settings.CleanApprovalMirrorTools(*customPtr)
	}
	known, readOnly := m.facts.MirrorExtension(name)
	_ = enabled
	return MirrorToolAllowed(name, ix, m.inboxReads, m.phoneReads, custom, hasCustom, known, readOnly)
}

// NonMain reports whether an eligible write card belongs to a non-main
// conversation. New mirrors additionally require the mirror setting and a
// confirmed main machine different from the card's machine.
func (m Mirrors) NonMain(ctx context.Context, ix proto.Interaction) bool {
	if !m.eligible(ctx, ix) || !m.allowed(ctx, ix) {
		return false
	}
	profile := m.profile(ctx)
	main, _, _ := profile.MirrorValues()
	if main == "" || ix.SessionID != main {
		return true
	}
	mainMachine := profile.ConfirmedMain(ctx)
	return mainMachine != "" && ix.MachineID != mainMachine
}

// Main returns the display copy for ix when this hub supports mirrors and the
// current rules allow it.
func (m Mirrors) Main(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool) {
	if !m.eligible(ctx, ix) {
		return proto.Interaction{}, false
	}
	supported, err := m.facts.MirrorSupport(ctx)
	if err != nil || !supported {
		return proto.Interaction{}, false
	}
	profile := m.profile(ctx)
	_, enabled, _ := profile.MirrorValues()
	if !ix.MirrorMain {
		if enabled != nil && !*enabled || !m.NonMain(ctx, ix) {
			return proto.Interaction{}, false
		}
	}
	mainMachine := profile.ConfirmedMain(ctx)
	main, _, _ := profile.MirrorValues()
	if main == "" || mainMachine == "" {
		return proto.Interaction{}, false
	}
	return BuildMirrorInteraction(ix, mainMachine, main), true
}

// Restore reads the persisted mirror intent for an existing pending card.
// When no intent is recorded it returns the original interaction unchanged.
func (m Mirrors) Restore(ctx context.Context, ix proto.Interaction) proto.Interaction {
	if restored, ok := m.RestoreListed(ctx, ix); ok {
		return restored
	}
	return ix
}

// RestoreListed restores intent for a card listed by a native source (Codex).
// It returns the interaction with the recorded MirrorMain/CreatedAt and whether
// a same-occurrence intent was found.
func (m Mirrors) RestoreListed(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool) {
	intent, at, found := RestoreMirrorIntent(ctx, ix, m.history,
		func(id string) (proto.Interaction, bool, bool) {
			v, ok := m.cards.View(id)
			if !ok {
				return proto.Interaction{}, false, false
			}
			cur := v.Ix()
			return cur, true, askround.SameOccurrence(ix, cur)
		}, m.base.Store())
	if !found {
		return ix, false
	}
	ix.MirrorMain, ix.CreatedAt = intent, at
	return ix, true
}

// Pending interleaves authoritative pending cards with their display copies.
func (m Mirrors) Pending(ctx context.Context, pending []proto.Interaction) []proto.Interaction {
	return BuildPendingDisplayInteractions(pending, func(ix proto.Interaction) (proto.Interaction, bool) {
		return m.Main(ctx, ix)
	})
}
