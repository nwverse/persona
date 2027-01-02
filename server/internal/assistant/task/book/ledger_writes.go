package book

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const prStatusFreshFor = 15 * time.Minute

const (
	// RespondExplainFirst is the owner's answer that asks for an explanation before deciding.
	RespondExplainFirst = "explain_first"
	wakeRefusalSuffix   = "#wake-refused"
)

func latestReview(v *Supervision) *TaskReview {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	return &v.Reviews[len(v.Reviews)-1]
}

func ParkKey(r *TaskReview) string { return parkwatch.ParkKey(r.At) }

func parkDueKey(r *TaskReview) string {
	return parkwatch.ParkDueKey(r.At, r.DueAt, r.DueResends)
}

func parkDecidedKey(r *TaskReview) string { return "park_decided@" + r.Decided }

func waitForDecision(on string) bool { return parkwatch.WaitForDecision(on) }

func confirmReminder(deliveredAt *time.Time, now time.Time, pending *bool, rendered *string, refusal string) bool {
	return parkwatch.ConfirmReminder(deliveredAt, now, pending, rendered, refusal)
}

func hasResendPrefix(key, prefix string) bool {
	return strings.HasPrefix(key, prefix+"#resend=")
}

func judgeOwnerWaitOnly(t Todo) bool {
	v := t.Supervision
	if t.DoneAt != nil || v == nil || v.State != ReviewNeedsUser || v.Waits == nil {
		return false
	}
	r := latestReview(v)
	return r == nil || r.Verdict != ReviewParked && r.At.Before(v.Waits.At)
}

// This file owns the rules of the supervision-ledger writes.
// Every method below takes immutable facts and typed inputs, acquires W when the
// original boundary did, then reviewWriting and the row lock through ledgerTx.
// Root keeps pre-fetched facts and the post-lock effects returned as LedgerResult.

// ledgerGuard is a detached current-row predicate. It is evaluated inside the same
// write boundary, against the cloned resident row, never the live pointer.
type ledgerGuard func(Todo) bool

func (b *Book) beginLedgerIf(ctx context.Context, id string, at time.Time, sg db.TodoSupervisionGuard, guard ledgerGuard, takeWrite bool, store roundbind.SupervisionStore, persisted bool) (*ledgerTx, bool, error) {
	tx, err := b.beginLedger(ctx, id, at, sg, store, persisted, takeWrite)
	if err != nil {
		return nil, false, err
	}
	if guard != nil && !guard(tx.t) {
		tx.abort()
		return tx, false, nil
	}
	return tx, true, nil
}

// rejectLedger aborts a transaction whose rule did not apply and returns its detached ledger.
func rejectLedger(tx *ledgerTx) LedgerResult {
	out := LedgerResult{ledger: *tx.v}
	tx.abort()
	return out
}

func DeliveryChangeReason(before, after *ReviewDelivery) string {
	if before == nil || after == nil {
		return "delivery"
	}
	bStage, aStage := before.Stage != nil, after.Stage != nil
	var bPR, aPR string
	var bPRs, aPRs []string
	if before.Stage != nil {
		bPR, bPRs = before.Stage.PR, before.Stage.PRs
	}
	if after.Stage != nil {
		aPR, aPRs = after.Stage.PR, after.Stage.PRs
	}
	return taskapp.DeliveryChangeReason(before.CompletionMode, before.Gate, before.DeliverySnapshot, before.DeliveryPRs, before.DeliveryIssues, before.PRHeads, before.RepoRevision, bStage, bPR, bPRs,
		after.CompletionMode, after.Gate, after.DeliverySnapshot, after.DeliveryPRs, after.DeliveryIssues, after.PRHeads, after.RepoRevision, aStage, aPR, aPRs)
}

// RequestAcceptanceRecheck records a delivery recheck request on the current accepted review.
func (b *Book) RequestAcceptanceRecheck(ctx context.Context, id string, at time.Time, current *ReviewDelivery, key string, proofGuard db.TodoReviewGuard, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{Delivery: &proofGuard}
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(cur Todo) bool {
		r := OwnerDeliveryReview(cur.Supervision)
		return cur.DoneAt == nil && r != nil && r.At.Equal(at)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	r := OwnerDeliveryReview(tx.v)
	if r == nil {
		return rejectLedger(tx), false, nil
	}
	if r.DeliveryRecheck != nil && r.DeliveryRecheck.Key == key {
		return rejectLedger(tx), false, nil
	}
	now := tx.at
	r.DeliveryRecheck = &DeliveryRecheck{
		Key:      key,
		At:       now,
		Reason:   DeliveryChangeReason(r.VerifiedDelivery, current),
		Delivery: current.clone(),
	}
	return tx.commitResult()
}

// EnqueueAcceptanceRecheck stamps the queued time once the request key is still current.
func (b *Book) EnqueueAcceptanceRecheck(ctx context.Context, id, key string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		p := PendingDeliveryRecheck(cur.Supervision)
		return cur.DoneAt == nil && p != nil && p.Key == key
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	r := OwnerDeliveryReview(tx.v)
	if r == nil || r.DeliveryRecheck == nil {
		return rejectLedger(tx), false, nil
	}
	if r.DeliveryRecheck.QueuedAt != nil {
		return rejectLedger(tx), false, nil
	}
	next := *r.DeliveryRecheck
	now := tx.at
	next.QueuedAt = &now
	r.DeliveryRecheck = &next
	return tx.commitResult()
}

// AcceptRound moves the owner-check review to accepted.
func (b *Book) AcceptRound(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State != ReviewUserCheck {
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ReviewAccepted
	return tx.commitResult()
}

// EnsureSupervisor assigns the given supervisor when the ledger has none.
func (b *Book) EnsureSupervisor(ctx context.Context, id, supervisor string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.Supervisor != "" {
		return rejectLedger(tx), false, nil
	}
	tx.v.Supervisor = supervisor
	return tx.commitResult()
}

// UserDecided clears the needs_user state after the owner answered.
func (b *Book) UserDecided(ctx context.Context, id string, askedAt time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(askedAt)}
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), sg, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State != ReviewNeedsUser {
		return rejectLedger(tx), false, nil
	}
	if n := len(tx.v.Reviews); n > 0 && tx.v.Reviews[n-1].DecisionKey != "" {
		tx.v.Reviews[n-1].OwnerResponseAt = tx.at
	}
	tx.v.State = ""
	if tx.v.Round > 0 {
		tx.v.State = ReviewRework
	}
	return tx.commitResult()
}

// OwnerCannotAnswer records the owner's response and optionally leaves the waiting state.
func (b *Book) OwnerCannotAnswer(ctx context.Context, id string, askedAt, at time.Time, response string, stays bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(askedAt)}
	tx, err := b.beginLedger(ctx, id, at, sg, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if n := len(tx.v.Reviews); n > 0 && tx.v.Reviews[n-1].Verdict == ReviewNeedsUser {
		r := &tx.v.Reviews[n-1]
		now := tx.at
		r.OwnerResponse, r.OwnerResponseAt = response, now
		r.RestateAt = now
		if r.ParkDelay != nil && r.ParkDelay.ConsumedAt == nil && response != RespondExplainFirst {
			r.ParkDelay.Choice = response
			r.ParkDelay.ConsumedAt = &now
			r.ParkDelay.DidPark = false
		}
	}
	if !stays && tx.v.State == ReviewNeedsUser {
		tx.v.State = ""
		if tx.v.Round > 0 {
			tx.v.State = ReviewRework
		}
	}
	return tx.commitResult()
}

// ReleaseHold marks the supervisor's unasked response review as hold released.
func (b *Book) ReleaseHold(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	n := len(tx.v.Reviews)
	if n == 0 || tx.v.Reviews[n-1].OwnerResponse != OwnerResponseNotAsked || tx.v.Reviews[n-1].HoldReleased {
		return rejectLedger(tx), false, nil
	}
	tx.v.Reviews[n-1].HoldReleased = true
	return tx.commitResult()
}

// DecisionAskHost supplies the current acceptance ask while the ledger write boundary is held.
type DecisionAskHost interface {
	CurrentDecisionAsk(id string) (time.Time, bool)
}

// MarkDecisionRecheck records or clears the owner-facing recheck marker on the current ask review.
// It returns eligible=false when the ledger no longer matches the current ask.
func (b *Book) MarkDecisionRecheck(ctx context.Context, id string, asked, at time.Time, guard db.TodoSupervisionGuard, host DecisionAskHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), guard, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	eligible := true
	n := len(tx.v.Reviews)
	if tx.v.State != ReviewNeedsUser || n == 0 {
		return rejectLedger(tx), false, false, nil
	}
	r := &tx.v.Reviews[n-1]
	askedAt, ok := host.CurrentDecisionAsk(id)
	if !ok {
		eligible = false
		return rejectLedger(tx), false, false, nil
	}
	if r.Verdict != ReviewNeedsUser || !askedAt.Equal(asked) || r.At.After(asked) {
		return rejectLedger(tx), false, false, nil
	}
	changed := r.RecheckAt.IsZero() != at.IsZero()
	if changed {
		r.RecheckAt = at
	}
	if !changed {
		out := rejectLedger(tx)
		return out, false, eligible, nil
	}
	out, err := tx.commitChanged()
	return out, true, eligible, err
}

// UndecidableSignal restates a stale owner decision back to the supervisor.
func (b *Book) UndecidableSignal(ctx context.Context, id string, now time.Time, reviewAt time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	n := len(tx.v.Reviews)
	if tx.v.State != ReviewNeedsUser || n == 0 || !tx.v.Reviews[n-1].At.Equal(reviewAt) || !tx.v.Reviews[n-1].RestateAt.IsZero() {
		return rejectLedger(tx), false, nil
	}
	if tx.t.DoneAt != nil {
		return rejectLedger(tx), false, nil
	}
	tx.v.Reviews[n-1].RestateAt = now.UTC()
	return tx.commitResult()
}

