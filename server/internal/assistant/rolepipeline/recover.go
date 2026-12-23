package rolepipeline

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrStaleRevision says the pipeline changed since the caller loaded it and the recovery action was not applied.
var ErrStaleRevision = errors.New("pipeline revision conflict")

// ErrNotAllowed says the recovery action does not apply to the pipeline's current state.
var ErrNotAllowed = errors.New("pipeline action not allowed")

// ErrSupervisorNotify says the supervisor notification could not be queued or delivered.
var ErrSupervisorNotify = errors.New("the supervisor notification could not be queued")

// errRecoveryStale is the internal marker that the operation's target drifted and must be abandoned, distinct from
// a transient side-effect conflict that leaves the operation pending for retry.
var errRecoveryStale = errors.New("recovery target stale")

const (
	// recoveryClaimLease bounds how long one caller owns a recovery side effect before a crashed owner's claim may be
	// reclaimed. The side effect itself uses a stable idempotency key, so reclaiming it is safe.
	recoveryClaimLease = 45 * time.Second
	recoveryWaitMost   = 3 * time.Second
)

type localizedSentinel struct {
	kind error
	text string
}

func (e localizedSentinel) Error() string { return e.text }
func (e localizedSentinel) Unwrap() error { return e.kind }

type localizedCause struct {
	text  string
	cause error
}

func (e localizedCause) Error() string { return e.text }
func (e localizedCause) Unwrap() error { return e.cause }

func localizedErr(kind error, lang, key string, args ...i18n.Args) error {
	var a i18n.Args
	if len(args) > 0 {
		a = args[0]
	}
	return localizedSentinel{kind: kind, text: i18n.T(i18n.Lang(lang), key, a)}
}

func staleRevisionErr(lang string) error {
	return localizedErr(ErrStaleRevision, lang, "assistant-role_pipeline.err_revision_conflict")
}

func actionNotAllowedErr(lang string) error {
	return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_action_not_allowed")
}

func invalidActionErr(lang string) error {
	return localizedErr(ErrInvalid, lang, "assistant-role_pipeline.err_action_invalid")
}

func invalidRecoveryStateErr(lang, key string) error {
	return localizedErr(ErrInvalid, lang, key)
}

func recoveryStaleErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_recovery_stale")
}

func recoveryInProgressErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_recovery_in_progress")
}

func recoveryNotFoundErr(lang string) error {
	return localizedErr(ErrNotFound, lang, "assistant-role_pipeline.err_not_found")
}

func recoveryConflictErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_conflict")
}

// localizeRecoveryError keeps an already localized error and converts a bare sentinel into a localized message.
func localizeRecoveryError(err error, lang string) error {
	if err == nil {
		return nil
	}
	var ls localizedSentinel
	if errors.As(err, &ls) {
		return err
	}
	switch {
	case errors.Is(err, errRecoveryStale):
		return recoveryStaleErr(lang)
	case errors.Is(err, ErrSupervisorNotify):
		return localizedErr(ErrSupervisorNotify, lang, "assistant-role_pipeline.err_supervisor_notify_failed")
	case errors.Is(err, ErrStaleRevision):
		return staleRevisionErr(lang)
	case errors.Is(err, ErrNotAllowed):
		return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_action_not_allowed")
	case errors.Is(err, ErrInvalid):
		return localizedErr(ErrInvalid, lang, "assistant-role_pipeline.err_action_invalid")
	case errors.Is(err, ErrNotFound):
		return recoveryNotFoundErr(lang)
	case errors.Is(err, ErrConflict):
		return recoveryConflictErr(lang)
	}
	return localizedCause{text: i18n.T(i18n.Lang(lang), "assistant-role_pipeline.err_recovery_failed"), cause: err}
}

// KeyedRedispatchHost is the optional surface a recovery host implements to receive the operation's stable delivery
// key with a stage redispatch.
type KeyedRedispatchHost interface {
	RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error
}

