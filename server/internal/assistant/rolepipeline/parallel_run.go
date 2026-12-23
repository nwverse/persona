package rolepipeline

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ParallelHost owns the live task binding and the device calls. The pipeline
// owns the round, including recovery when there is no live producer.
type ParallelHost interface {
	DeliveryHost
	Logf(string, ...any)
	Producer(context.Context, *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool)
	StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error)
	LinkSeat(context.Context, assistantwire.RolePipelineStageSession) error
	ReleaseProducers(context.Context) error
	NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time)
}

func updateRound(ctx context.Context, h ParallelHost, now time.Time, mutate func(*assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error)) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, now, mutate)
}

// ReleaseResolvedSeats releases every read-only seat session once a parallel verification round has resolved.
func ReleaseResolvedSeats(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision) {
	if !ShouldReleaseSeats(p, stageIndex, decision) {
		return
	}
	ReleaseSeats(ctx, h, p.Stages[stageIndex].VerifySeats)
}

func ReleaseSeats(ctx context.Context, h DeliveryHost, seats []assistantwire.RolePipelineVerifySeat) {
	for _, seat := range seats {
		if seat.MachineID != "" && seat.SessionID != "" {
			h.Release(ctx, seat.MachineID, seat.SessionID)
		}
	}
}

var errSeatStartPending = errors.New("the verification seat start is not confirmed")

// PendingParallelStarts includes the window between committing the seat keys
// and starting the first goroutine. The manager polls this after a restart.
func PendingParallelStarts(p *assistantwire.RolePipeline) bool {
	if p == nil || !ParallelStageActive(p, p.Current) {
		return false
	}
	for _, seat := range p.Stages[p.Current].VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending && seat.StartKey != "" {
			return true
		}
	}
	return false
}

// ResolveRetiredSeat checks a start whose reply was lost before its round was
// retired. A pending or unreadable result keeps the release in the ledger.
func ResolveRetiredSeat(ctx context.Context, h DeliveryHost, seat assistantwire.RolePipelineVerifySeat) (assistantwire.RolePipelineVerifySeat, error) {
	if seat.StartKey == "" || seat.SessionID != "" || seat.State != assistantwire.RolePipelineSeatStatePending {
		return seat, nil
	}
	var status proto.StartStatus
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := h.Call(read, string(seat.MachineID), proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: seat.StartKey}, &status)
	if err != nil {
		return seat, err
	}
	if status.State == proto.StartStatusStarted && status.SessionID != "" {
		seat.SessionID = assistantwire.RolePipelineSessionID(status.SessionID)
		return seat, nil
	}
	if status.State == proto.StartStatusUnknown && status.RetrySafe {
		return seat, nil
	}
	return seat, errSeatStartPending
}

// Reserve every launch before a caller can acknowledge the dispatch. The
// snapshot passed to the asynchronous worker identifies exactly this round.
func queueParallel(ctx context.Context, h ManagerHost, id string, p *assistantwire.RolePipeline, now time.Time) error {
	host, ok := h.Delivery(id).(ParallelHost)
	if !ok {
		return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
	}
	saved, _, _, err := claimParallelStarts(ctx, host, p, now)
	if err != nil {
		return err
	}
	if PendingParallelStarts(saved) {
		h.ParallelDispatch(ctx, id, saved)
		return nil
	}
	for _, seat := range saved.Stages[saved.Current].VerifySeats {
		if seat.StartKey != "" && seat.SessionID != "" {
			return nil
		}
	}
	return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
}