// HandBackAgentDecision moves a handled agent-chat decision back to the supervisor.
func (b *Book) HandBackAgentDecision(ctx context.Context, id string, askedAt time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := latestReview(tx.v)
	if tx.v.State != ReviewNeedsUser || r == nil || r.At.After(askedAt) || r.Verdict != ReviewNeedsUser {
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ReviewPending
	return tx.commitResult()
}

// SettleInboxSpawnedTodos accepts the user_check state after an inbox spawned task was settled.
func (b *Book) SettleInboxSpawnedTodos(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State != ReviewUserCheck {
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ReviewAccepted
	return tx.commitResult()
}

// MigrateOwnerWaits moves a judge-only owner wait back to the supervisor.
func (b *Book) MigrateOwnerWaits(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, judgeOwnerWaitOnly, false, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ""
	if tx.v.Round > 0 {
		tx.v.State = ReviewRework
	}
	return tx.commitResult()
}

// BackfillPlanSupervisors assigns the planning lead when the ledger has no supervisor source.
func (b *Book) BackfillPlanSupervisors(ctx context.Context, id, lead string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.SupervisorSource != "" {
		return rejectLedger(tx), false, nil
	}
	tx.v.Supervisor, tx.v.SupervisorSource = lead, "plan"
	return tx.commitResult()
}

// BackfillScheduledReview marks a matching scheduled-check review as reviewed by the schedule check.
func (b *Book) BackfillScheduledReview(ctx context.Context, id string, reviewAt time.Time, note, verdict string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if n := len(tx.v.Reviews); tx.v.State == ReviewNeedsUser && n > 0 {
		if r := &tx.v.Reviews[n-1]; r.At.Equal(reviewAt) && r.Note == note && r.Verdict == verdict && r.By == "" {
			r.By = roundbind.ReviewByScheduleCheck
			return tx.commitResult()
		}
	}
	return rejectLedger(tx), false, nil
}

// AttachOutboundTodo gives an outbound-originated todo its supervisor and criterion.
func (b *Book) AttachOutboundTodo(ctx context.Context, id, supervisor, criterion string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.Supervisor != "" {
		return rejectLedger(tx), false, nil
	}
	tx.v.Supervisor = supervisor
	tx.v.DoneWhen = []string{criterion}
	return tx.commitResult()
}

// ClearOutboundDecision removes the outward-promise review when it is still the latest.
func (b *Book) ClearOutboundDecision(ctx context.Context, id, replyID string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State != ReviewNeedsUser || len(tx.v.Reviews) == 0 ||
		tx.v.Reviews[len(tx.v.Reviews)-1].Note != "outward-promise:"+replyID {
		return rejectLedger(tx), false, nil
	}
	last := len(tx.v.Reviews) - 1
	decision := tx.v.Reviews[last]
	tx.v.State = decision.OutwardPreviousState
	tx.v.Reviews = tx.v.Reviews[:last]
	if parked := tx.v.Parking(); parked != nil && parked.ParkEndedAt.Equal(decision.At) {
		parked.ParkEndedAt = time.Time{}
	}
	return tx.commitResult()
}

// WatchOutboundCommitments appends an outward-promise owner decision review.
func (b *Book) WatchOutboundCommitments(ctx context.Context, id string, now time.Time, detail, replyID, reason, recommend, cost string, options []DecisionOption, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State == ReviewNeedsUser {
		return rejectLedger(tx), false, nil
	}
	previous := tx.v.State
	tx.v.State = ReviewNeedsUser
	tx.v.Reviews = append(tx.v.Reviews, TaskReview{
		At: now.UTC(), Verdict: ReviewNeedsUser, Round: tx.v.Round, OutwardPreviousState: previous,
		Note:          "outward-promise:" + replyID,
		WhyOwner:      reason,
		Reason:        detail,
		Recommend:     recommend,
		CostOfWaiting: cost,
		Options:       options,
	})
	return tx.commitResult()
}

// AutomaticParksTold records the summary receipt on an automatic park.
func (b *Book) AutomaticParksTold(ctx context.Context, id, key, day, summaryTo string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := tx.v.Parking()
	if r == nil || r.Automatic == nil || key != day+"|"+r.Automatic.Dependency {
		return rejectLedger(tx), false, nil
	}
	r.Automatic.SummaryDay, r.Automatic.SummaryTo = day, summaryTo
	return tx.commitResult()
}

// ParkedDueTold records that a parked_due message was carried.
func (b *Book) ParkedDueTold(ctx context.Context, id, key string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := tx.v.Parking()
	if r == nil || parkDueKey(r) != key {
		return rejectLedger(tx), false, nil
	}
	if !r.DueAt.IsZero() {
		r.DueResends++
	}
	r.DueAt = tx.at
	return tx.commitResult()
}

// ParkDecidedTold stamps all still-un told decided reviews matching the signal key.
func (b *Book) ParkDecidedTold(ctx context.Context, id, key string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := tx.v.DecidedPark()
	if r == nil || parkDecidedKey(r) != key || !r.DecidedTold.IsZero() {
		return rejectLedger(tx), false, nil
	}
	now := tx.at
	for i := range tx.v.Reviews {
		if p := &tx.v.Reviews[i]; p.Verdict == ReviewParked && p.Decided != "" && p.DecidedTold.IsZero() {
			p.DecidedTold = now
		}
	}
	return tx.commitResult()
}

// EndParkOnDecision ends a decision-owned park and returns the changed ledger.
func (b *Book) EndParkOnDecision(ctx context.Context, id string, row db.TodoDecisionRow, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := tx.v.DecisionPark()
	if r == nil || !waitForDecision(r.WaitingOn) ||
		!row.CreatedAt.IsZero() && row.CreatedAt.Before(r.At.Truncate(time.Microsecond)) {
		return rejectLedger(tx), false, nil
	}
	r.Decided = row.ID
	tx.v.State = ""
	if tx.v.Round > 0 {
		tx.v.State = ReviewRework
	}
	return tx.commitResult()
}

// ReconcileLegacyOwnerPriority flips a legacy owner_priority park to needs_user.
func (b *Book) ReconcileLegacyOwnerPriority(ctx context.Context, id string, heldAt time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	r := tx.v.Parking()
	if r == nil || r.WaitingOn != ParkOwnerPriority || !r.At.Equal(heldAt) || r.Decided != "" {
		return rejectLedger(tx), false, nil
	}
	if tx.t.DoneAt != nil {
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ReviewNeedsUser
	return tx.commitResult()
}

// ParkedDueDelivered confirms delivery of a parked_due/agent-wait reminder.
func (b *Book) ParkedDueDelivered(ctx context.Context, id, key string, renderedDetail *string, fallbackPrefix string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := tx.v.Parking()
	changed := false
	if p != nil && p.AgentWait != nil && p.AgentWait.RefusalPending && key == ParkKey(p)+wakeRefusalSuffix {
		p.AgentWait.RefusalPending = false
		changed = true
	} else if p == nil || key != ParkKey(p) && !hasResendPrefix(key, ParkKey(p)) {
		return rejectLedger(tx), false, nil
	} else {
		w := p.AgentWait
		if w != nil && w.Fallback && w.Outcome == AgentWaitTimeout && w.LastError != "" {
			changed = confirmReminder(&p.DueDeliveredAt, tx.at, &w.RefusalPending, renderedDetail, fallbackPrefix+w.LastError)
		} else {
			changed = confirmReminder(&p.DueDeliveredAt, tx.at, nil, nil, "")
		}
	}
	if !changed {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// FinishNativeLoopPark ends a native-loop park unless the park is watch-backed.
func (b *Book) FinishNativeLoopPark(ctx context.Context, id string, heldAt time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		park := cur.Supervision.Parking()
		return cur.DoneAt == nil && park != nil && park.At.Equal(heldAt)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	if p := tx.v.Parking(); p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
		return rejectLedger(tx), false, nil
	}
	tx.v.Waits, tx.v.State = nil, ""
	if tx.v.Round > 0 {
		tx.v.State = ReviewRework
	}
	return tx.commitResult()
}

// MoveMainSupervisor moves the supervisor when it is the departing main conversation, or empty on a row whose
// origin is that conversation. It returns whether the moved task was pending review.
func (b *Book) MoveMainSupervisor(ctx context.Context, t Todo, from, to string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, t.ID, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	if !(tx.v.Supervisor == from || tx.v.Supervisor == "" && t.Origin == from) {
		return rejectLedger(tx), false, false, nil
	}
	tx.v.Supervisor = to
	pending := tx.v.StateOf(t) == ReviewPending
	out, err := tx.commitChanged()
	return out, true, pending, err
}

// TransferTask reassigns an open task to lead, optionally requiring its current supervisor. It returns the
// current row copy and the supervisor that blocked the move.
func (b *Book) TransferTask(ctx context.Context, id, direction, lead, requireSupervisor string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, string, Todo, error) {
	sg := db.TodoSupervisionGuard{DirectionID: &direction}
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(live Todo) bool {
		return !live.ClosedForGood()
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, "", Todo{}, err
	}
	if !ok {
		// Guard rejection returns the current detached row for the caller's precondition handling.
		return LedgerResult{ledger: *tx.v}, false, "", tx.t, nil
	}
	cur := tx.t
	current := tx.v.Supervisor
	if current == "" {
		current = cur.Origin
	}
	if requireSupervisor != "" && current != requireSupervisor {
		return rejectLedger(tx), false, current, cur, nil
	}
	if tx.v.Supervisor == lead && tx.v.SupervisorSource == "explicit" {
		if cur.DirectionStored && cur.DirectionID == direction {
			return rejectLedger(tx), false, "", cur, nil
		}
	} else {
		tx.v.AssignSupervisor(lead)
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, "", cur, err
	}
	return out, true, "", cur, nil
}

// TransferDirectionSupervision moves direction-held supervision from oldID to newID and reports whether the task
// was pending review afterwards.
func (b *Book) TransferDirectionSupervision(ctx context.Context, id, oldID, newID string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	direction := newID
	sg := db.TodoSupervisionGuard{DirectionID: &direction}
	var pending bool
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(live Todo) bool {
		return !live.ClosedForGood() && !live.Cancelled()
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	if !ok {
		return rejectLedger(tx), false, false, nil
	}
	cur := tx.t
	if tx.v.Supervisor != oldID && !(tx.v.Supervisor == "" && cur.Origin == oldID) {
		return rejectLedger(tx), false, false, nil
	}
	tx.v.AssignSupervisor(newID)
	pending = tx.v.StateOf(cur) == ReviewPending
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	return out, true, pending, nil
}

// WaitForWriters is the barrier the direction claim snapshot uses: it waits for
// any in-flight writing sequence without handing the lock to the caller.
func (b *Book) WaitForWriters() {
	b.writing.Lock()
	b.writing.Unlock()
}

// handOverSide is the shared ledger move for a gone side conversation.
func (b *Book) handOverSide(ctx context.Context, id, side, to string, review bool, at time.Time, t Todo, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, time.Time, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	tx, ok, err := b.beginLedgerIf(ctx, id, at, db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return !cur.ClosedForGood() && (!review || cur.DoneAt == nil)
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, time.Time{}, err
	}
	if !ok {
		return rejectLedger(tx), false, tx.priorAt, nil
	}
	if tx.v.Supervisor != side || review && tx.v.StateOf(tx.t) != ReviewPending {
		return rejectLedger(tx), false, tx.priorAt, nil
	}
	since := tx.v.UpdatedAt
	tx.v.AssignSupervisor(to)
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, since, err
	}
	return out, true, since, nil
}

// HandOverSideTask moves a task supervised by a gone side conversation to the main follow-up.
func (b *Book) HandOverSideTask(ctx context.Context, id, side, to string, t Todo, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	out, changed, _, err := b.handOverSide(ctx, id, side, to, false, time.Time{}, t, store, persisted)
	return out, changed, err
}

// HandOverReview moves a pending review from a side conversation to the main one and returns the prior update time.
func (b *Book) HandOverReview(ctx context.Context, id, side, to string, now time.Time, t Todo, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, time.Time, error) {
	return b.handOverSide(ctx, id, side, to, true, now, t, store, persisted)
}

// ParkCloseoutHost supplies the external park-target and investigation gate checks at the locked boundary.
type ParkCloseoutHost interface {
	CheckParkCloseout(ctx context.Context, cur Todo, evidence *ParkEvidence) error
}

func SameTaskRuntime(a, b Todo) bool {
	return a.Phase == b.Phase && a.RuntimeObservedWait == b.RuntimeObservedWait &&
		a.RuntimeAt.Equal(b.RuntimeAt) && taskapp.SameTaskWait(a.WaitState, b.WaitState) &&
		stages.SameBlock(a.RuntimeBlock, b.RuntimeBlock)
}

// ParkCloseout records the automatic closeout park after rechecking the current row and external target.
func (b *Book) ParkCloseout(ctx context.Context, id, dependency string, now time.Time, p Parked, prWait bool, pre Todo, turn string, host ParkCloseoutHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		if hostErr := host.CheckParkCloseout(ctx, cur, p.Evidence); hostErr != nil {
			return false
		}
		return true
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, false, err
		}
		return rejectLedger(tx), false, false, nil
	}
	cur := tx.t
	v := tx.v
	if cur.DoneAt != nil ||
		(v.StateOf(cur) != "" && v.StateOf(cur) != ReviewRework) || v.Waits != nil ||
		!v.UpdatedAt.Equal(pre.Supervision.UpdatedAt) ||
		!SameTaskRuntime(cur, pre) ||
		cur.PRURL != pre.PRURL || !slices.Equal(cur.PRs, pre.PRs) ||
		!sameAgents(cur.Agents, pre.Agents) {
		return rejectLedger(tx), false, false, nil
	}
	if prWait {
		fact := PrFacts(cur, p.Evidence.URL)
		if fact == nil || fact.State != "open" || fact.Draft || fact.Conflicts ||
			fact.CheckedAt.After(now) || now.Sub(fact.CheckedAt) > prStatusFreshFor ||
			dependency != AutomaticDependency(p)+"|"+fact.HeadOID+"|"+fact.Review+"|"+fact.Checks {
			return rejectLedger(tx), false, false, nil
		}
	}
	a := AutomaticPark{Dependency: dependency, Turn: turn, Count: 1, FirstAt: now.UTC()}
	parked := false
	if prev := LastAutomatic(v); prev != nil && prev.Dependency == dependency {
		a = *prev
		if prev.Turn != turn {
			a.Count = min(3, a.Count+1)
		}
		a.Turn = turn
		if a.Count >= 3 || prev.Turn == turn {
			changed := prev.Turn != turn
			v.Reviews[len(v.Reviews)-1].Automatic = &a
			if !changed {
				return rejectLedger(tx), false, false, nil
			}
			out, changed, err := tx.commitResult() // counted, and left to the supervisor: not parked again
			return out, changed, false, err
		}
	}
	v.State, v.Waits = ReviewParked, nil
	v.Reviews = append(v.Reviews, TaskReview{
		At: now.UTC(), Verdict: ReviewParked, By: "closeout",
		Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn, Parks: a.Count,
		Evidence: p.Evidence, Automatic: &a, WaitReading: v.CaptureParkReading(p, nil),
	})
	parked = true
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	return out, true, parked, nil
}

func sameAgents(a, b []TodoAgent) bool {
	return slices.EqualFunc(a, b, func(x, y TodoAgent) bool {
		return x.MachineID == y.MachineID && x.SessionID == y.SessionID &&
			(x.ReleasedAt == nil) == (y.ReleasedAt == nil) && (x.DismissedAt == nil) == (y.DismissedAt == nil)
	})
}

func AutomaticDependency(p Parked) string {
	e := p.Evidence
	parts := []string{e.Kind, e.URL}
	if e.Kind == ParkExternalEvent && e.URL == "" {
		parts = append(parts, e.Target)
	}
	if e.Contact != nil {
		parts = append(parts, strings.ToLower(e.Target), e.Contact.URL)
	}
	if e.Kind == "date" {
		parts = append(parts, p.Until.Format(time.RFC3339Nano))
	}
	b, _ := json.Marshal(parts)
	return string(b)
}

func LastAutomatic(v *Supervision) *AutomaticPark {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	return v.Reviews[len(v.Reviews)-1].Automatic
}

func PendingParkDelay(v *Supervision) (*TaskReview, *ParkDelayState) {
	if v == nil || v.State != ReviewNeedsUser || len(v.Reviews) == 0 {
		return nil, nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.Verdict != ReviewNeedsUser || r.ParkDelay == nil || r.ParkDelay.ConsumedAt != nil {
		return nil, nil
	}
	return r, r.ParkDelay
}

// DecideParkDelay consumes a park-delay consent option and either appends the park or resumes the work.
func (b *Book) DecideParkDelay(ctx context.Context, id string, reviewAt, askedAt, at time.Time, agree bool, choice string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(askedAt)}
	tx, ok, err := b.beginLedgerIf(ctx, id, at, sg, func(cur Todo) bool {
		cr, cp := PendingParkDelay(cur.Supervision)
		return cr != nil && cr.At.Equal(reviewAt) && cp != nil
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	cr, cp := PendingParkDelay(tx.v)
	if cr == nil || !cr.At.Equal(reviewAt) || cp == nil {
		return rejectLedger(tx), false, nil
	}
	now := at
	if agree {
		park := Parked{Reason: cp.Reason, Until: cp.Until, WaitingOn: cp.WaitingOn, Evidence: cp.Evidence.Clone()}
		reading := &ParkWaitReading{Blocker: parkwatch.NormalizeBlocker(park.Reason), Kind: park.Evidence.Kind,
			Target: strings.TrimSpace(park.Evidence.Target), Count: 1}
		pr := TaskReview{At: now, Verdict: ReviewParked, Reason: park.Reason, Until: park.Until,
			WaitingOn: park.WaitingOn, Parks: 1, WaitReading: reading, Evidence: park.Evidence.Clone()}
		if pr.Evidence != nil {
			pr.Evidence.RecordedBy = cp.Supervisor
			if pr.Evidence.WakeOn != nil {
				pr.Evidence.WakeOn.After(tx.v.LastParkWakeOn())
			}
		}
		tx.v.Reviews = append(tx.v.Reviews, pr)
		tx.v.State = ReviewParked
		cr = &tx.v.Reviews[len(tx.v.Reviews)-2]
	} else {
		tx.v.State = ""
		if tx.v.Round > 0 {
			tx.v.State = ReviewRework
		}
	}
	cr.ParkDelay.Choice = choice
	cr.ParkDelay.ConsumedAt = &now
	cr.ParkDelay.DidPark = agree
	return tx.commitResult()
}

// ForwardDeploymentSkipToWait records that a skipped deployment wait now expects the agent's turn.
func (b *Book) ForwardDeploymentSkipToWait(ctx context.Context, id string, heldAt time.Time, worker *AgentWaitState, failure string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil && !cur.Cancelled() && !cur.AgentAborted(worker.Machine, worker.Session)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	cur := tx.v.Parking()
	if cur == nil || !cur.At.Equal(heldAt) || cur.AgentWait == nil || cur.AgentWait.Identity() != worker.Identity() ||
		cur.AgentWait.Outcome != "" || !cur.DeployObservation.CheckedAt.IsZero() {
		return rejectLedger(tx), false, nil
	}
	cur.AgentWait.Outcome = AgentWaitDeploySkipped
	cur.AgentWait.Failure = failure
	return tx.commitResult()
}

// ObserveDeployment records a verified deployment observation on the matching park and returns the new ledger.
func (b *Book) ObserveDeployment(ctx context.Context, id string, heldAt time.Time, d ParkDeployment, o ParkDeploymentObservation, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := tx.v.Parking()
	current, bound := ParkedDeployment(p)
	cur := tx.t
	if !bound || !taskOpenSup2(cur) || current != d || p == nil || !p.At.Equal(heldAt) ||
		o.CheckedAt.Before(p.At) ||
		!d.Local() && (p.WatchStopped || !p.Until.IsZero() && !o.CheckedAt.Before(p.Until)) {
		return rejectLedger(tx), false, nil
	}
	p.DeployObservation = o
	tx.v.State = ReviewPending
	return tx.commitResult()
}

func taskOpenSup2(t Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

// ObserveParkPR records an external PR observation on the matching park and reports whether it should wake review.
func (b *Book) ObserveParkPR(ctx context.Context, id, source string, held *TaskReview, observation ExternalPRObservation, status stages.TodoPRStatus, conflictRouted, reviewRouted bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	p := tx.v.Parking()
	cur := tx.t
	if !taskOpenSup2(cur) || p == nil || !p.At.Equal(held.At) || ExternalParkPRURL(p) != source ||
		ParkPREvent(p) != ParkPREvent(held) ||
		p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
		return rejectLedger(tx), false, false, nil
	}
	if f := PrFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
		return rejectLedger(tx), false, false, nil
	}
	if status.State == "open" && !status.Draft && status.HeadOID != "" && status.CurrentHeadReviewed != nil {
		observation.CurrentHeadReviewed = status.CurrentHeadReviewed
		observation.ReadySince = status.CheckedAt
		if prev := p.ExternalPR; prev != nil && prev.HeadOID == observation.HeadOID && !prev.ReadySince.IsZero() {
			observation.ReadySince = prev.ReadySince
		}
	}
	p.ExternalPR = &observation
	woke := observation.WakesWithoutRouted(p, conflictRouted, reviewRouted)
	if woke {
		tx.v.State = ReviewPending
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	return out, true, woke, nil
}

// ObserveParkIssue records an external issue state on the matching park.
func (b *Book) ObserveParkIssue(ctx context.Context, id string, heldAt time.Time, url, state string, at time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := tx.v.Parking()
	cur := tx.t
	if !taskOpenSup2(cur) || p == nil || !p.At.Equal(heldAt) || ParkIssueURL(p) != url {
		return rejectLedger(tx), false, nil
	}
	p.ExternalIssue = &ExternalIssueObservation{URL: url, State: state, CheckedAt: at.UTC()}
	if state == "closed" {
		tx.v.State = ReviewPending
	}
	return tx.commitResult()
}

// ObserveParkReply records a matching Lark person reply on the park and ends the wait.
func (b *Book) ObserveParkReply(ctx context.Context, id string, heldAt time.Time, o connectorwire.LarkReplyObservation, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := tx.v.Parking()
	cur := tx.t
	if cur.DoneAt != nil || p == nil || !p.At.Equal(heldAt) || !ParkReplyMatches(p, o) {
		return rejectLedger(tx), false, nil
	}
	receipt := o
	p.Reply = &receipt
	tx.v.State = ReviewPending
	return tx.commitResult()
}

func ParkReplyMatches(p *TaskReview, o connectorwire.LarkReplyObservation) bool {
	if p == nil || p.WaitingOn != ParkSomeoneElse || p.Evidence == nil || p.Evidence.Kind != "person_reply" || p.Evidence.Contact == nil {
		return false
	}
	c := p.Evidence.Contact
	return schedule.LarkReplyMatches(p.At, c.URL, c.Status, c.SentAt, p.Evidence.Reply, p.Reply != nil, o, time.Now())
}

// WakeParkReply records the delivered wake-on reply set and returns the wake detail.
func (b *Book) WakeParkReply(ctx context.Context, id string, parkedAt time.Time, read *schedule.TaskWakeOn, woke *schedule.TaskWakeReplies, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, string, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, "", err
	}
	p := tx.v.Parking()
	cur := tx.t
	if cur.DoneAt != nil || p == nil || p.WaitingOn != ParkSomeoneElse || !p.At.Equal(parkedAt) ||
		p.Evidence == nil || !p.Evidence.WakeOn.SameWait(read) {
		return rejectLedger(tx), false, "", nil
	}
	w := p.Evidence.WakeOn.Clone()
	w.RecordWoke(woke)
	p.Evidence.WakeOn = w
	tx.v.State = ReviewPending
	detail := schedule.ParkWakeDetail(w)
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, "", err
	}
	return out, true, detail, nil
}

const (
	// NextActorExternal: a park waits for somebody outside.
	NextActorExternal = "external"
)

// ReconcileUndispatchedWait records the agentless external wait park or clears a stale state.
func (b *Book) ReconcileUndispatchedWait(ctx context.Context, id string, now time.Time, pre Todo, deadline time.Time, supervisor string, eligible bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, now, db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.UpdatedAt.Equal(pre.UpdatedAt) && cur.DoneAt == nil && len(cur.Agents) == len(pre.Agents) &&
			cur.WaitingKind == pre.WaitingKind && cur.WaitingOn == pre.WaitingOn && slices.Equal(cur.After, pre.After) &&
			cur.Supervision.StateOf(cur) == pre.Supervision.StateOf(pre) &&
			SupervisorOf(cur) == SupervisorOf(pre)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	if p := tx.v.Parking(); p != nil && p.By != statestore.UndispatchedWaitReviewBy {
		return rejectLedger(tx), false, nil
	}
	if !eligible {
		tx.v.State = ""
		return tx.commitResult()
	}
	if tx.v.State != "" && tx.v.State != ReviewParked {
		return rejectLedger(tx), false, nil
	}
	if tx.v.Supervisor == "" {
		tx.v.Supervisor, tx.v.SupervisorSource = supervisor, "explicit"
	}
	tx.v.State = ReviewParked
	tx.v.Reviews = append(tx.v.Reviews, TaskReview{At: now.UTC(), Verdict: ReviewParked, By: statestore.UndispatchedWaitReviewBy,
		Reason: pre.WaitingOn, Until: deadline.UTC(), WaitingOn: ParkExternalEvent, Parks: 1,
		Evidence: &ParkEvidence{Kind: ParkExternalEvent, Target: pre.WaitingOn, Wake: "Recheck the external result", NextActor: NextActorExternal}})
	return tx.commitResult()
}

// RecordCriterionReports applies agent criterion reports after rechecking the session binding and done_when.
func (b *Book) RecordCriterionReports(ctx context.Context, id string, at time.Time, machine, session string, reports []assistantwire.CriterionReport, pre Todo, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	cur, ok := b.LoadedTaskOf(machine, session)
	if !ok || cur.ID != id || cur.DoneAt != nil ||
		!slices.Equal(tx.v.DoneWhen, pre.Supervision.DoneWhen) {
		return rejectLedger(tx), false, false, nil
	}
	v := tx.v
	v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	if slices.ContainsFunc(v.Criteria, func(c db.TodoCriterion) bool { return c.ReturnPending }) {
		for _, r := range reports {
			if !v.Criteria[r.Number-1].ReturnPending {
				return rejectLedger(tx), false, false, nil
			}
		}
	}
	moved := false
	for _, r := range reports {
		text := v.DoneWhen[r.Number-1]
		if old := v.Criteria[r.Number-1]; old.State != string(r.State) || old.Evidence != r.Evidence || !slices.Equal(old.Artifacts, r.Artifacts) {
			moved = true
		}
		v.Criteria[r.Number-1] = db.TodoCriterion{Criterion: text, State: string(r.State), Evidence: r.Evidence, Artifacts: slices.Clone(r.Artifacts),
			At: &at, By: "agent:" + machine + "/" + session, ReturnPending: v.Criteria[r.Number-1].ReturnPending, ReturnReason: v.Criteria[r.Number-1].ReturnReason}
		if len(r.Artifacts) > 0 {
			v.Criteria[r.Number-1].EvidenceAt = &at
		}
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	return out, true, moved, nil
}

// AdoptAgentFor assigns the adopted agent's supervisor and completion contract.
func (b *Book) AdoptAgentFor(ctx context.Context, id, supervisor, source string, doneWhen []string, expect int, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	tx.v.Supervisor, tx.v.DoneWhen, tx.v.ExpectMinutes = supervisor, taskapp.CleanDoneWhen(doneWhen), max(0, min(expect, 24*60))
	if source != "" && !tx.v.Assigned() {
		tx.v.SupervisorSource = source
	}
	return tx.commitResult()
}

// ApplyReportQuiet applies a bounded quiet declaration from a worker report.
func (b *Book) ApplyReportQuiet(ctx context.Context, id, untilRaw string, quietNow time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	cur := stallpolicy.QuietFromPointers(tx.v.QuietUntil, tx.v.QuietSince)
	r := stallpolicy.ApplyReport(stallpolicy.NewReportInput(true, untilRaw, quietNow, cur))
	if !r.Apply() {
		return rejectLedger(tx), false, nil
	}
	if r.Clear() {
		if tx.v.QuietUntil == nil {
			return rejectLedger(tx), false, nil
		}
		tx.v.QuietUntil = nil
		return tx.commitResult()
	}
	st := r.State()
	if tx.v.QuietUntil != nil && tx.v.QuietUntil.Equal(st.Until()) && tx.v.QuietSince != nil && tx.v.QuietSince.Equal(st.Since()) {
		return rejectLedger(tx), false, nil
	}
	u, sc := st.Until(), st.Since()
	tx.v.QuietUntil, tx.v.QuietSince = &u, &sc
	return tx.commitResult()
}

// ReportSignalHost supplies root acceptance and pending-question facts at the locked report boundary.
type ReportSignalHost interface {
	ReportDecisionPending(id string, t Todo) bool
	ReportOwnerQuestionPending(id string) bool
}

// RecordReportSignal retires a stale owner wait when a done report supersedes it.
func (b *Book) RecordReportSignal(ctx context.Context, id, machine, session string, pre Todo, now time.Time, host ReportSignalHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, taskapp.MaxTime(now, pre.Supervision.UpdatedAt), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	cur := tx.t
	if cur.Phase == assistantwire.TaskPhaseWaiting ||
		TaskRepositoryAgentLinkedAt(cur, machine, session).IsZero() ||
		SpawnedCaller(cur, machine, session) ||
		host.ReportDecisionPending(cur.ID, cur) ||
		host.ReportOwnerQuestionPending(cur.ID) {
		return rejectLedger(tx), false, nil
	}
	w, work := tx.v.Waits, tx.v.OwnerSessionWork(machine, session)
	if w == nil || work == nil || tx.v.UpdatedAt.After(pre.Supervision.UpdatedAt) ||
		!taskapp.DoneSupersedesOwnerWait(tx.v.State, w.InteractionID, w.At, work.AssignedAt, tx.v.FollowedUpAt, now) {
		return rejectLedger(tx), false, nil
	}
	tx.v.Waits = nil
	return tx.commitResult()
}

func SpawnedCaller(t Todo, machine, session string) bool {
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == session && a.Active() && a.Source == sourceSpawned {
			return true
		}
	}
	return false
}

// InvestigationWriteHost supplies root session, permission and gap facts inside the locked finding write.
type InvestigationWriteHost interface {
	ActiveSessionTodoID(machine, session string) string
	AllowedFindingReview(cur Todo) bool
	ValidateFindingsSupplement(cur Todo) error
	ReviewFindingGaps(ctx context.Context, cur Todo, v *Supervision, submitted []RecordedFinding, checks []ReviewCheck) error
	InvestigationTransitionError(ctx context.Context, cur Todo, v *Supervision) error
}

// RecordInvestigationFindings stores one worker report and returns the new version and any blocking error.
func (b *Book) RecordInvestigationFindings(ctx context.Context, id string, now time.Time, worker SessionRef, in []InvestigationFinding, readonly bool, host InvestigationWriteHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, uint64, error, error) {
	var blocked error
	tx, ok, err := b.beginLedgerIf(ctx, id, now, db.TodoSupervisionGuard{}, func(cur Todo) bool {
		if cur.ClosedForGood() || host.ActiveSessionTodoID(worker.MachineID, worker.SessionID) != cur.ID {
			blocked = errFindingOwner
			return false
		}
		return true
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, 0, nil, err
	}
	if !ok {
		return rejectLedger(tx), 0, blocked, nil
	}
	v := tx.v
	if v.Investigation == nil && readonly {
		v.Investigation = &InvestigationFindings{Required: true, Items: []RecordedFinding{}}
	}
	if v.Investigation == nil {
		if len(in) == 0 {
			return rejectLedger(tx), 0, nil, nil
		}
		blocked = supervisequeue.ErrFindingsRequireOptIn
		return rejectLedger(tx), 0, blocked, nil
	}
	r := v.Investigation
	current := tx.t
	if !r.ReportedAt.IsZero() && now.Before(r.ReportedAt) {
		blocked = errNewerReport
		return rejectLedger(tx), 0, blocked, nil
	}
	version := r.Version
	changed := !r.Current(current, v) || r.Worker != worker
	for _, f := range in {
		i := slices.IndexFunc(r.Items, func(item RecordedFinding) bool { return item.ID == f.ID })
		if i >= 0 && r.Items[i].InvestigationFinding == f {
			continue
		}
		next := RecordedFinding{InvestigationFinding: f, ReportedAt: now.UTC()}
		if i >= 0 {
			next.BindingVersion = r.Items[i].BindingVersion + 1
			r.Items[i] = next
		} else {
			r.Items = append(r.Items, next)
		}
		changed = true
	}
	if len(r.Items) > MaxInvestigationFindings {
		blocked = fmt.Errorf("this report already holds %d investigation findings", MaxInvestigationFindings)
		return rejectLedger(tx), version, blocked, nil
	}
	if !changed {
		return rejectLedger(tx), version, blocked, nil
	}
	version++
	r.RestartAt = time.Time{}
	r.Version, r.Round, r.ReportedAt, r.Worker, r.Stale = version, v.Round, now.UTC(), worker, false
	if len(r.Items) == 0 {
		r.Confirmed = version
		r.Items = []RecordedFinding{}
	}
	v.Investigation = r
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, 0, nil, err
	}
	return out, version, blocked, nil
}

// RecordCloseoutRejection appends a closeout rejection record.
func (b *Book) RecordCloseoutRejection(ctx context.Context, id string, now time.Time, reason string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, now, db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.Investigation == nil {
		tx.v.Investigation = &InvestigationFindings{Rejections: &closeoutgate.Rejection{}}
	} else if tx.v.Investigation.Rejections == nil {
		tx.v.Investigation.Rejections = &closeoutgate.Rejection{}
	}
	tx.v.Investigation.Rejections.Record(reason, now)
	return tx.commitResult()
}

// SweepCloseoutRejectionReminders marks the current rejection reminder as reminded.
func (b *Book) SweepCloseoutRejectionReminders(ctx context.Context, id string, lastAt, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, now, db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.Investigation == nil || tx.v.Investigation.Rejections == nil {
		return rejectLedger(tx), false, nil
	}
	changed := tx.v.Investigation.Rejections.MarkRemindedIfCurrent(lastAt, now)
	if !changed {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// MaxInvestigationFindings is how many findings one report may hold.
const MaxInvestigationFindings = 30

var (
	errFindingOwner = errors.New("the task is no longer open for this reporting Agent")
	errNewerReport  = errors.New("a newer investigation report is already recorded")
)

// SameActiveAgents says whether two readings of a to-do name the same links.
func SameActiveAgents(a, b []TodoAgent) bool {
	return slices.EqualFunc(a, b, func(x, y TodoAgent) bool {
		return x.MachineID == y.MachineID && x.SessionID == y.SessionID && x.LinkedAt.Equal(y.LinkedAt)
	})
}

// SupplementInvestigationFindings replaces the report after revalidating the current supervisor and workers.
func (b *Book) SupplementInvestigationFindings(ctx context.Context, id string, at time.Time, findings []InvestigationFinding, cleanReason string, checked []TodoAgent, host InvestigationWriteHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error, bool) {
	var problem error
	tx, ok, err := b.beginLedgerIf(ctx, id, at, db.TodoSupervisionGuard{}, func(cur Todo) bool {
		if !host.AllowedFindingReview(cur) {
			problem = errors.New("only the current supervisor may review the findings")
			return false
		}
		if err := host.ValidateFindingsSupplement(cur); err != nil {
			problem = err
			return false
		}
		if !SameActiveAgents(activeTodoAgentsSup2(cur), checked) {
			problem = errors.New("task workers changed while supplementing findings; review it again")
			return false
		}
		return true
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, err, false
	}
	if !ok {
		return rejectLedger(tx), false, problem, false
	}
	now := at
	items := make([]RecordedFinding, 0, len(findings))
	for _, f := range findings {
		items = append(items, RecordedFinding{InvestigationFinding: f, ReportedAt: now})
	}
	confirmed := uint64(0)
	if len(items) == 0 {
		confirmed = 1
	}
	var rejections *closeoutgate.Rejection
	required := tx.v.Investigation != nil && tx.v.Investigation.Required
	if tx.v.Investigation != nil {
		rejections = tx.v.Investigation.Rejections
	}
	tx.v.Investigation = &InvestigationFindings{Version: 1, Confirmed: confirmed, Round: tx.v.Round, Required: required,
		SupervisorRecorded: true, ChannelUnavailableReason: cleanReason, ReportedAt: now, Items: items, Rejections: rejections}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, err, false
	}
	return out, true, nil, true
}

// investigationReviewResult carries the detached review outcomes root needs after the commit boundary.
type investigationReviewResult struct {
	Commit     LedgerResult
	BoundNotes []string
	Current    Todo
	Report     *InvestigationFindings
	Problem    error
}

// ReviewInvestigationFindings applies a supervisor disposition review.
func (b *Book) ReviewInvestigationFindings(ctx context.Context, id string, at time.Time, in *FindingReview, checks []ReviewCheck, allowStale bool, checkedAgents []TodoAgent, reviewer string, host InvestigationWriteHost, store roundbind.SupervisionStore, persisted bool) (investigationReviewResult, error) {
	tx, err := b.beginLedger(ctx, id, at, db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return investigationReviewResult{}, err
	}
	var problem error
	current := tx.t
	if !host.AllowedFindingReview(current) {
		problem = errors.New("only the current supervisor may review the findings")
		tx.abort()
		return investigationReviewResult{Current: current, Problem: problem}, nil
	}
	var boundNotes []string
	var report *InvestigationFindings
	if in == nil {
		report = tx.v.Investigation
		tx.abort()
		return investigationReviewResult{Commit: LedgerResult{ledger: *tx.v}, Current: current, Report: report}, nil
	}
	canReviewStale := current.HasStaleInvestigationReport() ||
		(allowStale && SameActiveAgents(activeTodoAgentsSup2(current), checkedAgents))
	if problem = tx.v.Investigation.Review(current, tx.v, *in, canReviewStale); problem != nil {
		tx.abort()
		return investigationReviewResult{Commit: LedgerResult{ledger: *tx.v}, Current: current, Problem: problem, Report: tx.v.Investigation}, nil
	}
	for i := range tx.v.Investigation.Items {
		f := &tx.v.Investigation.Items[i]
		if f.Disposition.Done == "" {
			continue
		}
		contradiction := slices.ContainsFunc(checks, func(c ReviewCheck) bool { return sameCriterionSup2(c.Criterion, f.Next) && !c.Met })
		plan := closeoutgate.PlanDoneScopeForClosed(taskapp.FindingDoneWhenHas(tx.v.DoneWhen, f.Next), closeoutgate.CapacityAvailable(len(tx.v.DoneWhen)), current.DoneAt != nil, contradiction)
		if plan.Skip() {
			continue
		}
		if plan.MarkScoped() {
			f.Disposition.DoneScoped = true
			continue
		}
		if plan.AppendCriterion() {
			tx.v.DoneWhen = append(tx.v.DoneWhen, f.Next)
			boundNotes = append(boundNotes, f.Next)
		}
		tx.v.ApplyChecks([]ReviewCheck{{Criterion: f.Next, Met: true, Evidence: f.Disposition.Done}}, at, "supervisor:"+reviewer)
	}
	submitted := make([]RecordedFinding, 0, len(in.Dispositions))
	for _, d := range in.Dispositions {
		if i := slices.IndexFunc(tx.v.Investigation.Items, func(x RecordedFinding) bool { return x.ID == d.ID }); i >= 0 && strings.TrimSpace(d.WaitTarget) == "" {
			submitted = append(submitted, tx.v.Investigation.Items[i])
		}
	}
	if gaps := host.ReviewFindingGaps(ctx, current, tx.v, submitted, checks); gaps != nil {
		problem = gaps
		tx.abort()
		return investigationReviewResult{Commit: LedgerResult{ledger: *tx.v}, Current: current, Problem: problem, Report: tx.v.Investigation}, nil
	}
	if current.DoneAt != nil {
		if err := host.InvestigationTransitionError(ctx, current, tx.v); err != nil {
			problem = err
			tx.abort()
			return investigationReviewResult{Commit: LedgerResult{ledger: *tx.v}, Current: current, Problem: problem, Report: tx.v.Investigation}, nil
		}
	}
	if tx.v.Investigation.Rejections != nil {
		tx.v.Investigation.Rejections.NoteAction(at)
	}
	out, err := tx.commitChanged()
	if err != nil {
		return investigationReviewResult{}, err
	}
	return investigationReviewResult{Commit: out, BoundNotes: boundNotes, Current: current, Report: tx.v.Investigation}, nil
}

func activeTodoAgentsSup2(t Todo) []TodoAgent {
	var out []TodoAgent
	for _, a := range t.Agents {
		if a.Active() {
			out = append(out, a)
		}
	}
	return out
}

func sameCriterionSup2(a, b string) bool { return taskapp.SameCriterion(a, b) }

// TellJudgedHost supplies root closure and pending-question facts at the judged boundary.
type TellJudgedHost interface {
	ClosedSince(id string, work time.Time) bool
	PendingOwnerQuestion(id string) bool
}

// TellJudged records the pending review state after a done judgment.
func (b *Book) TellJudged(ctx context.Context, id, key, judgedText, unavailReason string, work time.Time, run *db.TodoRun, host TellJudgedHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	sg := db.TodoSupervisionGuard{Run: run}
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), sg, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	p := tx.v.Parking()
	if p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
		return rejectLedger(tx), false, true, nil
	}
	if host.ClosedSince(id, work) || ReviewClosedSince(tx.v, work) {
		return rejectLedger(tx), true, false, nil
	}
	if taskapp.OwnerDecisionHeld(tx.v.State) || tx.v.Waits != nil &&
		(tx.v.Waits.InteractionID != "" || host.PendingOwnerQuestion(id)) {
		return rejectLedger(tx), false, true, nil
	}
	t := tx.t
	if a := tx.v.AutoReview; unavailReason != "" && !(tx.v.StateOf(t) == ReviewPending && a != nil && a.Work == key && a.Error == unavailReason) {
		now := tx.at
		tx.v.AutoReview = &AutoReview{ID: "rv_" + newProjectHex(6), State: "failed", Work: key, Round: tx.v.Round, Judged: judgedText, StartedAt: now, EndedAt: &now, Outcome: assistantwire.AutoReviewOutcomeUnavailable, Error: unavailReason}
	} else if tx.v.StateOf(t) == ReviewPending && tx.v.Waits == nil && tx.v.ResumedAt == nil {
		return rejectLedger(tx), false, false, nil
	}
	tx.v.State, tx.v.Waits, tx.v.ResumedAt = ReviewPending, nil, nil
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	return out, false, false, nil
}

func ReviewClosedSince(v *Supervision, work time.Time) bool {
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return (r.Verdict == ReviewAccepted || r.Verdict == ReviewCancelled) && r.At.After(work)
}

// OwnerWaitHost supplies acceptance and turn facts for the owner-wait write.
type OwnerWaitHost interface {
	DecisionPending(id string, t Todo) bool
	PendingOwnerQuestion(id string) bool
}

// NoteOwnerWait records the judge's owner wait unless the review or an owner answer already supersedes it.
func (b *Book) NoteOwnerWait(ctx context.Context, id string, work time.Time, reason string, run *db.TodoRun, turnActive bool, recoveredEndAt time.Time, turnSignalMatched bool, host OwnerWaitHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, bool, bool, error) {
	sg := db.TodoSupervisionGuard{Run: run}
	var closed, keepAutoHold bool
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(cur Todo) bool {
		closed = cur.DoneAt != nil || ReviewClosedSince(cur.Supervision, work)
		keepAutoHold = turnActive && cur.AutomaticReviewFollowsTurn(recoveredEndAt, work)
		return !closed && (cur.Supervision.StateOf(cur) != ReviewNeedsUser || !host.DecisionPending(cur.ID, cur))
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, false, false, false, err
	}
	if !ok {
		return rejectLedger(tx), false, closed, keepAutoHold, false, nil
	}
	untold := false
	if tx.v.State == ReviewUserCheck || tx.v.Waits != nil && tx.v.Waits.Work.Equal(work) && tx.v.ResumedAt == nil {
		untold = tx.v.State != ReviewUserCheck && turnActive && !turnSignalMatched
		return rejectLedger(tx), false, closed, keepAutoHold, untold, nil
	}
	tx.v.Waits = &OwnerWait{Work: work.UTC(), At: time.Now().UTC(), Reason: textfmt.Clip(textfmt.OneLine(reason), 200)}
	tx.v.ResumedAt = nil
	if tx.v.State != ReviewNeedsUser && !keepAutoHold {
		tx.v.State = ""
		if tx.v.Round > 0 {
			tx.v.State = ReviewRework
		}
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, closed, keepAutoHold, untold, err
	}
	return out, true, closed, keepAutoHold, untold, nil
}

// ClearSupervisionResumedWhen clears ResumedAt under the caller's current-row condition. The write rule is fixed;
// only the external condition is supplied at the boundary.
func (b *Book) ClearSupervisionResumedWhen(ctx context.Context, id string, run *db.TodoRun, guard func(Todo) bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{Run: run}
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, guard, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	changed := tx.v.ResumedAt != nil
	tx.v.ResumedAt = nil
	if !changed {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// MarkInvestigationStale flags the current investigation report stale for a worker resume.
func (b *Book) MarkInvestigationStale(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	if tx.v.Investigation == nil || tx.v.Investigation.Stale || tx.v.Investigation.Version == 0 ||
		tx.v.State == ReviewUserCheck && tx.v.Investigation.Confirmed == tx.v.Investigation.Version {
		return rejectLedger(tx), false, nil
	}
	tx.v.Investigation.Stale = true
	return tx.commitResult()
}

// ResumeSupervisedWork applies the working-state transition and reports owner-wait outcomes.
func (b *Book) ResumeSupervisedWork(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, string, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, "", false, false, err
	}
	p := tx.v.Parking()
	if p != nil {
		if w := p.AgentWait; w != nil && (w.Outcome != "" && w.WakeSentAt.IsZero() ||
			w.Outcome == AgentWaitTimeout && p.DueAt.IsZero() && p.DueDeliveredAt.IsZero()) {
			return rejectLedger(tx), false, "", false, false, nil
		}
		if p.Evidence != nil && p.Evidence.Kind == "watch" && (p.AgentWait == nil || p.AgentWait.Outcome != AgentWaitCancelled) {
			return rejectLedger(tx), false, "", false, false, nil
		}
	}
	changed, clearWait, endedPending := taskapp.ApplySupervisedWorking(&tx.v.State, tx.v.Round, len(tx.v.Reviews), tx.v.Waits != nil, cmp.Or(b.workStarted(id), time.Now()), &tx.v.ResumedAt)
	if !changed {
		return rejectLedger(tx), false, "", false, false, nil
	}
	var endedKey string
	ownerWaitEnded := false
	if clearWait {
		ownerWaitEnded = true
		endedKey = ownerWaitCardlessKey(tx.v.Waits)
		tx.v.Waits = nil
	}
	tx.v.QuietUntil, tx.v.QuietSince = nil, nil
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, "", false, false, err
	}
	return out, true, endedKey, endedPending, ownerWaitEnded, err
}

func ownerWaitCardlessKey(w *OwnerWait) string {
	anchor := time.Time{}
	if w != nil {
		if !w.Work.IsZero() {
			anchor = w.Work
		} else {
			anchor = w.At
		}
	}
	if anchor.IsZero() {
		return ""
	}
	return "cardless-wait@" + anchor.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// CardlessClaim is one card-less hand-back on its way to the supervisor. Its methods run while the ledger it stamps is held.
type CardlessClaim interface {
	Matches(cur Todo) bool
	// Queue proves the pending signal durable; the claim stays unstamped, to be tried again, until it says so.
	Queue(cur Todo) bool
	// LegacyStamp is the time an older claim already carries, zero for none.
	LegacyStamp() time.Time
}

// StampCardlessClaim rechecks the claim, has its signal queued and only then marks it told, all in one ledger section.
func (b *Book) StampCardlessClaim(ctx context.Context, id string, ownerWaitClaim bool, claim CardlessClaim, stamp time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	current := tx.t
	if !claim.Matches(current) {
		return rejectLedger(tx), false, nil
	}
	told := &tx.v.CardlessToldAt
	if ownerWaitClaim {
		if tx.v.Waits == nil {
			return rejectLedger(tx), false, nil
		}
		told = &tx.v.Waits.CardlessToldAt
	}
	if *told != nil || !claim.Queue(current) {
		return rejectLedger(tx), false, nil
	}
	at := stamp.UTC()
	if legacy := claim.LegacyStamp(); !ownerWaitClaim && !legacy.IsZero() {
		at = legacy
	}
	*told = &at
	return tx.commitResult()
}

const (
	reviewerBy = "reviewer"
	whyParked  = "任务已停泊，交主管验收" // i18n-ignore: supervisor prompt
)

// AutoReviewBeginInput carries the pre-built run and judgment facts for beginning a review.
type AutoReviewBeginInput struct {
	key   string
	work  time.Time
	run   AutoReview
	skip  string
	guard db.TodoSupervisionGuard
}

// AutoReviewBegin commits the running review unless one already owns the work or the task is parked/closed.
func (b *Book) AutoReviewBegin(ctx context.Context, id string, in AutoReviewBeginInput, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, string, bool, error) {
	skip := in.skip
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), in.guard, func(cur Todo) bool {
		if cur.Supervision.StateOf(cur) == ReviewParked {
			skip = whyParked
			return false
		}
		return cur.DoneAt == nil && !ReviewClosedSince(cur.Supervision, in.work)
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, skip, false, err
	}
	if !ok {
		return rejectLedger(tx), false, skip, false, nil
	}
	if a := tx.v.AutoReview; a != nil && (a.Work == in.key || a.State == AutoRunning) {
		return rejectLedger(tx), false, skip, true, nil
	}
	if st := tx.v.StateOf(tx.t); st != "" && st != ReviewRework {
		return rejectLedger(tx), false, skip, false, nil
	}
	run := in.run
	run.Round = tx.v.Round
	tx.v.AutoReview = &run
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, skip, false, err
	}
	return out, true, skip, false, nil
}

// AutoReviewHost supplies task-side suppression state at the review-end boundary.
type AutoReviewHost interface {
	SoftFailSuppressed(machine, session string) bool
}

// EndAutoReviewInput carries the classified end facts and worker selection.
type EndAutoReviewInput struct {
	id          string
	actualModel string
	endWarn     bool
	usage       assistantwire.CodeReviewBudgetUsage
	cancelled   string
	failed      string
	skipped     bool
	outcome     assistantwire.AutoReviewOutcome
	findings    string
	count       int
	blocking    int
	marked      bool
	worker      proto.Session
	reworkSkip  string
	reworkCap   int
	host        AutoReviewHost
}

// EndAutoReview applies the terminal classification and rework/pending transition.
func (b *Book) EndAutoReview(ctx context.Context, id string, in EndAutoReviewInput, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, Supervision, Todo, AutoReview, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, Supervision{}, Todo{}, AutoReview{}, false, false, err
	}
	var cur Todo
	cur = tx.t
	a := tx.v.AutoReview
	if a == nil || a.ID != in.id || a.State != AutoRunning {
		return rejectLedger(tx), false, Supervision{}, cur, AutoReview{}, false, false, nil
	}
	now := tx.at
	a.EndedAt = &now
	a.Model, a.SameModelWarning = cmpOr(in.actualModel, a.Model), a.SameModelWarning || in.endWarn
	if in.usage.Turns > 0 {
		a.Turns = in.usage.Turns
	}
	if in.usage.ToolCalls > 0 {
		a.ToolCalls = in.usage.ToolCalls
	}
	clippedFindings, _ := codereview.ClipFindings(in.findings)
	endState, endOut, endErr, endFindings, endCount, endBlocking := codereview.ClassifyAutoReviewEnd(in.cancelled, in.failed, in.skipped, in.outcome, clippedFindings, in.count, in.blocking, in.marked, a.OtherRepos)
	a.State, a.Outcome, a.Error = string(endState), endOut, endErr
	if in.skipped && in.failed == codereview.WhyNoChange {
		a.Error = codereview.WhyNoChange
	}
	if in.cancelled == "" && !in.skipped && in.failed == "" {
		a.Findings, a.Count, a.Blocking = endFindings, endCount, endBlocking
	}
	st := tx.v.StateOf(cur)
	park := tx.v.Parking()
	parkedHandoff := park != nil && (park.Evidence == nil || park.Evidence.Kind != "watch")
	if a.State != AutoCancelled && (st != "" && st != ReviewRework && !parkedHandoff || tx.v.Round != a.Round || cur.DoneAt != nil) {
		a.State, a.Error, a.Outcome = AutoCancelled, cmpOr(a.Error, codereview.WhyDecided), assistantwire.AutoReviewOutcomeCancelled
	}
	if a.State == AutoBlocking {
		a.Error = in.reworkSkip
		if parkedHandoff {
			a.Error = whyParked
		}
	}
	reviewerRounds := tx.v.ReviewerReworkRounds(cur.ReopenedAt)
	beforeRework := Supervision{}
	rework, pending := false, false
	switch {
	case a.State == AutoCancelled:
	case a.State == AutoBlocking && a.Error == "" && in.worker.SessionID != "" &&
		!in.host.SoftFailSuppressed(in.worker.MachineID, in.worker.SessionID) &&
		codereview.CanAutoRework(reviewerRounds) && tx.v.StalledReworkRoundsOf() < in.reworkCap && tx.v.Round < MaxTotalReworkRounds:
		beforeRework = *tx.v.Clone()
		round, stalled := tx.v.ApplyReworkAccounting("")
		tx.v.State = ReviewRework
		a.ReworkRound = reviewerRounds + 1
		tx.v.Reviews = append(tx.v.Reviews, TaskReview{At: now, Verdict: ReviewRework, By: reviewerBy, Round: round,
			StalledReworkRounds: stalled, Note: textfmt.Clip(a.Findings, 2000)})
		rework = true
	default:
		if a.State == AutoBlocking && a.Error == "" && (!codereview.CanAutoRework(reviewerRounds) || tx.v.StalledReworkRoundsOf() >= in.reworkCap || tx.v.Round >= MaxTotalReworkRounds) {
			a.Outcome = assistantwire.AutoReviewOutcomeReworkCapReached
			a.ReworkRound = reviewerRounds
		}
		tx.v.State, tx.v.Waits, tx.v.ResumedAt = ReviewPending, nil, nil
		pending = true
	}
	ended := *a
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, Supervision{}, cur, ended, false, false, err
	}
	return out, true, beforeRework, cur, ended, rework, pending, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ConfirmAutoRework marks the reviewer delivery confirmed for the attempt token.