// RecoverHost is the manager surface the recovery orchestrator needs for side effects and live task facts.
type RecoverHost interface {
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat)
	Lang(ctx context.Context) string
	TaskFacts(ctx context.Context, todoID string) TaskFacts
	RetryStart(ctx context.Context, todoID string) (bool, error)
	Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	NudgeReceipt(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	NotifySupervisor(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error
	SkipReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

type recoveryResult struct {
	Changed       bool
	Replayed      bool
	Action        assistantwire.RolePipelineRecoveryAction
	ParallelReset bool
	ReleaseSeats  bool
	EffectKey     string
}

// RecoveryResult is the planned recovery outcome shape (an alias keeps the package's exported-record count at zero).
type RecoveryResult = recoveryResult

func isTerminalState(p *assistantwire.RolePipeline) bool {
	return p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled
}

func activeStateOf(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p.HandoffPriorState == assistantwire.RolePipelineRunning || p.HandoffPriorState == assistantwire.RolePipelineStateRework {
		return p.HandoffPriorState
	}
	return stageActiveState(p)
}

func clearBlocked(p *assistantwire.RolePipeline) {
	p.HandedOffToSupervisor, p.HandoffPriorState, p.HandoffNote = false, "", ""
	p.Supervisor, p.HandoffNotifiedAt = "", time.Time{}
	p.ReceiptNudge = nil
}

func taskFactsClosed(f TaskFacts) bool {
	return f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed
}

func parallelStageOf(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	st := p.Stages[p.Current]
	return len(st.ParallelRoles) > 0 || len(st.VerifySeats) > 0
}

func currentBoundStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	ss, ok := StageSessionFor(p, p.Current)
	return ok && ss.SessionID != "" && ss.MachineID != ""
}

// recoveryActionAllowed is the single action-eligibility predicate shared by recovery validation and the projected
// suggested_actions, so a recommendation is never refused by the recovery endpoint.
func recoveryActionAllowed(p *assistantwire.RolePipeline, action assistantwire.RolePipelineRecoveryAction, facts TaskFacts, lang string) error {
	if p == nil {
		return recoveryNotFoundErr(lang)
	}
	if !action.Valid() {
		return invalidActionErr(lang)
	}
	if action == assistantwire.RolePipelineRecoveryActionArchive {
		return nil
	}
	if !p.ArchivedAt.IsZero() || taskFactsClosed(facts) || isTerminalState(p) {
		return actionNotAllowedErr(lang)
	}
	if action != assistantwire.RolePipelineRecoveryActionHandoffSupervisor &&
		(facts.Waiting || facts.OwnerHeld || facts.DecisionOpen) {
		return actionNotAllowedErr(lang)
	}
	if action == assistantwire.RolePipelineRecoveryActionSkipReview {
		if p.State != assistantwire.RolePipelinePendingReview {
			return actionNotAllowedErr(lang)
		}
		return nil
	}
	if action == assistantwire.RolePipelineRecoveryActionRetryStart {
		if !facts.StartFailed || p.Current != 0 || p.PersonalTurn != nil || p.Delivery != nil || facts.SessionActive ||
			p.State == assistantwire.RolePipelinePendingReview {
			return actionNotAllowedErr(lang)
		}
		return nil
	}
	if facts.StartFailed || p.Delivery != nil || p.State == assistantwire.RolePipelinePendingReview {
		return actionNotAllowedErr(lang)
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return actionNotAllowedErr(lang)
	}
	switch action {
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if facts.SupervisorSession == "" {
			return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_no_supervisor")
		}
		if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework &&
			p.State != assistantwire.RolePipelineNeedsUser && p.State != assistantwire.RolePipelineReady {
			return actionNotAllowedErr(lang)
		}
		return nil
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock,
		assistantwire.RolePipelineRecoveryActionNudgeReceipt:
	default:
		return invalidActionErr(lang)
	}
	if facts.DecisionOpen {
		return actionNotAllowedErr(lang)
	}
	if action == assistantwire.RolePipelineRecoveryActionNudgeReceipt {
		if handoffClaimed(p) || parallelStageOf(p) {
			return actionNotAllowedErr(lang)
		}
		if !currentBoundStage(p) {
			return invalidRecoveryStateErr(lang, "assistant-role_pipeline.err_no_bound_session")
		}
		if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
			n := currentNudge(p)
			if p.State != assistantwire.RolePipelineNeedsUser || n == nil || !n.Escalated {
				return actionNotAllowedErr(lang)
			}
		}
		return nil
	}
	if action == assistantwire.RolePipelineRecoveryActionUnblock {
		n := currentNudge(p)
		if p.State != assistantwire.RolePipelineNeedsUser && !(n != nil && n.Escalated) && !handoffClaimed(p) {
			return actionNotAllowedErr(lang)
		}
	}
	return nil
}

