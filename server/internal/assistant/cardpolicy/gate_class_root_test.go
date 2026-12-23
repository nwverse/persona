package cardpolicy_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The source constants of card_layers.go this test names beyond source_categories_root_test.go's.
const (
	cardCaptureSorted        = "capture_sorted"
	cardHealthTellFailed     = "health_tell_failed"
	cardKBHistory            = "kb_history"
	cardKBOutage             = "kb_outage"
	cardMemoryMerge          = platform.CardSourceMemoryMerge
	cardNotifyOwnerAsked     = "notify_owner_asked"
	cardNotifyScheduled      = "notify_scheduled"
	cardNotifyUser           = "notify_user"
	cardOwnerDirection       = "owner_direction"
	cardOwnerInPerson        = "owner_in_person"
	cardOwnerIrreversible    = "owner_irreversible"
	cardOwnerKnows           = "owner_knows"
	cardOwnerMoney           = "owner_money"
	cardRelayRefusal         = "relay_refusal"
	cardScheduleFailed       = "schedule_failed"
	cardScheduleLimitRetry   = "schedule_limit_retry"
	cardScheduleSkipped      = "schedule_skipped"
	cardScheduleStreak       = "schedule_streak"
	cardSettingsDirection    = "settings_direction"
	cardSettingsInPerson     = "settings_in_person"
	cardSettingsIrreversible = "settings_irreversible"
	cardSettingsMoney        = "settings_money"
	cardSettingsOutward      = "settings_outward"
	cardSettingsOwnerKnows   = "settings_owner_knows"
	cardWeeklyReview         = "weekly_review"
)

// rootCardGateClass is the root card_layers.go composition for a plain push at level, with no server override.
func rootCardGateClass(source, level string) assistantwire.PushGateClass {
	return cardpolicy.GateClass(source, cardpolicy.CategoryOf(source), "", false, assistantwire.NotifyPush, level, "")
}

// Verify the root cardGateClass composition across ringing classes (1-6 decisions, category 7 subscribed, P0) vs category-0 silent pushes.
func TestCardGateClassCoversAllCategories(t *testing.T) {
	for _, src := range []string{
		cardSecretForm, cardAgentSecretForm, cardOutboundWrite, cardLeaderNeedsUser,
		cardDecision, cardDecisionDirection, cardDecisionOwnerKnows, cardDecisionOutward, cardDecisionIrreversible,
		cardAskEscalated, cardAskEscalatedDirection, cardAskEscalatedOwnerKnows, cardAskEscalatedOutward, cardAskEscalatedIrreversible,
		cardPlanMoney, cardPlanOutward, cardPlanIrreversible,
		cardHealthTellFailed, cardSettingsDirection, cardSettingsOwnerKnows, cardSettingsOutward,
		cardSettingsMoney, cardSettingsIrreversible, cardSettingsInPerson,
		cardOwnerDirection, cardOwnerKnows, cardOwnerMoney, cardOwnerIrreversible, cardOwnerInPerson, cardOwnerTurnQuestion,
		cardAskUser,
	} {
		if got := rootCardGateClass(src, ""); got != assistantwire.PushGateDecision {
			t.Errorf("cardGateClass(%q) = %q, want %q", src, got, assistantwire.PushGateDecision)
		}
	}
	for _, src := range []string{
		cardTodoRemind, cardHealthWater, cardPageAlert, cardMinutesReady, cardWeeklyReview,
		cardDayRecap, cardBriefFallback, cardAgentDone, cardAgentCardsToOwner,
		cardNotifyScheduled, cardNotifyOwnerAsked, cardExternalReceipt, cardKBOutage, cardLarkUndelivered,
	} {
		if got := rootCardGateClass(src, ""); got != assistantwire.PushGateSubscribed {
			t.Errorf("cardGateClass(%q) = %q, want %q", src, got, assistantwire.PushGateSubscribed)
		}
	}
	if got := rootCardGateClass(cardNotifyUser, assistantwire.LevelP0); got != assistantwire.PushGateUrgent {
		t.Errorf("cardGateClass(notify_user, P0) = %q, want %q", got, assistantwire.PushGateUrgent)
	}
	for _, src := range []string{
		cardNotifyUser, cardMemoryMerge, cardCaptureSorted, cardKBHistory,
		cardTaskFailed, cardRelayRefusal, cardScheduleFailed, cardScheduleSkipped,
		cardScheduleStreak, cardScheduleLimitRetry, cardUntagged,
	} {
		if got := rootCardGateClass(src, assistantwire.LevelP1); got != assistantwire.PushGateSilent {
			t.Errorf("cardGateClass(%q, P1) = %q, want %q", src, got, assistantwire.PushGateSilent)
		}
	}
}