func (b *Book) ConfirmAutoRework(ctx context.Context, id, token, runID string, round int, c proto.Session, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool { return cur.DoneAt == nil }, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	a := tx.v.AutoReview
	if a == nil || !(tx.v.State == ReviewRework && tx.v.Round == round && a.ID == runID && a.State == AutoBlocking) {
		return rejectLedger(tx), false, nil
	}
	if !codereview.ConfirmReworkDispatch(&a.ReworkState, tx.at, token, a.ID, a.Round, c.MachineID, c.SessionID) {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// ReserveAutoRework begins the reviewer dispatch attempt.
func (b *Book) ReserveAutoRework(ctx context.Context, id, token string, run AutoReview, worker proto.Session, round int, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	a := tx.v.AutoReview
	if a == nil || !(tx.v.State == ReviewRework && tx.v.Round == round && a.ID == run.ID && a.State == AutoBlocking) {
		return rejectLedger(tx), false, nil
	}
	if !codereview.BeginReworkDispatch(&a.ReworkState, tx.at, run.ID, run.Round, token, worker.MachineID, worker.SessionID) {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// FailAutoRework restores the pre-rework ledger after an unsafe dispatch failure.
func (b *Book) FailAutoRework(ctx context.Context, id, token, reason string, round int, before Supervision, run AutoReview, worker proto.Session, work time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil && !b.workStarted(id).After(work)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	v := tx.v
	if !(v.State == ReviewRework && v.Round == round && v.AutoReview != nil && v.AutoReview.ID == run.ID && v.AutoReview.State == AutoBlocking) {
		return rejectLedger(tx), false, nil
	}
	last := len(v.Reviews) - 1
	if last < 0 || v.Reviews[last].Verdict != ReviewRework || v.Reviews[last].By != reviewerBy || v.Reviews[last].Round != round {
		return rejectLedger(tx), false, nil
	}
	v.State, v.Waits, v.ResumedAt = ReviewPending, nil, nil
	v.Round, v.StalledReworkRounds, v.Reviews = before.Round, before.StalledReworkRounds, v.Reviews[:last]
	if v.AutoReview != nil {
		v.AutoReview.Error = reason
		codereview.CancelReworkDispatchAttempt(&v.AutoReview.ReworkState, token, run.ID, run.Round, worker.MachineID, worker.SessionID)
		if before.AutoReview != nil {
			v.AutoReview.ReworkRound = before.AutoReview.ReworkRound
		}
	}
	return tx.commitResult()
}

// AutoReviewWorkingHost resolves machine identity for turn eligibility.
type AutoReviewWorkingHost interface {
	SameMachine(a, b string) bool
}

// AutoReviewWorking records a worker turn on the active auto-review rework state.
func (b *Book) AutoReviewWorking(ctx context.Context, id, machine, session, reviewID string, at time.Time, workers []codereview.WorkerTurn, host AutoReviewWorkingHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool { return cur.DoneAt == nil }, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	a := tx.v.AutoReview
	if a == nil || a.ID != reviewID || !a.ReworkStartedAt.IsZero() || tx.v.Round <= a.Round ||
		(a.State != "blocking" && a.State != "failed") {
		return rejectLedger(tx), false, nil
	}
	eligible := codereview.IsActiveReworkWorker(machine, session, a.MachineID, a.SessionID, func(m string) bool {
		return host.SameMachine(m, machine)
	}, workers)
	applied := codereview.ApplyReworkTurn(&a.ReworkState, at, machine, session, eligible)
	cached := eligible && a.Escalation != nil && codereview.ObserveEscalationTurn(&a.ReworkState, at, machine, session)
	if !(applied || cached) {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// ApplyReviewDelivery edits one manual-review delivery attempt under W/reviewWriting, rechecking the row when active.
func (b *Book) ApplyReviewDelivery(ctx context.Context, id, key string, active bool, round int, reopenedAt *time.Time, change func(*assistantwire.ManualRework, *assistantwire.ReworkState, string, int) bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		if !active {
			return true
		}
		return ctx.Err() == nil && cur.DoneAt == nil && taskapp.SameOptionalTime(reopenedAt, cur.ReopenedAt)
	}, true, store, persisted)
	if err != nil || !ok {
		return LedgerResult{}, false, err
	}
	defer tx.abort()
	cur := tx.v
	i := slices.IndexFunc(cur.Reviews, func(r TaskReview) bool { return r.Delivery.Attempt == key })
	current := cur.State == ReviewRework && cur.Round == round && i == len(cur.Reviews)-1
	if i < 0 || active && !current {
		return LedgerResult{}, false, nil
	}
	d := &cur.Reviews[i].Delivery
	if a := cur.AutoReview; current && a != nil && cur.Round > a.Round && (a.State == "blocking" || a.State == "failed") {
		if !change(d, &a.ReworkState, a.ID, a.Round) {
			return LedgerResult{}, false, nil
		}
	} else if !change(d, nil, "", 0) {
		return LedgerResult{}, false, nil
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, err
	}
	return out, true, nil
}

// AgentWaitReviewAt is the Agent wait parked at; nil when the ledger has none.
func AgentWaitReviewAt(v *Supervision, at time.Time) *TaskReview {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		r := &v.Reviews[i]
		if r.At.Equal(at) && r.AgentWait != nil {
			return r
		}
	}
	return nil
}

// AgentWaitHost supplies root park classification and target verification at the wait boundary.
type AgentWaitHost interface {
	VerifyTarget(cur Todo) error
	ClassifySupersede(cur Todo, prior *TaskReview, w *AgentWaitState, now time.Time) int
}

// ParkForAgent appends a superseding agent-wait park after rechecking the current row.
func (b *Book) ParkForAgent(ctx context.Context, id string, now time.Time, p Parked, supersedeAt time.Time, pre Todo, w *AgentWaitState, host AgentWaitHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	var targetErr error
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		if cur.DoneAt != nil || cur.AgentAborted(w.Machine, w.Session) || cur.Supervision == nil || taskapp.OwnerActionHeld(cur.Supervision.StateOf(cur)) {
			return false
		}
		prior := cur.Supervision.Parking()
		if prior == nil {
			if !supersedeAt.IsZero() {
				return false
			}
		} else {
			if supersedeAt.IsZero() || !prior.At.Equal(supersedeAt) ||
				host.ClassifySupersede(cur, prior, w, now) != taskapp.AgentWaitSupersede {
				return false
			}
		}
		if cur.Supervision != nil && cur.Supervision.State == ReviewUserCheck {
			return false
		}
		targetErr = host.VerifyTarget(cur)
		return targetErr == nil
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, targetErr
	}
	if p2 := tx.v.Parking(); p2 != nil && !supersedeAt.IsZero() && p2.At.Equal(supersedeAt) {
		p2.ParkEndedAt = now
		p2.WatchStopped = true
		if p2.AgentWait != nil {
			if p2.AgentWait.Outcome == "" {
				p2.AgentWait.Outcome = taskapp.SupersededAgentWaitOutcome(p2.Until, now)
			}
			if p2.AgentWait.WakeSentAt.IsZero() {
				p2.AgentWait.WakeSentAt = now
			}
		}
	}
	tx.v.Reviews = append(tx.v.Reviews, TaskReview{
		At: now, Verdict: ReviewParked, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn,
		Parks: 1, Evidence: p.Evidence, AgentWait: w,
	})
	tx.v.State = ReviewParked
	tx.v.PendingSince = nil
	return tx.commitResult()
}

// CancelAgentWaitOnWork cancels an undelivered wait when the worker resumes.
func (b *Book) CancelAgentWaitOnWork(ctx context.Context, id string, at, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil || p.AgentWait.Outcome != "" || !p.AgentWait.WakeSentAt.IsZero() {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.Outcome = "cancelled"
	p.WatchStopped = true
	p.ParkEndedAt = now
	return tx.commitResult()
}

// HitAgentWait records the condition hit for the exact wait identity.
func (b *Book) HitAgentWait(ctx context.Context, id string, at time.Time, waitID string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil || p.AgentWait.Outcome != "" || p.AgentWait.ID != waitID || !p.AgentWait.WakeSentAt.IsZero() {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.Outcome = AgentWaitHit
	return tx.commitResult()
}

// TimeoutAgentWait records the timeout outcome.
func (b *Book) TimeoutAgentWait(ctx context.Context, id string, at, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil || p.AgentWait.Outcome != "" {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.Outcome = AgentWaitTimeout
	p.WatchStopped = true
	p.ParkEndedAt = now.UTC()
	return tx.commitResult()
}

// FailAgentWake records a wake delivery failure and next attempt.
func (b *Book) FailAgentWake(ctx context.Context, id string, at, now time.Time, errMsg string, refused bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.LastError = errMsg
	p.AgentWait.NextAttemptAt = time.Time{}
	if !refused {
		p.AgentWait.NextAttemptAt = now.Add(time.Minute).UTC()
	}
	return tx.commitResult()
}

// NoteWaitDialog marks that the dialog notice was recorded.
func (b *Book) NoteWaitDialog(ctx context.Context, id string, at time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.DialogNotified = true
	return tx.commitResult()
}

// ConfirmAgentWake marks a wake as sent.
func (b *Book) ConfirmAgentWake(ctx context.Context, id string, at, now time.Time, outcome string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil || !p.AgentWait.WakeSentAt.IsZero() {
		return rejectLedger(tx), false, nil
	}
	p.AgentWait.WakeSentAt = now.UTC()
	p.AgentWait.LastError = ""
	if outcome == AgentWaitCancelled {
		p.WatchStopped = true
		p.ParkEndedAt = now.UTC()
	}
	return tx.commitResult()
}

// FinishAgentWait finalizes an agent wait and returns its outcome.
func (b *Book) FinishAgentWait(ctx context.Context, id string, at, now time.Time, defaultOutcome string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, string, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, "", false, err
	}
	p := AgentWaitReviewAt(tx.v, at)
	if p == nil {
		return rejectLedger(tx), "", false, nil
	}
	first := p.AgentWait.WakeSentAt.IsZero()
	current := p == &tx.v.Reviews[len(tx.v.Reviews)-1]
	wasParked := current && (tx.v.State == ReviewParked || tx.v.State == ReviewPending)
	if p.AgentWait.Outcome == "" && defaultOutcome != "" {
		p.AgentWait.Outcome = defaultOutcome
	}
	outcome := p.AgentWait.Outcome
	if first {
		p.AgentWait.WakeSentAt = now.UTC()
	}
	p.AgentWait.LastError = ""
	p.WatchStopped = true
	p.ParkEndedAt = now.UTC()
	if wasParked {
		tx.v.State = ""
	}
	if current {
		tx.v.PendingSince = nil
	}
	if !(first || wasParked) {
		return rejectLedger(tx), outcome, false, nil
	}
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, outcome, false, err
	}
	return out, outcome, true, nil
}

// waitFallbackClaim describes the supervisor signal a fallback claim should raise.
type waitFallbackClaim struct {
	Kind    string
	Key     string
	Detail  string
	Refusal bool
}

// ClaimWaitFallback marks an agent wait as fallback and returns the signal facts to raise.
func (b *Book) ClaimWaitFallback(ctx context.Context, id string, at, now time.Time, lastError string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, waitFallbackClaim, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, waitFallbackClaim{}, err
	}
	rv := AgentWaitReviewAt(tx.v, at)
	if rv == nil || rv.AgentWait.Fallback {
		return rejectLedger(tx), false, waitFallbackClaim{}, nil
	}
	w := rv.AgentWait
	w.Fallback, w.LastError = true, lastError
	claim := waitFallbackClaim{}
	if rv != &tx.v.Reviews[len(tx.v.Reviews)-1] || (tx.v.State != ReviewParked && tx.v.State != ReviewPending) {
		out, err := tx.commitChanged()
		return out, true, claim, err
	}
	claim.Detail = agentWaitFallbackPrefixSup2 + w.LastError
	if w.Outcome == AgentWaitTimeout && tx.v.State == ReviewParked {
		if !rv.DueDeliveredAt.IsZero() {
			w.RefusalPending = true
			claim.Kind, claim.Key, claim.Refusal = "parked_due", ParkKey(rv)+wakeRefusalSuffixSup2, true
		} else if rv.DueAt.IsZero() {
			claim.Kind, claim.Key = "parked_due", parkDueKey(rv)
		}
	} else {
		tx.v.State, tx.v.PendingSince = ReviewPending, nil
		claim.Kind, claim.Key = "review", "wait-until-fallback@"+at.UTC().Format(time.RFC3339Nano)
	}
	out, err := tx.commitChanged()
	return out, true, claim, err
}

const agentWaitFallbackPrefixSup2 = "The watched condition ended, but the waiting Agent could not be resumed: "
const wakeRefusalSuffixSup2 = "#wake-refused"

// ReleaseReviewWait ends a dependency park once prerequisites are met.
func (b *Book) ReleaseReviewWait(ctx context.Context, id string, pre Todo, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil && slices.Equal(cur.After, pre.After) && cur.ParkedAfter() &&
			cur.Supervision.Parking().At.Equal(pre.Supervision.Parking().At)
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ""
	if tx.v.Round > 0 {
		tx.v.State = ReviewRework
	}
	return tx.commitResult()
}

// FinishExternalRunForReview transitions to pending review under the external-run guard while W is held by BindRun.
func (b *Book) FinishExternalRunForReview(ctx context.Context, id string, before *assistantwire.TodoExternalRun, next assistantwire.TodoExternalRun, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, taskapp.TerminalEvent, error) {
	sg := db.TodoSupervisionGuard{ExternalRun: &db.TodoExternalRunReview{Prior: before, Next: next}}
	tx, ok, err := b.beginLedgerIf(ctx, id, now, sg, func(t Todo) bool {
		if t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
			return false
		}
		switch t.Supervision.StateOf(t) {
		case ReviewAccepted, ReviewCancelled, ReviewNeedsUser, ReviewUserCheck, ReviewPending:
			return false
		}
		return true
	}, false, store, persisted)
	if err != nil {
		return LedgerResult{}, false, taskapp.TerminalEvent{}, err
	}
	if !ok {
		return rejectLedger(tx), false, taskapp.TerminalEvent{}, nil
	}
	tx.v.State, tx.v.Waits, tx.v.ResumedAt = ReviewPending, nil, nil
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, false, taskapp.TerminalEvent{}, err
	}
	return out, true, out.progress, nil
}

