package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SupervisorResult records what a task's supervisor found at the current stage (task_review's stage), for a
// stage that never started or that was handed to it, and moves the pipeline on under the stage's own contract. by is the
// supervising conversation, as the caller proved it, never as the arguments name it. The answer says where the pipeline
// is now. A refusal changes nothing; the same result sent again is recorded once.
func SupervisorResult(ctx context.Context, h ManagerHost, todoID, by string, in *assistantwire.RolePipelineStageResult, now time.Time) (string, error) {
	if in == nil {
		return "", errors.New("stage: say which stage, its round, the verdict and what you looked at")
	}
	if !h.On(ctx) {
		return "", ErrOff
	}
	supervisor := assistantwire.RolePipelineSessionID(by)
	for range casAttempts {
		p, err := h.Load(ctx, todoID)
		if err != nil {
			return "", fmt.Errorf("read the collaboration pipeline: %w", err)
		}
		if p == nil {
			return "", ErrNotFound
		}
		if supervisorRecorded(p, supervisor, in) {
			return "This result was recorded already. " + whereNow(p), nil
		}
		decision, err := decideForSupervisor(p, supervisor, in, now)
		if err != nil {
			return "", err
		}
		saved, err := h.Save(ctx, p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue // read it again: the stage may have gone on meanwhile
		}
		if err != nil {
			return "", err
		}
		h.Logf("task %s: stage %d settled by its supervisor: %s", todoID, in.StageIndex+1, in.Verdict)
		saved = releaseManagerSeats(ctx, h, todoID, saved, now)
		if err := AdvanceStage(ctx, h, todoID, saved, decision, now); err != nil {
			h.Logf("task %s: follow up the supervisor's stage result: %v", todoID, err)
			return "Your result was recorded, but what follows could not be started: " + err.Error(), nil
		}
		return OutcomeFor(decision, "").Note, nil
	}
	return "", ErrConflict
}

// decideForSupervisor applies in to p. The stage's contract decides as it does for an Agent's own receipt; a parallel
// stage is answered as a whole, one receipt for each seat of a fresh round.
func decideForSupervisor(p *assistantwire.RolePipeline, by assistantwire.RolePipelineSessionID, in *assistantwire.RolePipelineStageResult, now time.Time) (assistantwire.RolePipelineDecision, error) {
	reviewed := strings.TrimSpace(in.Reviewed)
	if err := supervisorMaySettle(p, in); err != nil {
		return assistantwire.RolePipelineDecision{}, err
	}
	if reviewed == "" {
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: reviewed must say what you looked at (files, commit, checks run); it is kept with the result", ErrInvalid)
	}
	stage := p.Stages[p.Current]
	verdict := in.Verdict
	switch {
	case verdict != assistantwire.RoleVerdictPass && verdict != assistantwire.RoleVerdictChanges:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: verdict must be pass or changes", ErrInvalid)
	case stage.Contract.Verdict && verdict == assistantwire.RoleVerdictChanges && len(cleanRoleFindings(in.Findings)) == 0:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: changes needs findings: what the earlier stage has to fix", ErrInvalid)
	case !stage.Contract.Verdict && verdict == assistantwire.RoleVerdictChanges:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: stage %d does not review anything; it can only pass", ErrInvalid, p.Current+1)
	case !stage.Contract.Verdict:
		verdict = ""
	}
	p.State = activeStateOf(p)
	clearBlocked(p)
	p.PersonalTurn = nil // its late receipt is refused, as after a role switch
	receipt := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: assistantwire.RoleReceiptDone, Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: verdict,
		Summary: reviewed, Findings: in.Findings, Supervisor: by,
	}
	if !parallelStageOf(p) {
		return Decide(p, receipt, now)
	}
	retainSeats(p, p.Stages[p.Current].VerifySeats)
	EnterParallelStage(p, p.Current)
	var decision assistantwire.RolePipelineDecision
	for _, role := range slices.Clone(stage.ParallelRoles) {
		receipt.SeatRole = role
		var err error
		if decision, err = Decide(p, receipt, now); err != nil {
			return decision, err
		}
	}
	return decision, nil
}

// supervisorMaySettle refuses a result for another stage or round than the one the pipeline is at, and for a stage an
// Agent has: that Agent's own report counts, unless the pipeline was handed to the supervisor.
func supervisorMaySettle(p *assistantwire.RolePipeline, in *assistantwire.RolePipelineStageResult) error {
	if !p.ArchivedAt.IsZero() || isTerminalState(p) || p.State == assistantwire.RolePipelinePendingReview {
		return fmt.Errorf("%w: no stage is waiting for a result. %s", ErrNotAllowed, whereNow(p))
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return ErrInvalid
	}
	if in.StageIndex != p.Current || in.Round != p.ReworkRounds+1 {
		return fmt.Errorf("%w: the pipeline is not at stage_index %d, round %d. %s", ErrNotAllowed, in.StageIndex, in.Round, whereNow(p))
	}
	if p.Delivery != nil {
		return fmt.Errorf("%w: an Agent is being started on this stage right now. %s", ErrConflict, whereNow(p))
	}
	if handoffClaimed(p) || stageNotStarted(p) {
		return nil
	}
	return fmt.Errorf("%w: stage %d is %s's, and only that Agent reports it. Ask it, or have the owner hand the pipeline to you", ErrNotAllowed, p.Current+1, p.Stages[p.Current].Role)
}

// stageNotStarted reports that the current stage is blocked because it could not be started: no Agent ever had it in this
// round. Documents from before the reason was kept are told by the missing binding.
func stageNotStarted(p *assistantwire.RolePipeline) bool {
	if p.State != assistantwire.RolePipelineNeedsUser || len(p.Attempts) == 0 {
		return false
	}
	last := p.Attempts[len(p.Attempts)-1]
	if last.StageIndex != p.Current || last.Kind != assistantwire.RoleReceiptBlocked || !last.At.Equal(p.BlockedAt) {
		return false
	}
	if last.NotStarted != "" {
		return true
	}
	entered := p.CreatedAt
	for _, a := range p.Attempts {
		if a.Accepted && a.At.After(entered) {
			entered = a.At
		}
	}
	session, bound := StageSessionFor(p, p.Current)
	return !parallelStageOf(p) && (!bound || session.At.Before(entered))
}

// supervisorRecorded finds in among the results this supervisor handed in before.
func supervisorRecorded(p *assistantwire.RolePipeline, by assistantwire.RolePipelineSessionID, in *assistantwire.RolePipelineStageResult) bool {
	return by != "" && slices.ContainsFunc(p.Attempts, func(a assistantwire.RolePipelineAttempt) bool {
		return a.Accepted && a.Supervisor == by && a.StageIndex == in.StageIndex && a.Round == in.Round &&
			(a.Verdict == in.Verdict || a.Verdict == "") && a.Head == strings.ToLower(strings.TrimSpace(in.Head)) &&
			a.Summary == strings.TrimSpace(in.Reviewed)
	})
}

// whereNow tells a supervisor what to name in its next result.
func whereNow(p *assistantwire.RolePipeline) string {
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return fmt.Sprintf("The pipeline is %s.", p.State)
	}
	return fmt.Sprintf("The pipeline is %s at stage %d/%d (%s): stage_index %d, round %d.", p.State, p.Current+1, len(p.Stages),
		p.Stages[p.Current].Role, p.Current, p.ReworkRounds+1)
}

// reviewHead is the commit a review of stage has to name; empty for a stage that makes one.
func reviewHead(p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage) string {
	if !stage.Contract.Verdict {
		return ""
	}
	return LastProducedHead(p)
}
