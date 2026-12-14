package ownerwait

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Stronger states that are already an owner wait and must not be overwritten by a card-bound ask_user wait.
func StrongerState(state string) bool {
	return state == StateUserCheck || state == StatePendingReview || state == StateNeedsUser
}

// RegisterDecision reports whether a task-bound ask_user card may become the task's owner wait. A stronger
// user_check/pending_review/needs_user state or an existing wait (including a judge-owned one without a card) wins
// rather than being silently replaced. It returns the work timestamp to store: the supervision's last write when set,
// else now, mirroring the original registration.
func RegisterDecision(hasExistingWait bool, state string, updatedAt, now time.Time, interactionID string) (time.Time, bool) {
	if interactionID == "" || hasExistingWait || StrongerState(state) {
		return time.Time{}, false
	}
	if !updatedAt.IsZero() {
		return updatedAt, true
	}
	return now, true
}

// ClipReason normalizes the wait reason to one clipped line.
func ClipReason(reason string) string { return textfmt.Clip(textfmt.OneLine(reason), 200) }

// MatchesAnswer reports whether an answered card is the exact one bound by interactionID and therefore clears the
// wait. Dismissals, cancels and empty/failed resolutions do not clear it (the card may be re-asked or expire into a
// to-do), and a different card never clears this wait.
func MatchesAnswer(boundInteractionID string, ix proto.Interaction, r proto.Resolution) bool {
	if boundInteractionID == "" || ix.ToolName != "ask_user" || ix.ID == "" || boundInteractionID != ix.ID {
		return false
	}
	return !r.Dismiss && !r.Cancel && len(r.Answers) > 0
}

// LiveCardAwaits reports whether a session already has a live owner card (ask_user/approval) or native needs-you
// state. That card is the wait itself, so the 15-minute supervisor follow-up must not re-nag while it is pending.
func LiveCardAwaits(c proto.Session) bool {
	return c.State == proto.StateNeedsYou || c.PendingInteractions > 0
}

// SuppressesRoutine reports whether a review state already hands the outcome to the owner, so a queued routine
// stalled/idle delivery is suppressed. pending_review is included: a signal queued while the state was briefly
// reopened must stay suppressed once the task is back in pending review.
func SuppressesRoutine(state string) bool {
	switch state {
	case StateUserCheck, StatePendingReview, VerdictParked, StateNeedsUser:
		return true
	default:
		return false
	}
}

// CardAnswerWakeKey is the durable signal key raised when the bound card is answered.
func CardAnswerWakeKey(interactionID string) string {
	return "ask-answer@" + strings.TrimSpace(interactionID)
}
