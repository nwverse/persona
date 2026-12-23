package codereview

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// AcceptDisposition is the structured disposition a caller gives task_review(accepted): the
// conclusion outcome, owner verification, linked follow-up deferral, explicit reason or owner
// decision. Fields stay unexported and are built through NewAcceptDisposition.
type AcceptDisposition struct {
	outcome       string
	reason        string
	followUpID    string
	deferredScope string
	coveredByID   string
	ownerDecision string
	userCheck     bool
}

// NewAcceptDisposition builds the structured disposition checked against independent auto-review state.
func NewAcceptDisposition(outcome, reason, followUpID, deferredScope, coveredByID, ownerDecision string, userCheck bool) AcceptDisposition {
	return AcceptDisposition{
		outcome:       strings.TrimSpace(outcome),
		reason:        strings.TrimSpace(reason),
		followUpID:    strings.TrimSpace(followUpID),
		deferredScope: strings.TrimSpace(deferredScope),
		coveredByID:   strings.TrimSpace(coveredByID),
		ownerDecision: strings.TrimSpace(ownerDecision),
		userCheck:     userCheck,
	}
}

func (d AcceptDisposition) cannot() bool { return d.outcome == "cannot" }

func (d AcceptDisposition) ownerOverride() bool { return d.userCheck || d.ownerDecision != "" }

func (d AcceptDisposition) explicitDisposition() bool {
	return d.cannot() || d.userCheck || d.followUpID != "" && d.deferredScope != "" ||
		d.coveredByID != "" || d.reason != "" || d.ownerDecision != ""
}

func acceptReviewBlocking(in assistantwire.AutoReviewViewInput) bool {
	return in.RunState == assistantwire.AutoReviewRunStateBlocking ||
		in.Outcome == assistantwire.AutoReviewOutcomeBlocking ||
		in.Outcome == assistantwire.AutoReviewOutcomeReworkCapReached
}

func acceptReviewFailed(in assistantwire.AutoReviewViewInput) bool {
	if in.Outcome == assistantwire.AutoReviewOutcomeUnavailable {
		return false
	}
	switch in.Outcome {
	case assistantwire.AutoReviewOutcomeFailed, assistantwire.AutoReviewOutcomeTimedOut,
		assistantwire.AutoReviewOutcomeBudgetExceeded, assistantwire.AutoReviewOutcomePermissionBlocked:
		return true
	}
	return in.RunState == assistantwire.AutoReviewRunStateFailed
}

// AcceptQualityRefusal refuses a bare task_review(accepted) that would silently close or cancel
// a started running independent auto-review (StartedAt non-zero), or silently accept a
// current-round blocking or failed auto-review without a structured explicit disposition.
// Disabled, clean, skipped, cancelled, cannot and rework paths pass.
func AcceptQualityRefusal(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int, d AcceptDisposition, fallbackTimeout time.Duration) error {
	if in.RunState == "" && in.Outcome == "" || in.StartedAt.IsZero() {
		return nil
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if in.RunState == assistantwire.AutoReviewRunStateRunning {
		if d.cannot() || d.ownerOverride() {
			return nil
		}
		deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
		elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
		reviewer := cmp.Or(reviewerLabel(in.Launcher, in.Model), "reviewer")
		return fmt.Errorf(
			"cannot accept task %s while independent auto-review is still running (reviewer %s, elapsed %s, deadline %s): "+
				"wait for the review to finish (or use cancelled/rework/needs_user if you need to intervene, accepted with user_check=true to hand verification to the owner, or an explicit owner decision)",
			in.TodoID, reviewer, elapsed, deadline.UTC().Format(time.RFC3339),
		)
	}
	if reviewRound != currentRound || d.explicitDisposition() {
		return nil
	}
	blocking, failed := acceptReviewBlocking(in), acceptReviewFailed(in)
	if !blocking && !failed {
		return nil
	}
	state := "failed"
	if blocking {
		state = "blocking"
	}
	return fmt.Errorf(
		"cannot accept task %s while the current round's independent auto-review is %s (state=%s, outcome=%s): "+
			"review it again, send the work back with rework, escalate needs_user, request owner verification (user_check=true), "+
			"defer to a linked follow-up with deferred_scope and follow_up_todo_id, or record an explicit reason or owner decision explaining acceptance",
		in.TodoID, state, in.RunState, in.Outcome,
	)
}
