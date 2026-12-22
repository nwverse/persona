package memorybridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
)

const (
	// BriefOK means a provider answered and the sanitized result is returned.
	BriefOK = "ok"
	// BriefDisabled means no capable provider is installed, enabled or known.
	BriefDisabled = "disabled"
	// BriefDegraded means the provider failed or returned an unsupported mode;
	// the caller shows an empty card rather than failing the conversation.
	BriefDegraded = "degraded"
)

const (
	briefMaxForkBytes = 240
	briefMaxBytes     = 1536
	briefBudgetMS     = 4000
)

// Brief reads one topic's current fork from the selected memory source. The
// grant and every returned analogy are checked again at read time; provider
// errors become an empty disabled/degraded outcome, never a chat failure.
func (s *Service) Brief(ctx context.Context, grant SpaceGrant, fork string) (wire.MemoryTensionBriefResult, string, error) {
	var zero wire.MemoryTensionBriefResult
	if !grant.valid || !s.spaceAllowed(ctx, grant.space) {
		return zero, BriefDisabled, ErrSpaceDenied
	}
	domain := wire.MemoryBriefDomainGeneral
	if lifeSpace(grant.space) {
		if !grant.ownerPrivate {
			return zero, BriefDisabled, ErrSpaceDenied
		}
		domain = wire.MemoryBriefDomainLife
	}
	fork = oneLine(fork, briefMaxForkBytes)
	if utf8.RuneCountInString(fork) < 4 {
		return zero, BriefDisabled, ErrInvalidFork
	}
	p := wire.MemoryTensionBriefParams{
		SessionID:           wire.MemoryBriefSessionID(sessionCoordinate(grant.conversationID)),
		Trigger:             wire.MemoryTensionTriggerTopicOpen,
		Domain:              domain,
		Space:               grant.space,
		IsOwnerPrivateSpace: grant.ownerPrivate,
		CurrentFork:         fork,
		MaxBytes:            briefMaxBytes,
		BudgetMs:            briefBudgetMS,
	}
	provider := s.provider()
	if provider == nil {
		return zero, BriefDisabled, nil
	}
	result, err := provider.MemoryTensionBrief(ctx, "", p)
	if err != nil {
		switch {
		case errors.Is(err, extmgr.ErrMemoryProviderMissing),
			errors.Is(err, extmgr.ErrMemoryMethodUndeclared),
			errors.Is(err, extmgr.ErrMemoryMethodUnknown):
			return zero, BriefDisabled, nil
		default:
			s.logf("memory tension brief unavailable: %v", err)
			return zero, BriefDegraded, nil
		}
	}

	switch result.Mode {
	case "off":
		result.Analogies = nil
		return result, BriefDisabled, nil
	case "shadow", "on":
		// Known modes keep their analogies; the product surface decides whether
		// shadow content is shown. The platform still applies source ACL below.
	default:
		result.Analogies = nil
		return result, BriefDegraded, nil
	}

	kept := make([]wire.MemoryTensionBriefAnalogy, 0, len(result.Analogies))
	for _, analogy := range result.Analogies {
		if !s.spaceAllowed(ctx, analogy.OriginSpace) {
			continue
		}
		if strings.EqualFold(analogy.OriginDomain, "life") && !grant.ownerPrivate {
			continue
		}
		// Source handles are opaque. An analogy stays only when a registered
		// authorizer verifies every handle; no prefix is guessed here.
		if !s.sourcesAllowed(ctx, analogy.OriginSpace, analogy.SourceRefs) {
			continue
		}
		kept = append(kept, analogy)
	}
	result.Analogies = kept
	if raw, err := json.Marshal(result); err == nil {
		result.Bytes = len(raw)
	}
	return result, BriefOK, nil
}
