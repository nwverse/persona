package rolepipeline

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var ErrInvalid = errors.New("the role pipeline is not valid")

const (
	rolePipelineStagesMost   = 6
	rolePipelineReworksMost  = 10
	BodyMost                 = 64 << 10
	rolePipelinePromptMost   = 2000
	rolePipelineFindingsMost = 12
)

var roleSlug = lazyre.New(`^@[a-z][a-z0-9-]{0,31}$`)

func ValidRole(role string) bool { return roleSlug.MatchString(role) }

// Normalize validates a creation request into the ready document. Stage kinds may be any of the six
// capabilities; the role's metadata supplies its kinds, runtime, readonly ceiling, worktree support and default
// contract when the request omits them. One to six stages are allowed, with no special final review requirement.
func Normalize(todoID string, title string, in assistantwire.RolePipelineStartRequest, maxRework int, now time.Time, roles []assistantwire.CollaborationRole) (*assistantwire.RolePipeline, error) {
	if len(in.Stages) == 0 || len(in.Stages) > rolePipelineStagesMost {
		return nil, fmt.Errorf("%w: give between 1 and %d stages", ErrInvalid, rolePipelineStagesMost)
	}
	stages := make([]assistantwire.RolePipelineStage, 0, len(in.Stages))
	for i, st := range in.Stages {
		pos := i + 1
		st.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(st.Role))))
		if !ValidRole(string(st.Role)) {
			return nil, fmt.Errorf("%w: stage %d needs a role such as @dev", ErrInvalid, pos)
		}
		role, known := Find(roles, string(st.Role))
		if !known {
			return nil, fmt.Errorf("%w: stage %d role %s is not in the configured collaboration roles", ErrInvalid, pos, st.Role)
		}
		kind := strings.TrimSpace(string(st.Kind))
		if kind == "" {
			kind = string(role.Kind)
		}
		if kind == "" {
			kind = role.Capability
		}
		if kind == "" {
			kind = assistantwire.RoleStageCustom
		}
		if !ValidKind(kind) {
			return nil, fmt.Errorf("%w: stage %d kind must be investigate, design, implement, verify, review or custom", ErrInvalid, pos)
		}
		st.Kind = assistantwire.RolePipelineStageKind(kind)
		if role.ReadOnly {
			if st.Worktree || kind == assistantwire.RoleStageImplement {
				return nil, fmt.Errorf("%w: stage %d role %s is read-only and cannot write in a worktree", ErrInvalid, pos, st.Role)
			}
			st.ReadOnly, st.Worktree = true, false
		} else if st.Worktree && !role.Worktree {
			return nil, fmt.Errorf("%w: stage %d role %s does not support a worktree", ErrInvalid, pos, st.Role)
		}
		if st.ReadOnly && (st.Worktree || kind == assistantwire.RoleStageImplement) {
			return nil, fmt.Errorf("%w: stage %d is read-only and cannot write", ErrInvalid, pos)
		}
		if kind == assistantwire.RoleStageImplement && !st.ReadOnly {
			st.Worktree = true
		}
		if st.ID == "" {
			st.ID = assistantwire.RolePipelineStageID(fmt.Sprintf("stage-%d-%s", pos, kind))
		}
		st.Prompt = strings.TrimSpace(st.Prompt)
		if st.Prompt == "" {
			return nil, fmt.Errorf("%w: stage %d needs a prompt", ErrInvalid, pos)
		}
		if len([]rune(st.Prompt)) > rolePipelinePromptMost {
			return nil, fmt.Errorf("%w: stage %d prompt is too long", ErrInvalid, pos)
		}
		if ContractIsZero(st.Contract) {
			if !ContractIsZero(role.DefaultContract) {
				st.Contract = role.DefaultContract
			} else {
				st.Contract = ContractForKind(kind)
			}
		}
		if st.PersonalAgent != nil {
			if st.Worktree || st.PersonalAgent.AccountID == "" {
				return nil, fmt.Errorf("%w: stage %d needs a personal Agent account and cannot require a local worktree", ErrInvalid, pos)
			}
			st.Launcher, st.Runtime, st.Model = "", "", ""
			stages = append(stages, st)
			continue
		}
		if st.Launcher == "" {
			st.Launcher = role.Launcher
		}
		if st.Runtime == "" {
			st.Runtime = role.Runtime
		}
		if st.Model == "" {
			st.Model = role.Model
		}
		stages = append(stages, st)
	}
	rounds := maxRework
	if in.MaxReworkRounds != nil {
		rounds = *in.MaxReworkRounds
	}
	if rounds < 0 || rounds > rolePipelineReworksMost {
		return nil, fmt.Errorf("%w: max_rework_rounds must be 0 to %d", ErrInvalid, rolePipelineReworksMost)
	}
	return &assistantwire.RolePipeline{
		TodoID: assistantwire.RolePipelineTodoID(todoID), Title: title, Stages: stages, MaxReworkRounds: rounds,
		State: assistantwire.RolePipelineRunning, Current: 0, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// Decide is the pure progression rule: contract, then pass, rework or wait. It appends the attempt and
// returns what changed; a refused receipt (a bad stage, a commit that is not the one reviewed) leaves the document
// untouched and says why.
func Decide(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
		return decision, fmt.Errorf("%w: the pipeline is %s", ErrInvalid, p.State)
	}
	if in.StageIndex != p.Current {
		return decision, fmt.Errorf("%w: stage_index must be the current stage %d", ErrInvalid, p.Current)
	}
	if in.Kind != assistantwire.RoleReceiptDone && in.Kind != assistantwire.RoleReceiptBlocked {
		return decision, fmt.Errorf("%w: kind must be done or blocked", ErrInvalid)
	}
	stage := p.Stages[p.Current]
	in.Head = strings.ToLower(strings.TrimSpace(in.Head))
	in.ArtifactRef = strings.TrimSpace(in.ArtifactRef)
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Findings = cleanRoleFindings(in.Findings)
	attempt := assistantwire.RolePipelineAttempt{
		StageIndex: p.Current, Role: stage.Role, Kind: in.Kind, Round: p.ReworkRounds + 1,
		Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: in.Verdict, Summary: in.Summary,
		Findings: in.Findings, At: now,
	}
	if p.PersonalTurn != nil {
		attempt.PersonalSession = p.PersonalTurn.SessionKey
		p.PersonalTurn = nil
	}
	refuse := func(reason string) (assistantwire.RolePipelineDecision, error) {
		attempt.Accepted, attempt.Reason = false, reason
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return decision, fmt.Errorf("%w: %s", ErrInvalid, reason)
	}
	if in.Kind == assistantwire.RoleReceiptBlocked {
		attempt.Accepted, attempt.Reason = false, "blocked"
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.State = assistantwire.RolePipelineNeedsUser
		p.UpdatedAt = now
		decision.State, decision.Reason = p.State, "blocked"
		return decision, nil
	}
	if stage.Contract.Commit {
		if !fullCommitID(in.Head) {
			return refuse("a full commit head (40 or 64 hex characters) is required")
		}
		if stage.Contract.Verdict {
			want := LastProducedHead(p)
			if want != "" && want != in.Head {
				return refuse(fmt.Sprintf("the stage must name the exact produced commit %s", want))
			}
		}
	}
	if stage.Contract.Artifact && in.ArtifactRef == "" {
		return refuse("an artifact_ref is required")
	}
	if stage.Contract.Summary || !stage.Contract.Commit && !stage.Contract.Artifact && !stage.Contract.Verdict {
		if in.Summary == "" && in.ArtifactRef == "" {
			return refuse("a summary or artifact_ref is required")
		}
	}
	if stage.Contract.Verdict {
		if in.Verdict != assistantwire.RoleVerdictPass && in.Verdict != assistantwire.RoleVerdictChanges {
			return refuse("verdict must be pass or changes")
		}
	}
	if stage.Contract.Verdict && in.Verdict == assistantwire.RoleVerdictChanges {
		attempt.Accepted = true
		if p.ReworkRounds >= p.MaxReworkRounds {
			attempt.Reason = "rework budget exhausted"
			p.Attempts = appendAttempt(p.Attempts, attempt)
			p.State = assistantwire.RolePipelineNeedsUser
			p.UpdatedAt = now
			decision.State, decision.Reason = p.State, attempt.Reason
			return decision, nil
		}
		to := -1
		if in.ReworkToStage != nil {
			if *in.ReworkToStage < 0 || *in.ReworkToStage >= p.Current {
				return refuse("rework_to_stage must name an earlier stage")
			}
			to = *in.ReworkToStage
		}
		if to < 0 {
			to = PreviousProducingStage(p, p.Current)
		}
		p.ReworkRounds++
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{
			FromStage: p.Current, ToStage: to, Round: p.ReworkRounds, Findings: in.Findings,
			Head: in.Head, ArtifactRef: in.ArtifactRef, Summary: in.Summary, At: now,
		})
		p.Current = to
		p.State = assistantwire.RolePipelineStateRework
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.UpdatedAt = now
		decision.Accepted, decision.Rework, decision.NextStage = true, true, to
		decision.State, decision.ReworkRound = p.State, p.ReworkRounds
		return decision, nil
	}
	// Passed this stage.
	attempt.Accepted = true
	p.Attempts = appendAttempt(p.Attempts, attempt)
	if stage.Contract.Commit && !stage.Contract.Verdict {
		p.StageHeads = ensureStageHeads(p.StageHeads, len(p.Stages))
		p.StageHeads[p.Current] = in.Head
	}
	p.UpdatedAt = now
	decision.Accepted = true
	if p.Current == len(p.Stages)-1 {
		p.State = assistantwire.RolePipelinePendingReview
		decision.State, decision.WaitReview, decision.NextStage = p.State, true, p.Current
		return decision, nil
	}
	p.Current++
	p.State = assistantwire.RolePipelineRunning
	decision.NextStage, decision.State = p.Current, p.State
	return decision, nil
}