// ApplyRecovery validates and applies one user recovery action to a working copy of p. It is pure: the caller records
// the pending operation, saves the document with compare-and-set and performs the side effect the result asks for.
func ApplyRecovery(p *assistantwire.RolePipeline, in assistantwire.RolePipelineRecoverRequest, facts TaskFacts, now time.Time) (RecoveryResult, error) {
	lang := facts.Lang
	if p == nil {
		return RecoveryResult{}, recoveryNotFoundErr(lang)
	}
	if !in.Action.Valid() {
		return RecoveryResult{}, invalidActionErr(lang)
	}
	key := textfmt.Clip(textfmt.OneLine(in.IdempotencyKey), 200)
	if key != "" {
		for i := len(p.RecoveryOps) - 1; i >= 0; i-- {
			op := p.RecoveryOps[i]
			if op.Key != key {
				continue
			}
			if op.Action != in.Action {
				return RecoveryResult{}, actionNotAllowedErr(lang)
			}
			if !op.Pending {
				if op.Stale {
					return RecoveryResult{}, recoveryStaleErr(lang)
				}
				return RecoveryResult{Replayed: true}, nil
			}
		}
	}
	if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
		return RecoveryResult{}, staleRevisionErr(lang)
	}
	if err := recoveryActionAllowed(p, in.Action, facts, lang); err != nil {
		return RecoveryResult{}, err
	}
	result := RecoveryResult{Changed: true, Action: in.Action}
	switch in.Action {
	case assistantwire.RolePipelineRecoveryActionRetryStage:
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		if parallelStageOf(p) {
			p.State = activeStateOf(p)
			clearBlocked(p)
			EnterParallelStage(p, p.Current)
			result.ParallelReset = true
		} else {
			p.State = activeStateOf(p)
			clearBlocked(p)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		p.State = assistantwire.RolePipelineRunning
		clearBlocked(p)
		p.ClosedReason, p.ClosedAt = "", time.Time{}
		if parallelStageOf(p) {
			EnterParallelStage(p, p.Current)
			result.ParallelReset = true
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		ss, _ := StageSessionFor(p, p.Current)
		if p.State == assistantwire.RolePipelineNeedsUser {
			p.State = activeStateOf(p)
		}
		clearBlocked(p)
		lastKey := string(proto.NewStartIdempotencyKey(now))
		p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
			StageIndex: p.Current, Round: p.ReworkRounds + 1,
			MachineID: string(ss.MachineID), SessionID: string(ss.SessionID),
			Count: 1, Max: ReceiptNudgeMax, Attempts: 1,
			LastKey: lastKey, LastAt: now, NextAt: now.Add(ReceiptNudgeDelay),
		}
		result.EffectKey = lastKey
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionUnblock:
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		if parallelStageOf(p) {
			p.State = activeStateOf(p)
			clearBlocked(p)
			EnterParallelStage(p, p.Current)
			result.ParallelReset = true
		} else {
			p.State = activeStateOf(p)
			clearBlocked(p)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		p.ReceiptNudge = nil
		p.HandedOffToSupervisor, p.HandoffPriorState, p.HandoffNote, p.Supervisor, p.HandoffNotifiedAt = false, "", "", "", time.Time{}
		if FinalPassed(p) {
			p.PersonalTurn = nil
			p.State = assistantwire.RolePipelineCompleted
			p.ClosedReason, p.ClosedAt = "", time.Time{}
		} else if !CloseForTask(p, assistantwire.RolePipelineClosedTaskAccepted, now) {
			return RecoveryResult{}, actionNotAllowedErr(lang)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		p.HandoffPriorState = activeStateOf(p)
		p.HandedOffToSupervisor = true
		p.Supervisor = facts.SupervisorSession
		p.HandoffNote = textfmt.Clip(textfmt.OneLine(in.Note), 300)
		p.HandoffNotifiedAt = time.Time{}
		p.ReceiptNudge = nil
		if p.State == assistantwire.RolePipelineNeedsUser || p.State == assistantwire.RolePipelineReady {
			p.State = p.HandoffPriorState
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionArchive:
		if !p.ArchivedAt.IsZero() {
			return RecoveryResult{Replayed: true}, nil
		}
		p.ArchivedAt = now
		p.PersonalTurn = nil
		clearBlocked(p)
		if p.State != assistantwire.RolePipelineCompleted && p.State != assistantwire.RolePipelineCancelled {
			CloseForTask(p, assistantwire.RolePipelineClosedArchived, now)
		}
		p.UpdatedAt = now
		result.ReleaseSeats = true
	default:
		return RecoveryResult{}, invalidActionErr(lang)
	}
	return result, nil
}

// SyncTaskReviewByID applies a task lifecycle review transition for todoID when the task exists.
func SyncTaskReviewByID(ctx context.Context, host ManagerHost, exists func(string) bool, todoID, verdict string, now time.Time) {
	if !exists(todoID) {
		return
	}
	if _, err := SyncTaskReviewRequest(ctx, host, todoID, verdict, "", nil, "", now); err != nil {
		host.Logf("task %s: task_review pipeline sync: %v", todoID, err)
	}
}

func findRecoveryOp(p *assistantwire.RolePipeline, key string) int {
	if p == nil || key == "" {
		return -1
	}
	for i := len(p.RecoveryOps) - 1; i >= 0; i-- {
		if p.RecoveryOps[i].Key == key {
			return i
		}
	}
	return -1
}

// HasPendingRecovery reports whether p carries an unresolved recovery operation.
func HasPendingRecovery(p *assistantwire.RolePipeline) bool { return hasPendingRecovery(p) }

func hasPendingRecovery(p *assistantwire.RolePipeline) bool {
	if p == nil {
		return false
	}
	for _, op := range p.RecoveryOps {
		if op.Pending && !op.Stale {
			return true
		}
	}
	return false
}

func newRecoveryOp(p *assistantwire.RolePipeline, in assistantwire.RolePipelineRecoverRequest, res RecoveryResult, oldSeats []assistantwire.RolePipelineVerifySeat, now time.Time) assistantwire.RolePipelineRecoveryOp {
	op := assistantwire.RolePipelineRecoveryOp{
		Key: textfmt.Clip(textfmt.OneLine(in.IdempotencyKey), 200), Action: in.Action, Revision: p.Revision,
		At: now, Pending: true, DocCreatedAt: p.CreatedAt, Note: textfmt.Clip(textfmt.OneLine(in.Note), 300),
		EffectKey: res.EffectKey, Supervisor: p.Supervisor,
	}
	if op.Key == "" {
		op.Key = string(proto.NewStartIdempotencyKey(now))
	}
	if op.EffectKey == "" {
		op.EffectKey = op.Key
	}
	if p.Current >= 0 && p.Current < len(p.Stages) {
		st := p.Stages[p.Current]
		op.StageIndex, op.StageID, op.ReworkRounds, op.StageGeneration = p.Current, st.ID, p.ReworkRounds, st.VerifyGeneration
	}
	if ss, ok := StageSessionFor(p, p.Current); ok {
		op.MachineID, op.SessionID = string(ss.MachineID), string(ss.SessionID)
	}
	if res.ParallelReset || res.ReleaseSeats {
		op.RetiredSeats = append([]assistantwire.RolePipelineVerifySeat(nil), oldSeats...)
	}
	return op
}

func recordPendingRecovery(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) {
	if op.Key == "" {
		return
	}
	p.RecoveryOps = append(p.RecoveryOps, op)
	for len(p.RecoveryOps) > 20 {
		drop := -1
		for i, existing := range p.RecoveryOps {
			if !existing.Pending {
				drop = i
				break
			}
		}
		if drop < 0 {
			break // never drop an unresolved pending operation
		}
		p.RecoveryOps = append(p.RecoveryOps[:drop], p.RecoveryOps[drop+1:]...)
	}
}

func releaseStageSeats(ctx context.Context, host RecoverHost, todoID string, p *assistantwire.RolePipeline) {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return
	}
	host.ReleaseSeats(ctx, todoID, p.Stages[p.Current].VerifySeats)
}

func recoveryTargetMatches(cur *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) bool {
	if cur == nil || !cur.CreatedAt.Equal(op.DocCreatedAt) {
		return false
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionArchive:
		if cur.ArchivedAt.IsZero() {
			return false
		}
		return cur.State == assistantwire.RolePipelineCompleted ||
			cur.State == assistantwire.RolePipelineCancelled && cur.ClosedReason == assistantwire.RolePipelineClosedArchived
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		return cur.Current == op.StageIndex && cur.ReworkRounds == op.ReworkRounds &&
			(cur.State == assistantwire.RolePipelineCompleted ||
				cur.State == assistantwire.RolePipelineCancelled && cur.ClosedReason == assistantwire.RolePipelineClosedTaskAccepted)
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		return cur.HandedOffToSupervisor && cur.Supervisor == op.Supervisor && cur.Current == op.StageIndex
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		return cur.Current == op.StageIndex && cur.ReworkRounds == op.ReworkRounds
	}
	if cur.Current != op.StageIndex || cur.ReworkRounds != op.ReworkRounds || cur.Current < 0 || cur.Current >= len(cur.Stages) {
		return false
	}
	st := cur.Stages[cur.Current]
	if st.ID != op.StageID || st.VerifyGeneration != op.StageGeneration {
		return false
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock:
		return cur.State == assistantwire.RolePipelineRunning || cur.State == assistantwire.RolePipelineStateRework
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		if cur.State != assistantwire.RolePipelineRunning && cur.State != assistantwire.RolePipelineStateRework {
			return false
		}
		if cur.ReceiptNudge == nil || cur.ReceiptNudge.LastKey != op.EffectKey || cur.ReceiptNudge.Escalated {
			return false
		}
		ss, ok := StageSessionFor(cur, cur.Current)
		if !ok || string(ss.MachineID) != op.MachineID || string(ss.SessionID) != op.SessionID {
			return false
		}
		return true
	}
	return false
}

// claimReady reports whether op has no live execution lease and may be claimed now.
func claimReady(op assistantwire.RolePipelineRecoveryOp, now time.Time) bool {
	return op.ClaimedAt.IsZero() || !now.Before(op.ClaimUntil)
}

// claimRecoveryOp leases the pending operation to this caller with compare-and-set. Only one caller wins.
func claimRecoveryOp(ctx context.Context, host RecoverHost, todoID, key string, now time.Time) (*assistantwire.RolePipeline, error) {
	for attempt := 0; attempt < 8; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, err
		}
		if cur == nil {
			return nil, ErrNotFound
		}
		idx := findRecoveryOp(cur, key)
		if idx < 0 || !cur.RecoveryOps[idx].Pending || cur.RecoveryOps[idx].Stale {
			return nil, ErrConflict
		}
		if !claimReady(cur.RecoveryOps[idx], now) {
			return nil, ErrConflict
		}
		next := Clone(cur)
		next.RecoveryOps[idx].ClaimedAt = now
		next.RecoveryOps[idx].ClaimUntil = now.Add(recoveryClaimLease)
		saved, err := host.Save(ctx, next, cur.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return saved, nil
	}
	return nil, ErrConflict
}

func releaseRecoveryClaim(ctx context.Context, host RecoverHost, todoID, key string, claimedAt time.Time, now time.Time) {
	for attempt := 0; attempt < 4; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil || cur == nil {
			return
		}
		idx := findRecoveryOp(cur, key)
		if idx < 0 || !cur.RecoveryOps[idx].Pending || !cur.RecoveryOps[idx].ClaimedAt.Equal(claimedAt) {
			return
		}
		next := Clone(cur)
		next.RecoveryOps[idx].ClaimedAt, next.RecoveryOps[idx].ClaimUntil = time.Time{}, time.Time{}
		if _, err := host.Save(ctx, next, cur.Revision, now); !errors.Is(err, ErrConflict) {
			return
		}
	}
}

