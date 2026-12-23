package rolepipeline

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DeliveryHost is the manager of one task. Only the manager can change task membership.
type DeliveryHost interface {
	personalStageReader
	Save(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
	Call(context.Context, string, string, any, any) error
	Link(context.Context, assistantwire.RolePipelineStageSession) error
	Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID)
}

func ownsDelivery(p *assistantwire.RolePipeline, op *assistantwire.RoleStageDelivery) bool {
	if p == nil || op == nil || p.Delivery == nil || p.Delivery.Key != op.Key || p.Current != op.Target.StageIndex {
		return false
	}
	target := p.Delivery.Target
	return p.Delivery.HotSwapKey == op.HotSwapKey && p.Delivery.StartAttemptedAt.Equal(op.StartAttemptedAt) &&
		target.MachineID == op.Target.MachineID && target.SessionID == op.Target.SessionID &&
		target.StageIndex == op.Target.StageIndex && target.At.Equal(op.Target.At)
}

// StillClaimed checks cancellation again after slow workspace preparation.
func StillClaimed(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery) bool {
	p, err := h.Load(ctx)
	if err != nil || !h.On(ctx) || !ownsDelivery(p, op) {
		return false
	}
	if settled(p) {
		p.Delivery = nil
		_, _ = h.Save(ctx, p, p.Revision, time.Now())
		return false
	}
	return delivering(p) && !deliveryBlocked(p, taskFactsOf(h, ctx))
}

// The owner verification prompt stays open until its producer handoff and
// feed item commit. Only the claim saved with that exact feedback round may
// proceed through its own prompt. All independent gates still apply.
func deliveryBlocked(p *assistantwire.RolePipeline, facts TaskFacts) bool {
	if d := p.Delivery; facts.DecisionOpen && facts.VerificationKey != "" && d != nil &&
		p.State == assistantwire.RolePipelineStateRework && d.PriorState == p.State && len(p.Reworks) > 0 &&
		d.HotSwapKey == "" && deliveryRecovery(p, d.Key) == nil {
		last := p.Reworks[len(p.Reworks)-1]
		if last.RequestKey == facts.VerificationKey && last.Round == p.ReworkRounds && last.ToStage == p.Current &&
			d.Target.StageIndex == p.Current && last.At.Equal(d.Target.At) {
			facts.DecisionOpen = false
		}
	}
	return factsBlockAuto(facts)
}

func settled(p *assistantwire.RolePipeline) bool {
	return !p.ArchivedAt.IsZero() || isTerminalState(p)
}