func appendAttempt(list []assistantwire.RolePipelineAttempt, a assistantwire.RolePipelineAttempt) []assistantwire.RolePipelineAttempt {
	list = append(list, a)
	if len(list) > 40 {
		list = list[len(list)-40:]
	}
	return list
}

func ensureStageHeads(heads []string, n int) []string {
	if len(heads) >= n {
		return heads
	}
	return append(heads, make([]string, n-len(heads))...)
}

// LastProducedHead is the newest accepted commit from a stage that produces one (commit without a verdict). A
// reviewing or verifying stage may name only that commit.
func LastProducedHead(p *assistantwire.RolePipeline) string {
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if !a.Accepted || a.Head == "" || a.StageIndex >= len(p.Stages) {
			continue
		}
		st := p.Stages[a.StageIndex]
		if st.Contract.Commit && !st.Contract.Verdict {
			return a.Head
		}
	}
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if i < len(p.Stages) && p.StageHeads[i] != "" && p.Stages[i].Contract.Commit && !p.Stages[i].Contract.Verdict {
			return p.StageHeads[i]
		}
	}
	return ""
}

// PreviousProducingStage is the stage a changes verdict returns to: the nearest earlier commit-producing stage, else
// the stage immediately before it (never below zero).
func PreviousProducingStage(p *assistantwire.RolePipeline, current int) int {
	for i := current - 1; i >= 0; i-- {
		st := p.Stages[i]
		if st.Contract.Commit && !st.Contract.Verdict {
			return i
		}
	}
	if current > 0 {
		return current - 1
	}
	return 0
}

func fullCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func cleanRoleFindings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, f := range in {
		f = strings.TrimSpace(f)
		if f == "" || slices.Contains(out, f) {
			continue
		}
		out = append(out, textfmt.Clip(f, 500))
		if len(out) == rolePipelineFindingsMost {
			break
		}
	}
	return out
}

// Summary projects the durable document into the compact form a to-do carries.
func Summary(p *assistantwire.RolePipeline) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	acceptedDone := map[int]bool{}
	for _, a := range p.Attempts {
		if a.Accepted && a.Kind == assistantwire.RoleReceiptDone {
			acceptedDone[a.StageIndex] = true
		}
	}
	// A sent-back stage and its finding are an active rework signal, not history: once the rework passes and the
	// pipeline waits in pending review, the compact rail must show every stage done and no failing review.
	reworkActive := p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineNeedsUser
	sentBack := map[int]bool{}
	var reworkFinding string
	if reworkActive {
		if n := len(p.Reworks); n > 0 {
			last := p.Reworks[n-1]
			sentBack[last.FromStage] = true
			if len(last.Findings) > 0 {
				reworkFinding = last.Findings[0]
			}
		}
	}
	live := p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineReady
	stages := make([]assistantwire.RolePipelineSummaryStage, len(p.Stages))
	for i, st := range p.Stages {
		done := acceptedDone[i] || (p.State != assistantwire.RolePipelineCancelled && i < p.Current)
		if (p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted) && i == p.Current {
			done = true
		}
		runtime := st.Runtime
		if st.PersonalAgent != nil {
			runtime = "personal_agent"
		}
		stages[i] = assistantwire.RolePipelineSummaryStage{ID: st.ID, Kind: st.Kind, Role: st.Role, Runtime: runtime,
			Done: done, Current: live && i == p.Current, SentBack: sentBack[i]}
	}
	lastHead := ""
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if p.StageHeads[i] != "" {
			lastHead = p.StageHeads[i]
			break
		}
	}
	lastArtifact := ""
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := &p.Attempts[i]
		if lastHead == "" {
			lastHead = a.Head
		}
		if lastArtifact == "" {
			lastArtifact = a.ArtifactRef
		}
	}
	lastFinding := reworkFinding
	var lastSwap *assistantwire.RolePipelineSummarySwap
	if len(p.HotSwaps) > 0 {
		h := p.HotSwaps[len(p.HotSwaps)-1]
		lastSwap = &assistantwire.RolePipelineSummarySwap{FromRole: h.FromRole, ToRole: h.ToRole}
	}
	return &assistantwire.RolePipelineSummary{State: p.State, Current: p.Current, Total: len(p.Stages),
		ReworkRounds: p.ReworkRounds, MaxReworkRounds: p.MaxReworkRounds, Stages: stages,
		LastHead: lastHead, LastArtifact: lastArtifact, LastFinding: lastFinding, LastSwap: lastSwap,
		UpdatedAt: p.UpdatedAt}
}

