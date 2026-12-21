package rolepipeline

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskFacts is the task-side half of the unified pipeline projection: what the to-do's lifecycle and wait state say
// right now. The manager fills it from the Todo and the pipeline rules fuse it with the stored document and the live
// bound stage session.
type taskFacts struct {
	Done        bool
	Cancelled   bool
	StartFailed bool
	Waiting     bool
	TakenOver   bool
}

type TaskFacts = taskFacts

// ObservesLive reports whether a live session can refine the pipeline's effective state: only an active stage that
// is not waiting on a handoff claim has a bound worker whose turn can stop without a receipt.
func ObservesLive(p *assistantwire.RolePipeline) bool {
	return p != nil && p.Delivery == nil &&
		(p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

// ObserveSessions classifies the bound current-stage session(s) against the pipeline's active state. It returns the
// empty effective state when the session is working/waiting normally or when its state does not tell (unknown or no
// bound session), leaving the stored running/rework state untouched. It never treats silence or a normal stop as a
// passed stage: a session that ended without an error and without delivering a receipt is receipt_missing.
func ObserveSessions(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) assistantwire.RolePipelineEffectiveState {
	if p == nil || !ObservesLive(p) || p.Current < 0 || p.Current >= len(p.Stages) {
		return ""
	}
	refs := map[[2]string]bool{}
	st := p.Stages[p.Current]
	for _, seat := range st.VerifySeats {
		if seat.SessionID != "" {
			refs[[2]string{string(seat.MachineID), string(seat.SessionID)}] = true
		}
	}
	if ss, ok := StageSessionFor(p, p.Current); ok && ss.SessionID != "" {
		refs[[2]string{string(ss.MachineID), string(ss.SessionID)}] = true
	}
	matched := make([]proto.Session, 0, len(sessions))
	for _, c := range sessions {
		if len(refs) == 0 || refs[[2]string{c.MachineID, c.SessionID}] {
			matched = append(matched, c)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	var limited, interrupted, active, stopped bool
	for _, c := range matched {
		switch {
		case usagelimit.Waiting(c, now):
			limited = true
		case c.TurnError != "":
			interrupted = true
		case sessionActive(c):
			active = true
		case c.State == proto.StateUnread || c.State == proto.StateIdle || c.State == proto.StateOffline:
			stopped = true
		}
	}
	switch {
	case limited:
		return assistantwire.RolePipelineEffectiveStateUsageLimit
	case interrupted:
		return assistantwire.RolePipelineEffectiveStateInterrupted
	case active:
		return ""
	case stopped:
		return assistantwire.RolePipelineEffectiveStateReceiptMissing
	default:
		return ""
	}
}

func sessionActive(c proto.Session) bool {
	return c.State == proto.StateWorking || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || livesnapshot.AgentWaits(c)
}

// EffectiveState fuses the stored pipeline state with task facts and an observed bound-session state. A completed
// pipeline stays completed; a task's acceptance, cancellation, closure or takeover of an active pipeline reads as
// closed; an external wait (including a parked task) reads as task_waiting without closing the pipeline, so the stages
// and receipts remain recoverable when the wait ends; a failed start or abnormal bound-session stop keeps its own
// honest state. Closing never marks an unreceived stage done.
func EffectiveState(p *assistantwire.RolePipeline, facts TaskFacts, observed assistantwire.RolePipelineEffectiveState) assistantwire.RolePipelineEffectiveState {
	if p == nil {
		return ""
	}
	if p.State == assistantwire.RolePipelineCompleted {
		return assistantwire.RolePipelineEffectiveStateCompleted
	}
	if p.State == assistantwire.RolePipelineCancelled {
		if p.ClosedReason != "" {
			return assistantwire.RolePipelineEffectiveStateClosed
		}
		return assistantwire.RolePipelineEffectiveStateCancelled
	}
	switch {
	case facts.StartFailed:
		return assistantwire.RolePipelineEffectiveStateFailed
	case facts.Done || facts.Cancelled || facts.TakenOver:
		return assistantwire.RolePipelineEffectiveStateClosed
	case facts.Waiting:
		return assistantwire.RolePipelineEffectiveStateTaskWaiting
	case ObservesLive(p) && observed != "":
		return observed
	default:
		return assistantwire.RolePipelineEffectiveState(p.State)
	}
}

// BaseEffectiveState is EffectiveState with no task facts or live session observation, used by SummaryOf; the manager
// overlays task facts and bound-session observations through EffectiveState in its hydration pass.
func BaseEffectiveState(p *assistantwire.RolePipeline) assistantwire.RolePipelineEffectiveState {
	return EffectiveState(p, TaskFacts{}, "")
}

// CloseForTask settles an active pipeline out of its active states for reason, preserving every attempt and accepted
// receipt as recorded. A completed or already cancelled pipeline is unchanged.
func CloseForTask(p *assistantwire.RolePipeline, reason string, now time.Time) bool {
	if p == nil || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	p.PersonalTurn = nil
	p.State = assistantwire.RolePipelineCancelled
	p.ClosedReason = reason
	p.ClosedAt = now
	p.UpdatedAt = now
	return true
}

// TaskReviewSync reports what task_review did to the pipeline.
type taskReviewSync struct {
	Changed  bool
	Dispatch bool
	// Rerouted is true when a rework was routed through the pipeline's writable producing stage; the caller must not
	// also send the rework text to the reviewing session (which may be read-only).
	Rerouted bool
	// ReadOnlyBlocked is true when a read-only review/verify stage received a rework but no earlier writable
	// producing stage exists; the caller must refuse instead of sending the rework to the read-only session.
	ReadOnlyBlocked bool
	// BudgetExhausted is true when the pipeline's MaxReworkRounds no longer allows another rework; the caller must
	// refuse with an explicit error instead of sending the work to a read-only or depleted stage.
	BudgetExhausted bool
}

type TaskReviewSync = taskReviewSync

const (
	// TaskReviewParked is task_review(verdict="parked"): parking is a temporary external wait on the task, never a
	// pipeline closure, so the pipeline document and its stages remain recoverable.
	TaskReviewParked = "parked"
	// TaskReviewClosed is an owner/API closure of the task; TaskReviewTakenOver is a new agent taking it over.
	TaskReviewClosed    = "closed"
	TaskReviewTakenOver = "taken_over"
)

// attemptPassed reports whether a is a genuine accepted done receipt for stage index in round. A verdict stage must
// have passed; a changes verdict or a blocked receipt is never a pass.
func attemptPassed(p *assistantwire.RolePipeline, index int, a assistantwire.RolePipelineAttempt, currentOnly bool) bool {
	if p == nil || a.StageIndex != index || a.Kind != assistantwire.RoleReceiptDone || !a.Accepted {
		return false
	}
	if currentOnly && !(a.Round == p.ReworkRounds+1 || a.Round == 0 && p.ReworkRounds == 0) {
		return false
	}
	if index >= 0 && index < len(p.Stages) {
		st := p.Stages[index]
		if st.Contract.Verdict || st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify {
			if a.Verdict != assistantwire.RoleVerdictPass {
				return false
			}
		}
	}
	return true
}

// parallelStagePassed reports whether every parallel verification seat genuinely passed the current produced head,
// with an accepted pass receipt in the current round for each seat.
func parallelStagePassed(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	st := p.Stages[index]
	if len(st.VerifySeats) == 0 {
		return false
	}
	want := LastProducedHead(p)
	if want == "" {
		return false
	}
	for _, seat := range st.VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePassed || seat.Head != want {
			return false
		}
		receipt := false
		for _, a := range p.Attempts {
			if strings.EqualFold(string(a.Role), string(seat.Role)) && a.Head == want && a.Verdict == assistantwire.RoleVerdictPass &&
				attemptPassed(p, index, a, true) {
				receipt = true
				break
			}
		}
		if !receipt {
			return false
		}
	}
	return true
}

// stageAccepted reports whether stage index has a genuine passing done receipt in the current round. A blocked
// receipt, a changes verdict, an earlier round's pass or a parallel group whose seats did not all pass never makes
// the current stage done.
func stageAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	if len(p.Stages[index].VerifySeats) > 0 {
		return parallelStagePassed(p, index)
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == index && attemptPassed(p, index, a, true) {
			return true
		}
	}
	return false
}

// stageEverAccepted reports whether stage index genuinely passed in some round; an earlier completed stage stays
// done while a later stage is reworked, but a changes/blocked receipt or a partially passed parallel group never did.
func stageEverAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	if len(p.Stages[index].VerifySeats) > 0 {
		return parallelStagePassed(p, index)
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == index && attemptPassed(p, index, a, false) {
			return true
		}
	}
	return false
}

// ReadOnlyStageActive reports whether the pipeline's current stage is read-only and cannot receive a normal rework.
func ReadOnlyStageActive(p *assistantwire.RolePipeline) bool {
	return activeReadOnlyStage(p)
}

// activeReworkTarget is the writable producing stage an active review/verify stage returns to when task_review
// reworks it. It returns false for a writable stage (whose normal rework goes through the task's working agent) or
// when no earlier writable stage exists.
func activeReadOnlyStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	st := p.Stages[p.Current]
	return st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify || st.Contract.Verdict
}