// RecordTaskFollowup persists the supervisor follow-up timestamp and reviews under the review write lock.
func (b *Book) RecordTaskFollowup(ctx context.Context, id, self string, now time.Time, store roundbind.SupervisionStore, persisted bool) (bool, error) {
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	t, ok := b.Now(id)
	if !ok || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor != self {
		return false, nil
	}
	v := t.Supervision.Clone()
	v.FollowedUpAt = &now
	if persisted && store != nil {
		if err := records.SaveReviews(ctx, store, v.Row(id), &v.Reviews); err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	cur := b.rows[id]
	if cur != nil && cur.Supervision != nil {
		next := cur.Supervision.Clone()
		next.FollowedUpAt = &now
		next.Reviews = v.Reviews
		cur.Supervision = next
	}
	b.mu.Unlock()
	return true, nil
}

// PreviousBrief reads the scope a continued to-do's brief has now.
type PreviousBrief interface {
	ScopeOf(todoID string) (criteria []string, expectMinutes int, ok bool)
}

// SupervisePlanTask aligns a plan task's ledger with its plan or continued brief.
func (b *Book) SupervisePlanTask(ctx context.Context, id, supervisor string, multiIssue bool, continues string, doneWhen []string, expectMinutes int, leaderSource bool, previous PreviousBrief, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.Assigned() {
		supervisor = tx.v.Supervisor
	} else if leaderSource {
		tx.v.SupervisorSource = "plan"
	}
	if multiIssue {
		if tx.v.Investigation == nil {
			tx.v.Investigation = &InvestigationFindings{}
		}
		tx.v.Investigation.Required = true
		tx.v.Investigation.Items = append([]RecordedFinding{}, tx.v.Investigation.Items...)
	}
	if continues == "" {
		tx.v.Supervisor = supervisor
		tx.v.DoneWhen = taskapp.CleanDoneWhen(doneWhen)
		tx.v.ExpectMinutes = expectMinutes
	} else {
		criteria, expect, ok := previous.ScopeOf(continues)
		if !ok {
			return rejectLedger(tx), false, nil
		}
		tx.v.Supervisor = supervisor
		tx.v.DoneWhen = taskapp.CleanDoneWhen(criteria)
		tx.v.ExpectMinutes = expect
	}
	return tx.commitResult()
}

// PipelineReviewHost supplies pending-question state for pipeline review writes.
type PipelineReviewHost interface {
	PendingOwnerQuestion(id string) bool
}

// MarkPipelineReview moves the ledger to pending review for a passed role pipeline.
func (b *Book) MarkPipelineReview(ctx context.Context, id string, pre Todo, p *assistantwire.RolePipeline, storeHost rolepipeline.PipelineStoreHost, host PipelineReviewHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error, error) {
	guardErr := error(nil)
	sg := db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}}
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(current Todo) bool {
		if current.DoneAt != nil || current.Supervision == nil || current.Supervision.Round != pre.Supervision.Round ||
			current.Supervision.Supervisor != pre.Supervision.Supervisor {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		live, err := rolepipeline.LoadReadOnly(ctx, storeHost, id)
		if err != nil {
			guardErr = fmt.Errorf("check the final pipeline receipt: %w", err)
			return false
		}
		if !rolepipeline.LiveMatchesPendingReview(live, p) {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		return true
	}, true, store, persisted)
	if err != nil {
		return LedgerResult{}, false, nil, err
	}
	if !ok {
		return rejectLedger(tx), false, guardErr, nil
	}
	v := tx.v
	if v.State == ReviewAccepted || v.State == ReviewCancelled || taskapp.OwnerDecisionHeld(v.State) ||
		v.Waits != nil && (v.Waits.InteractionID != "" || host.PendingOwnerQuestion(id)) {
		return rejectLedger(tx), false, nil, nil
	}
	if park := v.Parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
		return rejectLedger(tx), false, nil, nil
	}
	if v.State == ReviewPending && v.Waits == nil {
		return rejectLedger(tx), false, nil, nil
	}
	v.State, v.Waits, v.ResumedAt = ReviewPending, nil, nil
	out, err := tx.commitChanged()
	return out, true, nil, err
}