func markRecoveryStale(ctx context.Context, host RecoverHost, todoID, key string, claimedAt time.Time, now time.Time) {
	for attempt := 0; attempt < 4; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil || cur == nil {
			return
		}
		idx := findRecoveryOp(cur, key)
		if idx < 0 || !cur.RecoveryOps[idx].Pending {
			return
		}
		if !claimedAt.IsZero() && !cur.RecoveryOps[idx].ClaimedAt.Equal(claimedAt) {
			return
		}
		next := Clone(cur)
		next.RecoveryOps[idx].Pending, next.RecoveryOps[idx].Stale = false, true
		next.RecoveryOps[idx].ClaimedAt, next.RecoveryOps[idx].ClaimUntil = time.Time{}, time.Time{}
		if _, err := host.Save(ctx, next, cur.Revision, now); !errors.Is(err, ErrConflict) {
			return
		}
	}
}

// completeRecoveryOp finalizes the claimed operation after its side effect succeeded.
func completeRecoveryOp(ctx context.Context, host RecoverHost, todoID, key string, claimedAt time.Time,
	op assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	for attempt := 0; attempt < 8; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, err
		}
		if cur == nil {
			return nil, ErrNotFound
		}
		idx := findRecoveryOp(cur, key)
		if idx < 0 {
			return cur, nil
		}
		curOp := cur.RecoveryOps[idx]
		if !curOp.Pending {
			if curOp.Stale {
				return cur, recoveryStaleErr("")
			}
			return cur, nil
		}
		if !curOp.ClaimedAt.Equal(claimedAt) {
			return nil, ErrConflict
		}
		next := Clone(cur)
		next.RecoveryOps[idx].Pending = false
		next.RecoveryOps[idx].CompletedAt = now
		next.RecoveryOps[idx].ClaimedAt, next.RecoveryOps[idx].ClaimUntil = time.Time{}, time.Time{}
		if op.Action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor && next.HandedOffToSupervisor &&
			next.Supervisor == op.Supervisor && next.HandoffNotifiedAt.IsZero() {
			next.HandoffNotifiedAt = now
		}
		saved, err := host.Save(ctx, next, cur.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return saved, nil
	}
	return nil, ErrConflict
}