func delivering(p *assistantwire.RolePipeline) bool {
	return p != nil && !p.HandedOffToSupervisor && p.ArchivedAt.IsZero() && p.Current >= 0 && p.Current < len(p.Stages) && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

func sameStageLaunch(p, cur *assistantwire.RolePipeline) bool {
	if !sameStageRound(p, cur) || pendingHotSwapKey(p, p.Current) != pendingHotSwapKey(cur, cur.Current) {
		return false
	}
	a, b := p.Stages[p.Current], cur.Stages[cur.Current]
	return a.Role == b.Role && a.Runtime == b.Runtime && a.Launcher == b.Launcher && a.Model == b.Model &&
		a.ReadOnly == b.ReadOnly && a.Worktree == b.Worktree && a.VerifyGeneration == b.VerifyGeneration &&
		a.Kind == b.Kind && a.Prompt == b.Prompt && a.Contract == b.Contract &&
		!PersonalStage(cur) && len(b.ParallelRoles) == 0
}

// Fence workspace preparation and worker start. An owner that discovers
// a closed gate before dispatch can relinquish its unsubmitted attempt.
// Once the RPC runs, only a node receipt can resolve the attempt.
func setStartAttempt(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, at time.Time) error {
	saved, _, err := Update(func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(cur *assistantwire.RolePipeline, rev int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, rev, now)
		}, time.Now().UTC(), func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			if !sameStageLaunch(p, cur) || !ownsDelivery(cur, p.Delivery) ||
				!at.IsZero() && (!h.On(ctx) || !delivering(cur) || deliveryBlocked(cur, taskFactsOf(h, ctx))) {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			cur.Delivery.StartAttemptedAt = at
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	if err == nil {
		p.Delivery.StartAttemptedAt = saved.Delivery.StartAttemptedAt
	}
	return err
}

func deliveryRecovery(p *assistantwire.RolePipeline, key proto.StartIdempotencyKey) *assistantwire.RolePipelineRecoveryOp {
	for i := range p.RecoveryOps {
		op := &p.RecoveryOps[i]
		if op.EffectKey == string(key) && op.DocCreatedAt.Equal(p.CreatedAt) &&
			(op.Action == assistantwire.RolePipelineRecoveryActionRetryStage || op.Action == assistantwire.RolePipelineRecoveryActionUnblock) {
			return op
		}
	}
	return nil
}

// ClaimDelivery fences concurrent dispatchers before the node sees any work.
func ClaimDelivery(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) (*assistantwire.RolePipeline, error) {
	return ClaimDeliveryWithKey(ctx, h, p, target, previous, "", now)
}

// ClaimDeliveryWithKey fences concurrent dispatchers using a caller-chosen stable idempotency key (empty generates
// one), so a recovered handoff reuses the same node-side deduplication key instead of sending under a new one.
func ClaimDeliveryWithKey(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, key string, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, _ := PriorStageSession(p)
	if previous != "" && prev.SessionID != previous {
		prev = LiveStageSession(p, target.MachineID, previous, "", target.Cwd)
	}
	return claimStageDelivery(ctx, h, p, target, previous, key, now, prev)
}

func claimStageDelivery(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, key string, now time.Time, from assistantwire.RolePipelineStageSession) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) || !delivering(p) || p.Current != target.StageIndex || p.Delivery != nil || factsBlockAuto(taskFactsOf(h, ctx)) {
		return nil, ErrConflict
	}
	next := Clone(p)
	target.At = now
	deliveryKey := proto.StartIdempotencyKey(textfmt.Clip(textfmt.OneLine(key), 200))
	if deliveryKey == "" {
		deliveryKey = proto.NewStartIdempotencyKey(now)
	}
	if recovery := deliveryRecovery(next, deliveryKey); recovery != nil {
		if !recovery.Pending || recovery.DeliveryTarget != nil || !recoveryTargetMatches(next, *recovery) {
			return nil, ErrConflict
		}
		recovery.DeliveryTarget = &target
	}
	next.Delivery = &assistantwire.RoleStageDelivery{Key: deliveryKey, PriorState: p.State, Target: target, Previous: previous, HotSwapKey: pendingHotSwapKey(next, target.StageIndex)}
	if target.SessionID == "" && from.MachineID != "" {
		next.Delivery.StartFrom = &from
	}
	return h.Save(ctx, next, p.Revision, now)
}

// PrepareDelivery attaches a durable handoff claim to next before it is saved, so the rework state and the locked
// routing intent commit with the same compare-and-set write. It does not touch the store.
func PrepareDelivery(next *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) error {
	if !delivering(next) || next.Current != target.StageIndex || next.Delivery != nil {
		return ErrConflict
	}
	target.At = now
	next.Delivery = &assistantwire.RoleStageDelivery{Key: proto.NewStartIdempotencyKey(now), PriorState: next.State, Target: target, Previous: previous, HotSwapKey: pendingHotSwapKey(next, target.StageIndex)}
	return nil
}

func releaseDelivery(ctx context.Context, h DeliveryHost, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) error {
	if checked, ok := h.(interface {
		ReleaseDelivery(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) error
	}); ok {
		return checked.ReleaseDelivery(ctx, machine, session)
	}
	h.Release(ctx, machine, session)
	return nil
}

