package assist

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SuggestState is the outcome of the item-state part of a suggestion check. The root maps the non-OK values to its
// tool-facing errors, keeping the existing wording and error classes.
type SuggestState = int

const (
	SuggestStateOK SuggestState = iota
	SuggestStateReviewItemRequired
	SuggestStateTodoFromHandoff
	SuggestStateTaskLinkFromHandoff
	SuggestStateStaleTurn
	SuggestStateCannotReply
	SuggestStateFiled
	SuggestStateReportedFiled
	SuggestStateIneligibleTaskLink
	SuggestStateTierRefused
)

// CheckSuggestionState decides whether the item still takes this hand-in for this processing turn. handed says the
// suggestion comes from a conversation the item was handed to; hidden is the ledger view's visibility answer;
// policyApplies includes both the current config and the compiled policy of this hand-in.
func CheckSuggestionState(in SuggestIn, it *record.InboxItem, handed, hidden, policyApplies bool) (SuggestState, string) {
	review := it.ExternalReview != nil
	switch {
	case review && strings.TrimSpace(in.Item) == "":
		return SuggestStateReviewItemRequired, ""
	case handed && !review && in.Kind == record.SuggestTodo:
		return SuggestStateTodoFromHandoff, ""
	case handed && in.TaskLink != nil:
		return SuggestStateTaskLinkFromHandoff, ""
	case superseded(in, it, handed):
		return SuggestStateStaleTurn, ""
	case hidden:
		return SuggestStateCannotReply, ""
	case overtaken(in, it, handed, policyApplies):
		return SuggestStateStaleTurn, ""
	case !handed && (in.Kind != "" || in.Follow != nil || in.TaskLink != nil) && !it.Open():
		return SuggestStateFiled, ""
	}
	if state, why := CheckSuggestionFits(in, it, handed); state != SuggestStateOK {
		return state, why
	}
	if in.Reported != nil && !it.Open() {
		return SuggestStateReportedFiled, ""
	}
	return SuggestStateOK, ""
}

// CheckSuggestionFits reports whether the item takes this kind of hand-in at all: a task link needs an eligible item,
// and the agent tier admits the suggestion's kind, session and working directory.
func CheckSuggestionFits(in SuggestIn, it *record.InboxItem, handed bool) (SuggestState, string) {
	if in.TaskLink != nil && !it.TaskLinkEligible() {
		return SuggestStateIneligibleTaskLink, ""
	}
	if err := inboxautoagent.CheckAgentTierAdmission(it.ResponseTier, in.Kind, in.Text, in.Session, in.Cwd,
		in.Handback, handed, it.ReplyInstruction != nil || record.ChainReplyInstruction(it.Chain) != nil); err != nil {
		return SuggestStateTierRefused, err.Error()
	}
	return SuggestStateOK, ""
}

// superseded reports whether the turn is not the item's any more.
func superseded(in SuggestIn, it *record.InboxItem, handed bool) bool {
	return !handed && (it.Agent == nil || in.ProcessingTurn != it.Agent.ProcessingTurn)
}

// SuggestionSuperseded reports whether the turn is not the item's any more.
func SuggestionSuperseded(in SuggestIn, it *record.InboxItem, handed bool) bool {
	return superseded(in, it, handed)
}

// SuggestionOvertaken reports whether the turn is not the item's any more, or new messages wait that it has not read.
func SuggestionOvertaken(in SuggestIn, it *record.InboxItem, handed, policyApplies bool) bool {
	return overtaken(in, it, handed, policyApplies)
}

// overtaken reports whether the turn is not the item's any more, or new messages wait that it has not read.
func overtaken(in SuggestIn, it *record.InboxItem, handed, policyApplies bool) bool {
	return superseded(in, it, handed) || !handed && inboxreconcile.ShouldRejectSuggestForPendingNewMessages(
		in.Kind, in.Outcome, policyApplies,
		slices.ContainsFunc(it.Agent.Pending, func(n record.InboxNote) bool { return n.Name == prompts.NoteNewMessages }))
}