// waitRecoveryOp waits briefly for the current claimant of the same key to finish. It returns done=true when the op
// is finalized (or stale), ready=true when the claim expired and the caller may retry claiming it.
func waitRecoveryOp(ctx context.Context, host RecoverHost, todoID, key string, now time.Time, lang string) (*assistantwire.RolePipeline, bool, error) {
	deadline := time.Now().Add(recoveryWaitMost)
	for {
		cur, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, false, err
		}
		if cur == nil {
			return nil, false, recoveryNotFoundErr(lang)
		}
		idx := findRecoveryOp(cur, key)
		if idx < 0 {
			return nil, false, recoveryInProgressErr(lang)
		}
		op := cur.RecoveryOps[idx]
		if !op.Pending {
			if op.Stale {
				return cur, false, recoveryStaleErr(lang)
			}
			return cur, true, nil
		}
		if claimReady(op, now) {
			return nil, false, nil
		}
		if time.Now().After(deadline) {
			return nil, false, recoveryInProgressErr(lang)
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func recoveryEffectDone(cur *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp, facts TaskFacts) bool {
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		return cur.ReceiptNudge != nil && cur.ReceiptNudge.LastKey == op.EffectKey && !cur.ReceiptNudge.SentAt.IsZero()
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		return cur.HandedOffToSupervisor && cur.Supervisor == op.Supervisor && !cur.HandoffNotifiedAt.IsZero()
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		return !facts.StartFailed && !taskFactsClosed(facts)
	}
	return false
}

func performRecoverySideEffect(ctx context.Context, host RecoverHost, todoID string, p *assistantwire.RolePipeline,
	op assistantwire.RolePipelineRecoveryOp, now time.Time, lang string) error {
	if !recoveryTargetMatches(p, op) {
		return errRecoveryStale
	}
	facts := host.TaskFacts(ctx, todoID)
	facts.Lang = lang
	if recoveryEffectDone(p, op, facts) {
		return nil
	}
	if len(op.RetiredSeats) > 0 {
		host.ReleaseSeats(ctx, todoID, op.RetiredSeats)
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionArchive:
		return nil
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock:
		if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
			return errRecoveryStale
		}
		if factsBlockAuto(facts) {
			return errRecoveryStale
		}
		if keyed, ok := host.(KeyedRedispatchHost); ok {
			return keyed.RedispatchWithKey(ctx, todoID, p, op.EffectKey, now)
		}
		return host.Redispatch(ctx, todoID, p, now)
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		if taskFactsClosed(facts) || facts.Superseded || facts.Waiting || facts.OwnerHeld || facts.DecisionOpen {
			return errRecoveryStale
		}
		if facts.SessionActive {
			return actionNotAllowedErr(lang)
		}
		if !facts.StartFailed {
			return nil
		}
		started, err := host.RetryStart(ctx, todoID)
		if err != nil {
			return err
		}
		if !started {
			return actionNotAllowedErr(lang)
		}
		return nil
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		if factsBlockAuto(facts) {
			return errRecoveryStale
		}
		if p.ReceiptNudge == nil {
			return ErrConflict
		}
		return host.NudgeReceipt(ctx, todoID, p, now)
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if !p.HandedOffToSupervisor || p.Supervisor == "" || p.Supervisor != op.Supervisor {
			return errRecoveryStale
		}
		return host.NotifySupervisor(ctx, todoID, p, op.EffectKey, op.Note, now)
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		return host.SkipReview(ctx, todoID, p, now)
	default:
		return invalidActionErr(lang)
	}
}