// RecordPipelineReview accepts a pending pipeline review from the role host.
func (b *Book) RecordPipelineReview(ctx context.Context, id string, p *assistantwire.RolePipeline, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}}
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), sg, func(cur Todo) bool { return cur.DoneAt == nil }, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	if tx.v.State != ReviewPending {
		return rejectLedger(tx), false, nil
	}
	tx.v.State = ReviewAccepted
	tx.v.PendingSince, tx.v.Waits, tx.v.ResumedAt, tx.v.CardlessToldAt = nil, nil, nil, nil
	return tx.commitResult()
}

// PipelineLifecycleHost supplies the superseded-view predicate for lifecycle sync.
type PipelineLifecycleHost interface {
	PipelineSuperseded(current Todo, now time.Time) bool
}

// ApplyPipelineVerdict runs the lifecycle sync under W and returns the saved pipeline.
func (b *Book) ApplyPipelineVerdict(ctx context.Context, expected Todo, verdict string, now time.Time, mgr rolepipeline.ManagerHost, host PipelineLifecycleHost, store roundbind.SupervisionStore, persisted bool) (*assistantwire.RolePipeline, rolepipeline.TaskReviewSync, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	var cur Todo
	var ok bool
	if err := b.Ensure(context.Background(), expected.ID); err != nil {
		cur, ok = Todo{}, false
	} else {
		cur, ok = b.Now(expected.ID)
	}
	if ok && verdict == rolepipeline.TaskReviewSuperseded {
		ok = host.PipelineSuperseded(cur, now)
	}
	var saved *assistantwire.RolePipeline
	var res rolepipeline.TaskReviewSync
	if ok && cur.CreatedAt.Equal(expected.CreatedAt) && cur.StartError == expected.StartError &&
		rolepipeline.SameLifecycleTimes(cur.DoneAt, expected.DoneAt, cur.ReopenedAt, expected.ReopenedAt) {
		saved, res = rolepipeline.SyncTaskLifecycle(ctx, mgr, expected.ID, verdict, now)
	}
	return saved, res, ok, nil
}