func StageMessage(language, title, notes string, p *assistantwire.RolePipeline, stageIndex int) string {
	stage := p.Stages[stageIndex]
	var rework *assistantwire.RolePipelineRework
	if len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].Round == p.ReworkRounds && p.ReworkRounds > 0 {
		rework = &p.Reworks[len(p.Reworks)-1]
	}
	prompt := prompts.RoleStagePrompt{
		Language: language, Index: stageIndex + 1, Total: len(p.Stages), Role: string(stage.Role), Kind: string(stage.Kind),
		Prompt: stage.Prompt, Commit: stage.Contract.Commit, Artifact: stage.Contract.Artifact, Verdict: stage.Contract.Verdict,
	}
	if rework != nil {
		prompt.Rework, prompt.Round, prompt.Findings, prompt.Head = true, rework.Round, strings.Join(rework.Findings, "; "), rework.Head
	}
	if stage.PersonalAgent != nil && p.PersonalTurn != nil {
		prompt.Turn = string(p.PersonalTurn.ID)
		prompt.Title = title
		prompt.Notes = textfmt.ClipRunes(notes, 4000)
		prompt.Head = LastProducedHead(p)
		prompt.ReadOnly = stage.ReadOnly
	}
	if n := len(p.Attempts); n > 0 {
		last := p.Attempts[n-1]
		if last.Accepted && (stage.PersonalAgent != nil || last.PersonalSession != "") {
			prompt.Previous = textfmt.ClipRunes(last.Summary, 2000)
			prompt.Reference = textfmt.ClipRunes(last.ArtifactRef, 500)
		}
	}
	return prompts.RenderRoleStage(prompt)
}