// finishRecoveryOp validates the claimed operation's target against the current document, runs its side effect once
// and finalizes the operation. It returns replayed=false only for a fresh operation this call just created.
func finishRecoveryOp(ctx context.Context, host RecoverHost, todoID, key string, claimed *assistantwire.RolePipeline,
	now time.Time, lang string, fresh bool) (*assistantwire.RolePipeline, bool, error) {
	idx := findRecoveryOp(claimed, key)
	if idx < 0 {
		return claimed, false, ErrConflict
	}
	op := claimed.RecoveryOps[idx]
	claimedAt := op.ClaimedAt
	if !op.Pending {
		if op.Stale {
			return claimed, false, recoveryStaleErr(lang)
		}
		return claimed, true, nil
	}
	cur, err := host.Load(ctx, todoID)
	if err != nil {
		releaseRecoveryClaim(ctx, host, todoID, key, claimedAt, now)
		return nil, false, err
	}
	if cur == nil {
		releaseRecoveryClaim(ctx, host, todoID, key, claimedAt, now)
		return nil, false, recoveryNotFoundErr(lang)
	}
	facts := host.TaskFacts(ctx, todoID)
	facts.Lang = lang
	if !recoveryTargetMatches(cur, op) {
		markRecoveryStale(ctx, host, todoID, key, claimedAt, now)
		return cur, false, recoveryStaleErr(lang)
	}
	if recoveryEffectDone(cur, op, facts) {
		latest, cerr := completeRecoveryOp(ctx, host, todoID, key, claimedAt, op, now)
		if cerr != nil {
			releaseRecoveryClaim(ctx, host, todoID, key, claimedAt, now)
			return nil, false, cerr
		}
		return latest, !fresh, nil
	}
	if err := performRecoverySideEffect(ctx, host, todoID, cur, op, now, lang); err != nil {
		if errors.Is(err, errRecoveryStale) || errors.Is(err, ErrNotAllowed) {
			// Target drift or a now-applicable guard means this old operation must never execute against the newer
			// document.
			markRecoveryStale(ctx, host, todoID, key, claimedAt, now)
			if errors.Is(err, errRecoveryStale) {
				return cur, false, recoveryStaleErr(lang)
			}
			return cur, false, localizeRecoveryError(err, lang)
		}
		// A transient side-effect failure keeps the operation pending so the same key can resume it.
		releaseRecoveryClaim(ctx, host, todoID, key, claimedAt, now)
		return nil, false, localizeRecoveryError(err, lang)
	}
	latest, err := completeRecoveryOp(ctx, host, todoID, key, claimedAt, op, now)
	if err != nil {
		releaseRecoveryClaim(ctx, host, todoID, key, claimedAt, now)
		return nil, false, err
	}
	return latest, !fresh, nil
}

