package rolepipeline

import (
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
// closed; an external wait reads as task_waiting; a failed start or abnormal bound-session stop keeps its own honest
// state. Closing never marks an unreceived stage done.
func EffectiveState(p *assistantwire.RolePipeline, facts TaskFacts, observed assistantwire.RolePipelineEffectiveState) assistantwire.RolePipelineEffectiveState {
	if p == nil {
		return ""
	}
	if p.State == assistantwire.RolePipelineCompleted {
		return assistantwire.RolePipelineEffectiveStateCompleted
	}
	if p.State == assistantwire.RolePipelineCancelled {
		if p.ClosedReason == assistantwire.RolePipelineClosedTaskWaiting && !facts.Done && !facts.Cancelled && !facts.TakenOver {
			return assistantwire.RolePipelineEffectiveStateTaskWaiting
		}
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
	// Rerouted is true when a rework of an active review/verify stage was sent back through the pipeline's writable
	// producing stage; the caller must not also send the rework text to the read-only reviewing session.
	Rerouted bool
	// ReadOnlyBlocked is true when an active read-only review/verify stage received a rework but no earlier writable
	// producing stage exists; the caller must refuse instead of sending the rework to the read-only session.
	ReadOnlyBlocked bool
}

type TaskReviewSync = taskReviewSync

const (
	// TaskReviewParked is task_review(verdict="parked"): the task waits outside the pipeline.
	TaskReviewParked = "parked"
	// TaskReviewClosed is an owner/API closure of the task; TaskReviewTakenOver is a new agent taking it over.
	TaskReviewClosed    = "closed"
	TaskReviewTakenOver = "taken_over"
)

// stageAccepted reports whether stage index has an accepted done receipt in the current round. A blocked receipt or
// an earlier round's pass cannot make the current stage done.
func stageAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil {
		return false
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex != index || a.Kind != assistantwire.RoleReceiptDone || !a.Accepted {
			continue
		}
		if a.Round == 0 || a.Round == p.ReworkRounds+1 {
			return true
		}
	}
	return false
}

// stageEverAccepted reports whether stage index has an accepted done receipt in any round; an earlier completed
// stage stays done while a later stage is reworked.
func stageEverAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil {
		return false
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == index && a.Kind == assistantwire.RoleReceiptDone && a.Accepted {
			return true
		}
	}
	return false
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

func reopenTaskRework(p *assistantwire.RolePipeline, target int, note string, now time.Time) {
	from := p.Current
	p.ReworkRounds++
	var findings []string
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		if len([]rune(trimmed)) > 300 {
			trimmed = string([]rune(trimmed)[:300])
		}
		findings = append(findings, trimmed)
	}
	p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{FromStage: from, ToStage: target, Round: p.ReworkRounds,
		Findings: findings, Head: LastProducedHead(p), At: now})
	p.Current, p.State = target, assistantwire.RolePipelineStateRework
	p.UpdatedAt = now
}
