package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const firstReplySendID = assistantwire.FirstReplyAnswerAgainID

func (s *Service) missingReply() *missingreply.Component {
	c := missingreply.New(missingreply.NewHost(s, s, missingreply.WithAfterSettle(s.afterSettle), missingreply.WithAppendFeedOnce(s.appendFeedOnce), missingreply.WithHeldBy(s.heldBy), missingreply.WithHistorySource(s.historySource), missingreply.WithQueuedFor(s.queuedFor), missingreply.WithSendParams(s.sendParams), missingreply.WithClaimReply(s.humanSent.claimReply)))
	return c.WithEmptyNudgeSettings(func(ctx context.Context) missingreply.EmptyNudgeSettings {
		return missingreply.ResolveEmptyNudge(s.settings(ctx).EmptyTurnNudge, s.settings(ctx).EmptyTurnNudgeMaxAttempts)
	})
}

func (s *Service) emptyNudgeOwnSettings(a []string) []ownSetting {
	return append([]ownSetting{boolSettingWith(s, settings.EmptyTurnNudgeKey, "assistant-settings_tool.change_empty_turn_nudge", a, func(ctx context.Context) bool { return missingreply.EmptyOn(s.settings(ctx).EmptyTurnNudge) }, func(v *Settings) **bool { return &v.EmptyTurnNudge })}, intOwnSettings(s, a, missingreply.IntNames, missingreply.CatalogKey, missingreply.Bounds, missingreply.Messages, func(v Settings, _ string) int { return missingreply.EmptyMax(v.EmptyTurnNudgeMaxAttempts) }, func(v *Settings, _ string) **int { return &v.EmptyTurnNudgeMaxAttempts })...)
}