// Recover applies one recovery request with compare-and-set and runs the dispatch, reminder or start retry the action
// requires. A stale expected_revision is refused without writing. Side-effect execution is leased to exactly one
// caller by compare-and-set; same-key replays wait for or observe that single execution instead of running it again.
// The operation persists its target document/stage and stable effect key so a pending operation can never act on a
// later stage or send under a new key.
func Recover(ctx context.Context, host RecoverHost, todoID string, in assistantwire.RolePipelineRecoverRequest, now time.Time) (*assistantwire.RolePipeline, bool, error) {
	lang := host.Lang(ctx)
	userKey := textfmt.Clip(textfmt.OneLine(in.IdempotencyKey), 200)
	if !in.Action.Valid() {
		return nil, false, invalidActionErr(lang)
	}
	key := userKey
	if key == "" {
		key = string(proto.NewStartIdempotencyKey(now))
	}
	fresh := false
	for attempt := 0; attempt < 32; attempt++ {
		p, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, false, err
		}
		if p == nil {
			return nil, false, recoveryNotFoundErr(lang)
		}
		if idx := findRecoveryOp(p, key); idx >= 0 {
			op := p.RecoveryOps[idx]
			if op.Action != in.Action {
				return nil, false, actionNotAllowedErr(lang)
			}
			if !op.Pending {
				if op.Stale {
					return p, false, recoveryStaleErr(lang)
				}
				return p, true, nil
			}
			if claimReady(op, now) {
				claimed, cerr := claimRecoveryOp(ctx, host, todoID, key, now)
				if errors.Is(cerr, ErrConflict) {
					continue
				}
				if cerr != nil {
					return nil, false, cerr
				}
				return finishRecoveryOp(ctx, host, todoID, key, claimed, now, lang, fresh)
			}
			cur, done, werr := waitRecoveryOp(ctx, host, todoID, key, now, lang)
			if werr != nil {
				return nil, false, werr
			}
			if done {
				return cur, true, nil
			}
			continue
		}
		if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
			return nil, false, staleRevisionErr(lang)
		}
		facts := host.TaskFacts(ctx, todoID)
		facts.Lang = lang
		oldSeats := []assistantwire.RolePipelineVerifySeat(nil)
		if p.Current >= 0 && p.Current < len(p.Stages) {
			oldSeats = append(oldSeats, p.Stages[p.Current].VerifySeats...)
		}
		res, rerr := ApplyRecovery(p, in, facts, now)
		if rerr != nil {
			return nil, false, rerr
		}
		if res.Replayed || !res.Changed {
			return p, res.Replayed, nil
		}
		next := p
		op := newRecoveryOp(next, in, res, oldSeats, now)
		op.Key = key
		recordPendingRecovery(next, op)
		saved, serr := host.Save(ctx, next, next.Revision, now)
		if errors.Is(serr, ErrConflict) {
			continue
		}
		if serr != nil {
			return nil, false, serr
		}
		fresh = true
		_ = saved
		continue
	}
	return nil, false, recoveryInProgressErr(lang)
}