// CommitPipelineLink verifies the target link generation and CAS-saves the pipeline under W.
func (b *Book) CommitPipelineLink(ctx context.Context, p *assistantwire.RolePipeline, expected int64, machine, session string, linkedAt, now time.Time, storeHost rolepipeline.PipelineStoreHost) (*assistantwire.RolePipeline, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	t, found := b.Now(string(p.TodoID))
	if !found {
		return nil, rolepipeline.ErrTargetSessionNotLinked
	}
	if cur, ok := b.ActiveTodo([2]string{machine, session}); !ok || cur.ID != t.ID {
		return nil, rolepipeline.ErrTargetSessionNotLinked
	}
	at, active := rolepipeline.ActiveLinkTime(t.Agents, func(a TodoAgent) (time.Time, bool) {
		return a.LinkedAt, a.MachineID == machine && a.SessionID == session && a.Active()
	})
	if !active || !linkedAt.IsZero() && !rolepipeline.SameLinkTime(at, linkedAt) {
		return nil, rolepipeline.ErrTargetSessionNotLinked
	}
	return rolepipeline.SaveIfAgentLinked(ctx, storeHost, p, expected, machine, session, linkedAt, now)
}

// ApplyScope updates a task ledger's criteria/expectation for a scope event.
func (b *Book) ApplyScope(ctx context.Context, id string, criteria []string, expectNow int, at time.Time, agents []TodoAgent, criteriaChanged, contractChanged bool, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	tx.v.DoneWhen, tx.v.ExpectMinutes = slices.Clone(criteria), expectNow
	if criteriaChanged {
		tx.v.RecordAssignments(agents, at)
	}
	if (criteriaChanged || contractChanged) && (tx.v.State == ReviewAccepted || tx.v.State == ReviewCancelled) {
		tx.v.State = ""
		if tx.v.Round > 0 {
			tx.v.State = ReviewRework
		}
	}
	return tx.commitResult()
}

