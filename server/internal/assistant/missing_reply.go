package assistant

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// firstReplySendID is an internal ledger key. The first input can be vouched for by the
// hub's start request even though the node intentionally assigns it no client message ID.
const firstReplySendID = assistantwire.FirstMessageIDPrefix + "answer-again"

// missingReply is the root side of the missingreply component (#7891); spawned/start/fleet
// call the component directly. The edges are existing Service method values, so no root
// wrapper method is added per capability.
func (s *Service) missingReply() *missingreply.Component {
	c := missingreply.New(missingreply.NewHost(s, s,
		missingreply.WithAfterSettle(s.afterSettle), missingreply.WithAppendFeedOnce(s.appendFeedOnce),
		missingreply.WithHeldBy(s.heldBy), missingreply.WithHistorySource(s.historySource),
		missingreply.WithQueuedFor(s.queuedFor), missingreply.WithSendParams(s.sendParams),
		missingreply.WithClaimReply(s.humanSent.claimReply)))
	return c.WithEmptyNudgeSettings(func(ctx context.Context) missingreply.EmptyNudgeSettings {
		return missingreply.ResolveEmptyNudge(s.settings(ctx).EmptyTurnNudge, s.settings(ctx).EmptyTurnNudgeMaxAttempts)
	})
}

// emptyNudgeOwnSettings binds the two empty-turn auto-nudge keys to persona_settings; resolution/clamping lives in
// the missingreply component, these are the thin owner-approval/profile edges.
func (s *Service) emptyNudgeOwnSettings(a []string) []ownSetting {
	eff := func(ctx context.Context) missingreply.EmptyNudgeSettings {
		return missingreply.ResolveEmptyNudge(s.settings(ctx).EmptyTurnNudge, s.settings(ctx).EmptyTurnNudgeMaxAttempts)
	}
	card := func(k string) func(i18n.Lang, string, string) string {
		return func(l i18n.Lang, b, x string) string { return i18n.T(l, k, i18n.Args{"before": b, "after": x}) }
	}
	return []ownSetting{
		{Setting: settings.ManagerEntry(settings.EmptyTurnNudgeKey, a),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(eff(ctx).Enabled()), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setBoolSetting(ctx, raw, func(ctx context.Context) bool { return eff(ctx).Enabled() }, "assistant-settings_tool.empty_turn_nudge_unchanged", card("assistant-settings_tool.change_empty_turn_nudge"), func(v *Settings) **bool { return &v.EmptyTurnNudge }, "assistant-settings_tool.empty_turn_nudge_saved")
			}},
		{Setting: settings.ManagerEntry(settings.EmptyTurnNudgeMaxAttemptsKey, a),
			get: func(ctx context.Context) (string, error) { return fmt.Sprint(eff(ctx).MaxAttempts()), nil },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIntSetting(ctx, raw, missingreply.ValidMaxAttempts, "assistant-settings_tool.bad_empty_turn_nudge_max_attempts", eff(ctx).MaxAttempts(), true, "assistant-settings_tool.unchanged_empty_turn_nudge_max_attempts", "assistant-settings_tool.change_empty_turn_nudge_max_attempts", false, func(v *Settings) **int { return &v.EmptyTurnNudgeMaxAttempts }, "assistant-settings_tool.saved_empty_turn_nudge_max_attempts")
			}},
	}
}