// SupervisorSignalResult reports whether the supervisor signal was queued (or already told) as a recovery error.
func SupervisorSignalResult(queued bool) error {
	if queued {
		return nil
	}
	return ErrSupervisorNotify
}

// SkipReviewAllowed reports whether a pipeline can have its review skipped: a genuine passed completion or an
// honestly accepted unpassed closure, never an archived or still-open document.
func SkipReviewAllowed(p *assistantwire.RolePipeline) bool {
	return p != nil && (p.State == assistantwire.RolePipelineCompleted ||
		p.State == assistantwire.RolePipelineCancelled && p.ClosedReason == assistantwire.RolePipelineClosedTaskAccepted)
}

// ReconcileRecovery resumes or abandons pending recovery operations on startup and during the periodic sweep. An
// operation whose lease is still live is left to its owner.
func ReconcileRecovery(ctx context.Context, host RecoverHost, todoID string, now time.Time) error {
	p, err := host.Load(ctx, todoID)
	if err != nil || p == nil {
		return err
	}
	var errs []error
	for _, op := range append([]assistantwire.RolePipelineRecoveryOp(nil), p.RecoveryOps...) {
		if !op.Pending || op.Stale {
			continue
		}
		if !claimReady(op, now) {
			continue
		}
		if _, _, err := Recover(ctx, host, todoID, assistantwire.RolePipelineRecoverRequest{Action: op.Action, IdempotencyKey: op.Key}, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
