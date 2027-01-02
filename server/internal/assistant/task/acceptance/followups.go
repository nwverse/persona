package acceptance

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// FollowUp returns the option's composite follow-up message, if any.
func (a *Ask) FollowUp(idx int) *assistantwire.CompositeBotMessage {
	if a == nil {
		return nil
	}
	return approvaldurable.OptionFollowUpMessage(a.OptionFollowUps, idx)
}

// HasFollowUps reports whether the ask carries selectable follow-up messages.
func (a *Ask) HasFollowUps() bool {
	return a != nil && approvaldurable.HasOptionFollowUps(a.OptionFollowUps)
}

// FollowUpNotice renders the card notice listing the follow-ups.
func (a *Ask) FollowUpNotice(lang i18n.Lang, targetDisplay func(*assistantwire.CompositeBotMessage) string) string {
	if a == nil {
		return ""
	}
	return approvaldurable.FormatCompositeFollowUpCardNotice(lang, len(a.Options), a.OptionFollowUps, targetDisplay)
}

// FollowUpsSection renders the follow-up section of a conclusion.
func (a *Ask) FollowUpsSection(lang i18n.Lang, targetDisplay func(*assistantwire.CompositeBotMessage) string, markdown bool) string {
	if a == nil {
		return ""
	}
	return approvaldurable.FormatCompositeFollowUpsSection(lang, len(a.Options),
		func(i int) string { return a.Options[i].Label }, a.OptionFollowUps, targetDisplay, markdown)
}

// IssueFollowUp mints the one-shot grant for a human-selected follow-up.
// Automatic, default and external decisions never issue one, and neither does
// an ask without a current todo.
func (a *Ask) IssueFollowUp(ctx context.Context, p approvaldurable.IssueFacts, book *approvaldurable.CompositeOneShotBook, todoID, origin, supervisor string, idx int, decisionID string) bool {
	if approvaldurable.CompositeOneShotSuppressed(ctx) || a == nil || a.ByDefault || a.OutsideID != "" || todoID == "" {
		return false
	}
	raw := a.FollowUp(idx)
	if raw == nil {
		return false
	}
	return book.IssueDecision(ctx, p, todoID, origin, supervisor, decisionID, raw)
}