func activeReworkTarget(p *assistantwire.RolePipeline) (int, bool) {
	if !activeReadOnlyStage(p) {
		return -1, false
	}
	for i := p.Current - 1; i >= 0; i-- {
		earlier := p.Stages[i]
		if !earlier.ReadOnly && !earlier.Contract.Verdict {
			return i, true
		}
	}
	return -1, false
}

func reopenTaskRework(p *assistantwire.RolePipeline, target int, note string, checks []assistantwire.ReviewCheck, now time.Time) {
	from := p.Current
	p.ReworkRounds++
	fullNote := strings.TrimSpace(note)
	var findings []string
	if fullNote != "" {
		findings = append(findings, fullNote)
	}
	for _, c := range checks {
		if c.Met {
			continue
		}
		line := strings.TrimSpace(c.Criterion)
		if ev := strings.TrimSpace(c.Evidence); ev != "" {
			if line != "" {
				line += ": "
			}
			line += ev
		}
		if line != "" && !slices.Contains(findings, line) {
			findings = append(findings, line)
		}
	}
	evidence := make([]assistantwire.ReviewCheck, len(checks))
	copy(evidence, checks)
	p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{FromStage: from, ToStage: target, Round: p.ReworkRounds,
		Findings: findings, Checks: evidence, Head: LastProducedHead(p), ArtifactRef: lastAcceptedArtifact(p), Summary: fullNote, At: now})
	// A new round invalidates the prior parallel verification group; its old sessions are released by the manager.
	if from >= 0 && from < len(p.Stages) && len(p.Stages[from].ParallelRoles) > 0 {
		p.Stages[from].VerifySeats = InitialSeats(p.Stages[from].ParallelRoles)
	}
	p.Current, p.State = target, assistantwire.RolePipelineStateRework
	p.UpdatedAt = now
}

func lastAcceptedArtifact(p *assistantwire.RolePipeline) string {
	if p == nil {
		return ""
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.Accepted && a.ArtifactRef != "" {
			return a.ArtifactRef
		}
	}
	return ""
}
