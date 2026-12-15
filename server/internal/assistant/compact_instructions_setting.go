package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/prompts"
)

// compactInstructionsConfig resolves the owner's compact-instruction settings into the prompts render config.
// The upstream default is preserved byte-for-byte: unset mode -> shipped template, unset ceiling -> 4096 bytes.
func (s *Service) compactInstructionsConfig(ctx context.Context) prompts.CompactInstructionsConfig {
	v := s.settings(ctx)
	return prompts.CompactInstructionsConfig{
		Language: answerLanguage(s.hello(ctx).Locale),
		Mode:     settings.NormalizeCompactInstructionsMode(v.CompactInstructionsMode),
		Custom:   v.CompactInstructionsCustom,
		MaxBytes: settings.NormalizeCompactSummaryMaxBytes(v.CompactSummaryMaxBytes),
	}
}

// compactInstructions renders the configured additional compact instruction for a conversation.
func (s *Service) compactInstructions(ctx context.Context) string {
	return prompts.RenderConfiguredCompactInstructions(s.compactInstructionsConfig(ctx))
}