// FinishDelivery commits only the operation that still owns the stage. An unknown
// outcome stays claimed until the node confirms it. Never replay a write here.
func FinishDelivery(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, session assistantwire.RolePipelineSessionID, agent string, refusal error, now time.Time) error {
	p, err := h.Load(ctx)
	if err != nil {
		return err
	}
	if !h.On(ctx) || !ownsDelivery(p, op) {
		return ErrConflict
	}
	target := p.Delivery.Target
	p.Delivery = nil
	if settled(p) {
		if target.SessionID == "" && session != "" && session != op.Previous {
			if err := releaseDelivery(ctx, h, target.MachineID, session); err != nil {
				return err
			}
		}
		if _, err := h.Save(ctx, p, p.Revision, now); err != nil {
			return err
		}
		return ErrConflict
	}
	if p.State == assistantwire.RolePipelineNeedsUser {
		p.State = op.PriorState
	}
	if !delivering(p) {
		return ErrConflict
	}
	if refusal != nil {
		_, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: refusal.Error()}, now)
		if err != nil {
			return err
		}
		if recovery := deliveryRecovery(p, op.Key); recovery != nil && recovery.DeliveredAt.IsZero() &&
			(len(recovery.RetiredSeats) == 0 || !recovery.SeatsReleasedAt.IsZero()) {
			// An authoritative refusal closes this key unsuccessfully, including
			// claims an older manager had marked complete before the RPC.
			recovery.Pending, recovery.Stale = false, true
			recovery.ClaimedAt, recovery.ClaimUntil, recovery.CompletedAt = time.Time{}, time.Time{}, time.Time{}
		}
		_, err = h.Save(ctx, p, p.Revision, now)
		return err
	}
	if target.SessionID == "" {
		if session == "" || session == op.Previous {
			return ErrConflict
		}
		target.SessionID = session
		if agent != "" {
			target.Agent = agent
		}
		if err = h.Link(ctx, target); err != nil {
			return err
		}
	}
	BindStageSession(p, target, now)
	if recovery := deliveryRecovery(p, op.Key); recovery != nil {
		// Commit the dispatch kind and receipt in the same CAS as the stage
		// binding. A crash before recovery settlement cannot turn a start
		// into a send to the just-created session.
		original := op.Target
		recovery.DeliveryTarget = &original
		recovery.DeliveredAt, recovery.DeliveredSession = now, target.SessionID
	}
	if swap := pendingHotSwap(p, p.Current); swap != nil && ownsHotSwapDelivery(op, *swap) {
		swap.HandoffSent = true
	}
	if _, err = h.Save(ctx, p, p.Revision, now); err != nil {
		// Cancellation can be followed by a replacement while Link is in flight.
		if cur, e := h.Load(ctx); e == nil && cur != nil && (settled(cur) || !cur.CreatedAt.Equal(p.CreatedAt)) &&
			op.Target.SessionID == "" && !StageBoundToAgent(cur, target.MachineID, target.SessionID) {
			return errors.Join(err, releaseDelivery(ctx, h, target.MachineID, target.SessionID))
		}
		return err
	}
	if op.Previous != "" && op.Previous != target.SessionID {
		h.Release(ctx, target.MachineID, op.Previous)
	}
	return nil
}

// RecoveryHost checks the receipt of a keyed start before adopting it.
type RecoveryHost interface {
	DeliveryHost
	CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error
}

// ReconcileDelivery checks the node before adopting or retrying a start. A
// missing receipt alone cannot establish that a submitted request never ran.
func ReconcileDelivery(ctx context.Context, h RecoveryHost, p *assistantwire.RolePipeline, now time.Time, managers ...ManagerHost) error {
	if !h.On(ctx) || p == nil {
		return nil
	}
	if p.Delivery == nil {
		if NeedsReceiptWatch(p) {
			return SelfHealReceiptMissing(ctx, h, p, now)
		}
		return nil
	}
	op := p.Delivery
	target := op.Target
	unsent := op.StartFrom != nil && op.StartAttemptedAt.IsZero()
	if delivering(p) && !unsent && now.Sub(target.At) > 5*time.Minute {
		waiting := Clone(p)
		waiting.State, waiting.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		if _, err := h.Save(ctx, waiting, p.Revision, now); err != nil {
			return err
		}
	}
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if target.SessionID != "" {
		var echo proto.SessionEchoStatus
		err := h.Call(read, string(target.MachineID), proto.MethodSessionEchoStatus, proto.SessionEchoParams{SessionID: wireids.SessionID(target.SessionID), ClientMsgID: wireids.ClientMsgID(op.Key)}, &echo)
		if err != nil {
			return err
		}
		if echo.State == proto.EchoSeen {
			return FinishDelivery(ctx, h, op, target.SessionID, "", nil, now)
		}
		if echo.State != proto.EchoKnownUnseen || now.Sub(target.At) < time.Minute {
			return nil
		}
	} else {
		var status proto.StartStatus
		err := h.Call(read, string(target.MachineID), proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: op.Key}, &status)
		if err != nil {
			return err
		}
		if status.State == proto.StartStatusStarted && status.SessionID != "" {
			target.SessionID = assistantwire.RolePipelineSessionID(status.SessionID)
			if target.SessionID == op.Previous {
				return ErrConflict
			}
			return FinishDelivery(ctx, h, op, target.SessionID, "", h.CheckRecovered(ctx, target), now)
		}
		if status.State != proto.StartStatusUnknown || !unsent && !status.RetrySafe {
			return nil
		}
		if op.StartFrom != nil && len(managers) > 0 && delivering(p) && !deliveryBlocked(p, taskFactsOf(h, ctx)) {
			issued, err := op.Key.IssuedAt()
			if err == nil && now.Sub(issued) < proto.StartIdempotencyKeep {
				return replayStageStart(ctx, managers[0], p)
			}
		}
		if !status.RetrySafe && !settled(p) || now.Sub(target.At) < 5*time.Minute {
			return nil
		}
	}
	return FinishDelivery(ctx, h, op, "", "", errors.New("the computer did not receive the stage handoff"), now)
}