// RescopeWithEvent assigns an empty supervisor and aligns criteria with the current brief when needed.
func (b *Book) RescopeWithEvent(ctx context.Context, id, supervisor string, briefed bool, criteria []string, expectNow int, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	before := tx.v.Supervisor
	if before == "" {
		tx.v.Supervisor = supervisor
	}
	same := before == tx.v.Supervisor
	if briefed && (!slices.Equal(tx.v.DoneWhen, criteria) || tx.v.ExpectMinutes != expectNow) {
		tx.v.DoneWhen, tx.v.ExpectMinutes, same = slices.Clone(criteria), expectNow, false
	}
	if same {
		return rejectLedger(tx), false, nil
	}
	return tx.commitResult()
}

// continuationSnapshot is the detached ledger and round epoch set for a brief's continuation tasks.
type continuationSnapshot struct {
	Ledgers map[string]*Supervision
	Epochs  map[string]uint64
}

// ContinuationSnapshots reads open supervised rows and their round epochs under reviewWriting.
func (b *Book) ContinuationSnapshots(ids []string) continuationSnapshot {
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	out := continuationSnapshot{Ledgers: map[string]*Supervision{}, Epochs: map[string]uint64{}}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, id := range ids {
		t := b.rows[id]
		if t == nil || t.DoneAt != nil || t.Supervision == nil {
			continue
		}
		out.Ledgers[id] = t.Supervision.Clone()
		out.Epochs[id] = b.roundEpochs[id]
	}
	return out
}