func claimParallelStarts(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineStageSession, bool, error) {
	ref, linked := h.Producer(ctx, requested)
	if prior, ok := PriorStageSession(requested); ok && (!linked || PendingParallelStarts(requested)) {
		linked = linked && ref.MachineID == prior.MachineID && ref.SessionID == prior.SessionID && ref.Cwd == prior.Cwd
		ref = prior
	}
	head := LastProducedHead(requested)
	if head == "" || ref.MachineID == "" || ref.Cwd == "" {
		reason := "no workspace is available for the verification seats"
		if head == "" {
			reason = "there is no upstream commit to verify"
		}
		failParallelSeats(ctx, h, requested, reason)
		return nil, ref, linked, ErrConflict
	}
	index := requested.Current
	saved, _, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameParallelSeat(requested, p, "") || p.Delivery != nil || !h.On(ctx) {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		stage := &p.Stages[index]
		if len(stage.VerifySeats) == 0 {
			stage.VerifySeats = InitialSeats(stage.ParallelRoles)
		}
		changed := LockParallelHead(p, index, head)
		for i := range stage.VerifySeats {
			seat := &stage.VerifySeats[i]
			if seat.Head != head {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			if seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
				continue
			}
			if seat.StartKey != "" {
				if seat.MachineID != ref.MachineID {
					return assistantwire.RolePipelineDecision{}, false, ErrConflict
				}
				continue
			}
			seat.MachineID, seat.StartKey = ref.MachineID, proto.NewStartIdempotencyKey(now)
			seat.StartedAt = now.UTC().Truncate(time.Microsecond)
			changed = true
		}
		if changed && linked {
			BindStageSession(p, ref, now)
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	return saved, ref, linked, err
}

// DispatchParallel starts independent read-only seats on the current producer's checkout.
func DispatchParallel(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline) {
	if requested == nil || !ParallelStageActive(requested, requested.Current) {
		return
	}
	stageIndex, todoID := requested.Current, requested.TodoID
	p, ref, linked, err := claimParallelStarts(ctx, h, requested, time.Now())
	if err != nil {
		h.Logf("task %s: prepare verification seats: %v", todoID, err)
		return
	}
	head := LastProducedHead(p)
	stage := p.Stages[stageIndex]
	var pending []assistantwire.CollaborationRoleSlug
	for _, seat := range stage.VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending {
			pending = append(pending, seat.Role)
		}
	}
	if len(pending) == 0 {
		ScheduleSeatTimeout(ctx, h, stageIndex, p)
		return
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var finalP *assistantwire.RolePipeline
	var finalDec assistantwire.RolePipelineDecision
	for _, role := range pending {
		wg.Go(func() {
			seat := stage
			seat.Role, seat.ReadOnly, seat.Worktree = role, true, false
			current, err := h.Load(ctx)
			if err != nil || !sameParallelSeat(p, current, role) {
				return
			}
			if existing := findSeat(current, stageIndex, role); existing.SessionID != "" {
				linkPendingSeat(ctx, h, current, *existing, ref.Cwd)
				return
			}
			session, err := h.StartSeat(ctx, p, seat, ref, head)
			if errors.Is(err, errSeatStartPending) || err == nil && session.SessionID == "" {
				return
			}
			result := SeatStartResult{Role: role, MachineID: ref.MachineID, SessionID: assistantwire.RolePipelineSessionID(session.SessionID)}
			if err != nil {
				result.Err = err.Error()
			}
			updated, dec, uerr := updateRound(ctx, h, time.Now(), func(current *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				if !sameParallelSeat(p, current, role) {
					return assistantwire.RolePipelineDecision{}, false, ErrConflict
				}
				if result.Err != "" {
					d, changed := ApplySeatStart(current, stageIndex, result, time.Now())
					return d, changed, nil
				}
				// A session can exist before its task membership does. Persist
				// the launch receipt so a restart retries only the link.
				pending := findSeat(current, stageIndex, role)
				pending.SessionID, pending.PendingAgent = result.SessionID, session.Agent
				pending.StartedAt = time.Now().UTC().Truncate(time.Microsecond)
				return assistantwire.RolePipelineDecision{}, true, nil
			})
			if uerr != nil {
				h.Logf("task %s: verification seat %s: %v", todoID, role, uerr)
			}
			if err == nil && result.SessionID != "" {
				if uerr == nil {
					linkPendingSeat(ctx, h, updated, *findSeat(updated, stageIndex, role), ref.Cwd)
				} else if errors.Is(uerr, ErrConflict) {
					h.Release(ctx, ref.MachineID, result.SessionID)
				}
			}
			if uerr == nil && updated != nil && dec.State != "" && !dec.Waiting {
				mu.Lock()
				if finalP == nil {
					finalP, finalDec = updated, dec
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	reference := finalP
	if reference == nil {
		if latest, lerr := h.Load(ctx); lerr == nil {
			reference = latest
		}
	}
	// Clear superseded bindings too, without touching seats or replacements
	// that joined while the round was starting.
	if linked && sameStageRound(p, reference) && stage.VerifyGeneration == reference.Stages[stageIndex].VerifyGeneration {
		if err := h.ReleaseProducers(ctx); err != nil {
			h.Logf("task %s: release producers: %v", todoID, err)
		}
	}
	if finalP != nil {
		finishParallelRound(ctx, h, finalP, stageIndex, finalDec, time.Now())
		return
	}
	if sameParallelSeat(p, reference, "") {
		ScheduleSeatTimeout(ctx, h, stageIndex, reference)
	}
}

func linkPendingSeat(ctx context.Context, h ParallelHost, p *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat, cwd string) {
	link := assistantwire.RolePipelineStageSession{
		MachineID: seat.MachineID, SessionID: seat.SessionID, Cwd: cwd,
		Agent: seat.PendingAgent, ReadOnly: true, At: seat.StartedAt,
	}
	if err := h.LinkSeat(ctx, link); err != nil {
		h.Logf("task %s: verification seat %s link: %v", p.TodoID, seat.Role, err)
		return
	}
	_, _, err := updateRound(ctx, h, time.Now(), func(current *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		live := findSeat(current, p.Current, seat.Role)
		if !sameParallelSeat(p, current, "") || live == nil || live.StartKey != seat.StartKey ||
			live.SessionID != seat.SessionID || live.MachineID != seat.MachineID || !live.StartedAt.Equal(seat.StartedAt) {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		// An early receipt can have arrived while linking.
		if live.State != assistantwire.RolePipelineSeatStatePending {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		live.State, live.PendingAgent = assistantwire.RolePipelineSeatStateRunning, ""
		return assistantwire.RolePipelineDecision{}, true, nil
	})
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		h.Release(ctx, seat.MachineID, seat.SessionID)
	} else if err != nil {
		h.Logf("task %s: confirm verification seat %s link: %v", p.TodoID, seat.Role, err)
	}
}

func ScheduleSeatTimeout(ctx context.Context, h ParallelHost, stageIndex int, p *assistantwire.RolePipeline) {
	if !h.On(ctx) {
		return
	}
	ScheduleReceiptNudge(ctx, h, p)
	deadline, ok := NextSeatDeadline(p, stageIndex, SeatTimeout)
	if !ok {
		return
	}
	round := Clone(p)
	if time.Until(deadline) <= 0 {
		expireVerifySeats(ctx, h, round, 0)
		return
	}
	time.AfterFunc(time.Until(deadline), func() { expireVerifySeats(context.Background(), h, round, 0) })
}

func finishParallelRound(ctx context.Context, h ParallelHost, saved *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision, now time.Time) {
	if ParallelStageActive(saved, stageIndex) {
		ScheduleSeatTimeout(ctx, h, stageIndex, saved)
		return
	}
	if decision.State == "" {
		return
	}
	ReleaseResolvedSeats(ctx, h, saved, stageIndex, decision)
	h.NextStage(ctx, saved, decision, now)
}

// expireVerifySeats degrades timed-out seats to failed so a stuck seat never blocks the pipeline forever.
func expireVerifySeats(ctx context.Context, h ParallelHost, round *assistantwire.RolePipeline, attempt int) {
	stageIndex := round.Current
	if !h.On(ctx) {
		return
	}
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameParallelSeat(round, p, "") {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		dec, changed := ExpireSeats(p, now, SeatTimeout)
		return dec, changed, nil
	})
	if err != nil {
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrConflict) {
			h.Logf("parallel verification stage %d: check seat deadlines: %v", stageIndex, err)
			if attempt < 2 {
				time.AfterFunc(time.Minute, func() { expireVerifySeats(context.Background(), h, round, attempt+1) })
			}
		}
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}

// failParallelSeats fails every outstanding seat with reason (no upstream commit, no workspace) and settles.
func failParallelSeats(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline, reason string) {
	stageIndex := requested.Current
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameStageRound(requested, p) || !ParallelStageActive(p, stageIndex) || LastProducedHead(requested) != LastProducedHead(p) ||
			p.Stages[stageIndex].VerifyGeneration != requested.Stages[stageIndex].VerifyGeneration {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		changed := false
		for _, seat := range append([]assistantwire.RolePipelineVerifySeat(nil), p.Stages[stageIndex].VerifySeats...) {
			if sameParallelSeat(requested, p, seat.Role) && SeatFailed(p, stageIndex, seat.Role, reason, now) {
				changed = true
			}
		}
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		if dec, resolved := SettleSeats(p, now); resolved {
			return dec, true, nil
		}
		return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true, nil
	})
	if err != nil || saved == nil {
		h.Logf("parallel verification stage %d: %v", stageIndex, err)
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}