// SendStage uses the same operation key for sending and later echo lookup.
func SendStage(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, text string, unknown func(error) bool) error {
	return SendStageWithKey(ctx, h, p, target, text, unknown, "")
}

// SendStageWithKey sends the stage message under the caller's stable key (empty generates one), so a retried
// recovery reuses the same client message id the node deduplicates.
func SendStageWithKey(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, text string, unknown func(error) bool, key string) error {
	claimed, err := ClaimDeliveryWithKey(ctx, h, p, target, "", key, time.Now())
	if err != nil {
		return err
	}
	return SendClaimedStage(ctx, h, claimed.Delivery, text, unknown)
}

// SendClaimedStage sends the stage message for a delivery claim already persisted with the document. A definite
// refusal finishes the claim as a blocked receipt; an unknown outcome leaves the claim for ReconcileDelivery.
func SendClaimedStage(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, text string, unknown func(error) bool) error {
	if op == nil || !StillClaimed(ctx, h, op) {
		return ErrConflict
	}
	target := op.Target
	send, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var reply struct {
		OK     bool `json:"ok"`
		Queued bool `json:"queued"`
		Waits  bool `json:"waits_on_computer"`
	}
	err := h.Call(send, string(target.MachineID), assistantwire.DeviceSessionSend, map[string]any{"session_id": string(target.SessionID), "client_msg_id": string(op.Key), "text": text}, &reply)
	if err != nil && (unknown(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return err
	}
	if err == nil && (reply.Queued || reply.Waits) {
		return nil
	}
	if err == nil && !reply.OK {
		err = errors.New("the computer did not accept the stage handoff")
	}
	finishErr := FinishDelivery(context.WithoutCancel(ctx), h, op, target.SessionID, "", err, time.Now())
	return errors.Join(err, finishErr)
}

// Outstanding snapshots only unresolved deliveries while the manager holds its cache lock.
func Outstanding(byTodo map[string]*assistantwire.RolePipeline) map[string]*assistantwire.RolePipeline {
	var out map[string]*assistantwire.RolePipeline
	for id, p := range byTodo {
		if p != nil && (p.Delivery != nil || NeedsReceiptWatch(p) || hasPendingRecovery(p) || PendingParallelStarts(p)) {
			if out == nil {
				out = map[string]*assistantwire.RolePipeline{}
			}
			out[id] = Clone(p)
		}
	}
	return out
}

// PrepareWorkspace runs after the claim so concurrent dispatch cannot create two worktrees.
func PrepareWorkspace(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, prev assistantwire.RolePipelineStageSession, create func() (string, error)) (string, error) {
	var cwd string
	writer, sameCheckout := WriterFor(p, prev)
	if prev.Worktree || sameCheckout && writer.Worktree {
		cwd = prev.Cwd
	}
	if cwd == "" {
		var err error
		cwd, err = create()
		if err != nil {
			if saveErr := FinishDelivery(ctx, h, p.Delivery, "", "", err, time.Now()); saveErr != nil {
				return "", saveErr
			}
			return "", err
		}
	}
	if cwd != p.Delivery.Target.Cwd {
		// Recovery may settle its dispatch claim while the worktree is being
		// prepared. Merge only the prepared path into that same delivery.
		_, _, err := Update(func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
			func(cur *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
				return h.Save(ctx, cur, expected, now)
			}, time.Now(), func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				if !sameStageRound(p, cur) || !ownsDelivery(cur, p.Delivery) || !delivering(cur) {
					return assistantwire.RolePipelineDecision{}, false, ErrConflict
				}
				cur.Delivery.Target.Cwd = cwd
				return assistantwire.RolePipelineDecision{}, true, nil
			})
		if err != nil {
			return "", err
		}
		p.Delivery.Target.Cwd = cwd
	}
	return cwd, nil
}

// SameLinkTime compares the exact assignment at the store's timestamp precision.
func SameLinkTime(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}