// ContinuationRollback identifies the exact event an aborted adoption owns and the review fields it may reset.
type ContinuationRollback struct {
	brief           string
	eventID         string
	criteriaChanged bool
	before          map[string]*Supervision
	after           map[string]*Supervision
	beforeEpoch     map[string]uint64
	afterEpoch      map[string]uint64
}

func NewContinuationRollback(brief, eventID string, before map[string]*Supervision, beforeEpoch map[string]uint64) *ContinuationRollback {
	return &ContinuationRollback{brief: brief, eventID: eventID, before: before, beforeEpoch: beforeEpoch}
}

func (r *ContinuationRollback) Brief() string   { return r.brief }
func (r *ContinuationRollback) EventID() string { return r.eventID }
func (r *ContinuationRollback) BeforeIDs() []string {
	ids := make([]string, 0, len(r.before))
	for id := range r.before {
		ids = append(ids, id)
	}
	return ids
}
func (r *ContinuationRollback) UseBeforeAsAfter() {
	r.after, r.afterEpoch = r.before, r.beforeEpoch
}
func (r *ContinuationRollback) SetAfter(after map[string]*Supervision, afterEpoch map[string]uint64) {
	r.after, r.afterEpoch = after, afterEpoch
}
func (r *ContinuationRollback) SetCriteriaChanged(v bool) { r.criteriaChanged = v }

func continuationUnowned(v *Supervision) *Supervision {
	if v == nil {
		return nil
	}
	out := v.Clone()
	out.DoneWhen, out.Criteria, out.ExpectMinutes = nil, nil, 0
	out.State, out.PendingSince, out.UpdatedAt = "", nil, time.Time{}
	return out
}

// RestoredLedger aligns criteria with the latest restored brief and restores review fields only on exact evidence.
func (r *ContinuationRollback) RestoredLedger(id string, current *Supervision, brief briefs.TaskBrief, epoch uint64) *Supervision {
	desired := current.Clone()
	desired.DoneWhen, desired.ExpectMinutes = slices.Clone(brief.Criteria), brief.ExpectNow
	before, after := r.before[id], r.after[id]
	if before == nil || after == nil || r.beforeEpoch[id] != r.afterEpoch[id] || r.afterEpoch[id] != epoch ||
		!slices.Equal(before.DoneWhen, brief.Criteria) ||
		!reflect.DeepEqual(continuationUnowned(before), continuationUnowned(after)) ||
		!reflect.DeepEqual(continuationUnowned(after), continuationUnowned(current)) {
		return desired
	}
	expectedState := before.State
	if r.criteriaChanged && (before.State == ReviewAccepted || before.State == ReviewCancelled) {
		expectedState = ""
		if before.Round > 0 {
			expectedState = ReviewRework
		}
	}
	if current.State == after.State && after.State == expectedState {
		desired.State = before.State
	}
	expectedCriteria := db.AlignTodoCriteria(after.DoneWhen, before.Criteria)
	if reflect.DeepEqual(current.Criteria, after.Criteria) && reflect.DeepEqual(after.Criteria, expectedCriteria) {
		desired.Criteria = before.Clone().Criteria
	}
	return desired
}

// RevertContinuation restores the rollback ledger under the same write boundary, reading the row epoch internally.
func (b *Book) RevertContinuation(ctx context.Context, id string, rb *ContinuationRollback, brief briefs.TaskBrief, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, ok, err := b.beginLedgerIf(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, func(cur Todo) bool {
		return cur.DoneAt == nil && cur.Supervision != nil
	}, true, store, persisted)
	if err != nil || !ok {
		if err != nil {
			return LedgerResult{}, false, err
		}
		return rejectLedger(tx), false, nil
	}
	epoch := b.roundEpochs[id]
	desired := rb.RestoredLedger(id, tx.v, brief, epoch)
	if reflect.DeepEqual(tx.v, desired) {
		return rejectLedger(tx), false, nil
	}
	*tx.v = *desired
	return tx.commitResult()
}

// PRFollower says whether a to-do still follows a pull request.
type PRFollower interface{ Follows(todoID, url string) bool }

// ApplyPRStatusClaim transitions a held PR park to review when the observed PR status resolves it.
func (b *Book) ApplyPRStatusClaim(ctx context.Context, id string, excluded map[string]bool, heldAt time.Time, status stages.TodoPRStatus, pre Todo, terminal bool, follows PRFollower, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	p := tx.v.Parking()
	cur := tx.t
	if p == nil || !p.At.Equal(heldAt) {
		return rejectLedger(tx), false, nil
	}
	if cur.DoneAt != nil || (cur.PRURL != status.URL && !slices.Contains(cur.PRs, status.URL)) || !follows.Follows(id, status.URL) {
		return rejectLedger(tx), false, nil
	}
	f := PrFacts(cur, status.URL)
	if f == nil || f.State != status.State || f.CheckedAt.Before(status.CheckedAt) {
		return rejectLedger(tx), false, nil
	}
	if terminal {
		if !ParkPRsResolved(cur, p, status.URL, excluded) {
			return rejectLedger(tx), false, nil
		}
	} else {
		if f.HeadOID != status.HeadOID || !ParkReviewChangeRequested(p, *f) ||
			f.ChangesRequestedAt == nil || !f.ChangesRequestedAt.Equal(*status.ChangesRequestedAt) {
			return rejectLedger(tx), false, nil
		}
	}
	tx.v.State = ReviewPending
	return tx.commitResult()
}

func ParkReviewChangeRequested(r *TaskReview, status stages.TodoPRStatus) bool {
	return r != nil && !r.At.IsZero() && r.Evidence != nil && ParkWaitsOnPR(r, status.URL) &&
		status.State == "open" && status.HeadOID != "" && status.Review == "changes_requested" &&
		status.ChangesRequestedAt != nil && status.ChangesRequestedAt.After(r.At) &&
		!status.CheckedAt.IsZero() && !status.ChangesRequestedAt.After(status.CheckedAt)
}

func ParkPRsResolved(t Todo, r *TaskReview, observed string, excluded map[string]bool) bool {
	if r.Automatic != nil && r.WaitingOn == ParkExternalEvent && r.Evidence != nil &&
		r.Evidence.Kind == ParkExternalEvent && r.Evidence.PREvent == "" && GithubParkPRURL(r.Evidence.URL) != "" {
		return !excluded[taskapp.NormalizePRURL(observed)] && ParkWaitsOnPR(r, observed)
	}
	for _, u := range PolledPRsExcept(t, excluded) {
		if f := PrFacts(t, u); f == nil || f.State != "merged" && f.State != "closed" {
			return false
		}
	}
	var terminal []string
	for _, u := range append([]string{t.PRURL}, t.PRs...) {
		if excluded[taskapp.NormalizePRURL(u)] {
			continue
		}
		if f := PrFacts(t, u); f != nil && (f.State == "merged" || f.State == "closed") &&
			(r.Evidence == nil || u == observed || !f.CheckedAt.Before(r.At)) {
			terminal = append(terminal, u)
		}
	}
	return ParkWaitsOnPR(r, terminal...)
}

// WithGuard sets Guard on a new AutoReviewBeginInput.
func WithAutoReviewBeginInputGuard(v db.TodoSupervisionGuard) func(*AutoReviewBeginInput) {
	return func(o *AutoReviewBeginInput) { o.guard = v }
}

// WithKey sets Key on a new AutoReviewBeginInput.
func WithAutoReviewBeginInputKey(v string) func(*AutoReviewBeginInput) {
	return func(o *AutoReviewBeginInput) { o.key = v }
}

// WithRun sets Run on a new AutoReviewBeginInput.
func WithAutoReviewBeginInputRun(v AutoReview) func(*AutoReviewBeginInput) {
	return func(o *AutoReviewBeginInput) { o.run = v }
}

// WithSkip sets Skip on a new AutoReviewBeginInput.
func WithAutoReviewBeginInputSkip(v string) func(*AutoReviewBeginInput) {
	return func(o *AutoReviewBeginInput) { o.skip = v }
}

// WithWork sets Work on a new AutoReviewBeginInput.
func WithAutoReviewBeginInputWork(v time.Time) func(*AutoReviewBeginInput) {
	return func(o *AutoReviewBeginInput) { o.work = v }
}

// NewAutoReviewBeginInput builds a AutoReviewBeginInput request with explicit options.
func NewAutoReviewBeginInput(opts ...func(*AutoReviewBeginInput)) AutoReviewBeginInput {
	var v AutoReviewBeginInput
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithActualModel sets ActualModel on a new EndAutoReviewInput.
func WithEndAutoReviewInputActualModel(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.actualModel = v }
}

// WithBlocking sets Blocking on a new EndAutoReviewInput.
func WithEndAutoReviewInputBlocking(v int) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.blocking = v }
}

// WithCancelled sets Cancelled on a new EndAutoReviewInput.
func WithEndAutoReviewInputCancelled(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.cancelled = v }
}

// WithCount sets Count on a new EndAutoReviewInput.
func WithEndAutoReviewInputCount(v int) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.count = v }
}

// WithEndWarn sets EndWarn on a new EndAutoReviewInput.
func WithEndAutoReviewInputEndWarn(v bool) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.endWarn = v }
}

// WithFailed sets Failed on a new EndAutoReviewInput.
func WithEndAutoReviewInputFailed(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.failed = v }
}

// WithFindings sets Findings on a new EndAutoReviewInput.
func WithEndAutoReviewInputFindings(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.findings = v }
}

// WithHost sets Host on a new EndAutoReviewInput.
func WithEndAutoReviewInputHost(v AutoReviewHost) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.host = v }
}

// WithID sets ID on a new EndAutoReviewInput.
func WithEndAutoReviewInputID(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.id = v }
}

// WithMarked sets Marked on a new EndAutoReviewInput.
func WithEndAutoReviewInputMarked(v bool) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.marked = v }
}

// WithOutcome sets Outcome on a new EndAutoReviewInput.
func WithEndAutoReviewInputOutcome(v assistantwire.AutoReviewOutcome) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.outcome = v }
}

// WithReworkCap sets ReworkCap on a new EndAutoReviewInput.
func WithEndAutoReviewInputReworkCap(v int) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.reworkCap = v }
}

// WithReworkSkip sets ReworkSkip on a new EndAutoReviewInput.
func WithEndAutoReviewInputReworkSkip(v string) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.reworkSkip = v }
}

// WithSkipped sets Skipped on a new EndAutoReviewInput.
func WithEndAutoReviewInputSkipped(v bool) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.skipped = v }
}

// WithUsage sets Usage on a new EndAutoReviewInput.
func WithEndAutoReviewInputUsage(v assistantwire.CodeReviewBudgetUsage) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.usage = v }
}

// WithWorker sets Worker on a new EndAutoReviewInput.
func WithEndAutoReviewInputWorker(v proto.Session) func(*EndAutoReviewInput) {
	return func(o *EndAutoReviewInput) { o.worker = v }
}

// NewEndAutoReviewInput builds a EndAutoReviewInput request with explicit options.
func NewEndAutoReviewInput(opts ...func(*EndAutoReviewInput)) EndAutoReviewInput {
	var v EndAutoReviewInput
	for _, opt := range opts {
		opt(&v)
	}
	return v
}
