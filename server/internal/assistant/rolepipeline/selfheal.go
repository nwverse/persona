package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// ReceiptNudgeMax bounds the automatic reminders for one stage round that stopped without a receipt.
	ReceiptNudgeMax = 2
	// ReceiptNudgeDelay is the quiet period between reminders before the next observation is due.
	ReceiptNudgeDelay = 2 * time.Minute
	// receiptNudgeAttemptsMax bounds send attempts for one reminder, including retries of an unconfirmed send.
	receiptNudgeAttemptsMax = 3
)

// SessionSource lists the live sessions of the task bound to a pipeline, for observing whether its stage stopped.
// known is false when the task or its machine session list could not be read; an unknown observation never changes
// reminder state.
type SessionSource interface {
	StageSessions(ctx context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool)
}

// LanguageSource returns the caller's locale for agent-facing reminders.
type LanguageSource interface {
	Lang(ctx context.Context) string
}

// TaskFactSource supplies the live task-side facts for a pipeline so self-heal and resume never act on a terminal
// task, an external wait or a real open owner decision.
type TaskFactSource interface {
	TaskFactsFor(ctx context.Context) TaskFacts
}

type receiptNudgeAction struct{ send, escalate bool }

var (
	receiptNudgeNone     = receiptNudgeAction{}
	receiptNudgeSend     = receiptNudgeAction{send: true}
	receiptNudgeEscalate = receiptNudgeAction{escalate: true}
)

func taskFactsOf(h any, ctx context.Context) TaskFacts {
	if src, ok := h.(TaskFactSource); ok {
		return src.TaskFactsFor(ctx)
	}
	return TaskFacts{}
}

func factsBlockAuto(f TaskFacts) bool {
	return f.ReadFailed || f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed || f.StartFailed ||
		f.Waiting || f.DecisionOpen || f.OwnerHeld
}

// planReceiptNudge advances the bounded, idempotent reminder state for a single stage that stopped without its
// receipt. It mutates p only when it returns an action. An unconfirmed send keeps its key and respects NextAt and
// the attempt cap; after the last confirmed reminder the escalation waits for that reminder's quiet period to pass.
func planReceiptNudge(p *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession, now time.Time) (receiptNudgeAction, bool) {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return receiptNudgeNone, false
	}
	round := p.ReworkRounds + 1
	machine, session := ss.MachineID, ss.SessionID
	n := p.ReceiptNudge
	matchesTarget := n != nil && n.StageIndex == p.Current && n.Round == round &&
		(n.MachineID == "" || n.MachineID == machine) && (n.SessionID == "" || n.SessionID == session)
	if matchesTarget && n.Escalated {
		return receiptNudgeNone, false
	}
	if matchesTarget && n.Count > 0 && n.SentAt.IsZero() {
		if !n.NextAt.IsZero() && now.Before(n.NextAt) {
			return receiptNudgeNone, false
		}
		if n.Attempts >= receiptNudgeAttemptsMax {
			escalateNudge(p, n, now)
			return receiptNudgeEscalate, true
		}
		if n.Max <= 0 {
			n.Max = ReceiptNudgeMax
		}
		n.Attempts++
		n.LastAt = now
		n.NextAt = now.Add(ReceiptNudgeDelay * time.Duration(n.Attempts))
		p.UpdatedAt = now
		return receiptNudgeSend, true
	}
	if matchesTarget {
		if n.Max <= 0 {
			n.Max = ReceiptNudgeMax
		}
		if n.Count >= n.Max {
			if !n.NextAt.IsZero() && now.Before(n.NextAt) {
				return receiptNudgeNone, false
			}
			escalateNudge(p, n, now)
			return receiptNudgeEscalate, true
		}
		if n.Count > 0 && !n.NextAt.IsZero() && now.Before(n.NextAt) {
			return receiptNudgeNone, false
		}
		n.Count++
		n.Attempts = 1
		n.LastKey = string(proto.NewStartIdempotencyKey(now))
		n.LastAt = now
		n.SentAt = time.Time{}
		n.NextAt = now.Add(ReceiptNudgeDelay)
		p.UpdatedAt = now
		return receiptNudgeSend, true
	}
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
		StageIndex: p.Current, Round: round, MachineID: machine, SessionID: session,
		Count: 1, Max: ReceiptNudgeMax, Attempts: 1,
		LastKey: string(proto.NewStartIdempotencyKey(now)), LastAt: now, NextAt: now.Add(ReceiptNudgeDelay),
	}
	p.UpdatedAt = now
	return receiptNudgeSend, true
}

func escalateNudge(p *assistantwire.RolePipeline, n *assistantwire.RolePipelineReceiptNudge, now time.Time) {
	if p.State != assistantwire.RolePipelineNeedsUser {
		n.PriorState = p.State
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	}
	n.Escalated, n.EscalatedAt = true, now
	p.UpdatedAt = now
}

// ResetReceiptNudge clears reminder progress for the current stage round.
func ResetReceiptNudge(p *assistantwire.RolePipeline) bool {
	if p == nil || p.ReceiptNudge == nil {
		return false
	}
	p.ReceiptNudge = nil
	return true
}

// ReceiptNudgeMessage renders the reminder prompt for the current stage round.
func ReceiptNudgeMessage(p *assistantwire.RolePipeline, n *assistantwire.RolePipelineReceiptNudge, lang string) string {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return ""
	}
	stage := p.Stages[p.Current]
	contract := stage.Contract
	summary := contract.Summary || !contract.Commit && !contract.Artifact && !contract.Verdict
	return prompts.RenderRoleReceiptNudge(prompts.RoleReceiptNudgePrompt{
		Language: answerlang.Of(lang), Index: p.Current + 1, Total: len(p.Stages), Role: string(stage.Role), Kind: string(stage.Kind),
		Attempt: n.Count, Max: n.Max, Commit: contract.Commit, Artifact: contract.Artifact, Verdict: contract.Verdict, Summary: summary,
	})
}

func nudgeTargetMatches(cur, expected *assistantwire.RolePipeline) bool {
	if cur == nil || expected == nil || cur.ReceiptNudge == nil || expected.ReceiptNudge == nil {
		return false
	}
	if !cur.CreatedAt.Equal(expected.CreatedAt) || cur.Current != expected.Current || cur.ReworkRounds != expected.ReworkRounds {
		return false
	}
	if cur.ReceiptNudge.LastKey == "" || cur.ReceiptNudge.LastKey != expected.ReceiptNudge.LastKey || cur.ReceiptNudge.Escalated {
		return false
	}
	if !cur.ReceiptNudge.SentAt.IsZero() || !expected.ReceiptNudge.SentAt.IsZero() {
		return false
	}
	if cur.ReceiptNudge.Count != expected.ReceiptNudge.Count || cur.ReceiptNudge.Attempts != expected.ReceiptNudge.Attempts {
		return false
	}
	curSS, curOK := StageSessionFor(cur, cur.Current)
	expSS, expOK := StageSessionFor(expected, expected.Current)
	if !curOK || !expOK || curSS.MachineID == "" || curSS.SessionID == "" ||
		curSS.MachineID != expSS.MachineID || curSS.SessionID != expSS.SessionID {
		return false
	}
	if cur.ReceiptNudge.MachineID != "" && cur.ReceiptNudge.MachineID != curSS.MachineID ||
		cur.ReceiptNudge.SessionID != "" && cur.ReceiptNudge.SessionID != curSS.SessionID {
		return false
	}
	return true
}

func nudgeSendable(p *assistantwire.RolePipeline) bool {
	return p != nil && p.Delivery == nil && p.ArchivedAt.IsZero() && !p.HandedOffToSupervisor && !pendingManualNudge(p) &&
		(p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

// SendReceiptNudge delivers the persisted reminder key to the stage's bound session and records the confirmed send.
func SendReceiptNudge(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, lang string, now time.Time) error {
	if p == nil || p.ReceiptNudge == nil || p.ReceiptNudge.LastKey == "" {
		return ErrConflict
	}
	// Re-read immediately before sending: a stale timer or caller must not wake a cancelled, handed-off or old-stage
	// session or send a reminder for a superseded key, a key that was already sent, or while a real owner decision,
	// hold or external wait is in force.
	cur, err := h.Load(ctx)
	if err != nil {
		return err
	}
	if !h.On(ctx) || !nudgeSendable(cur) || !nudgeTargetMatches(cur, p) {
		return ErrConflict
	}
	source, ok := h.(SessionSource)
	if !ok {
		return ErrConflict
	}
	sessions, known := source.StageSessions(ctx, cur)
	if !known || ObserveSessions(cur, sessions, now) != assistantwire.RolePipelineEffectiveStateReceiptMissing || factsBlockAuto(taskFactsOf(h, ctx)) {
		return ErrConflict
	}
	ss, ok := StageSessionFor(cur, cur.Current)
	if !ok || ss.SessionID == "" || ss.MachineID == "" {
		return fmt.Errorf("%w: %s", ErrInvalid, "the current stage has no bound session to remind")
	}
	if _, err := sendReceiptReminder(ctx, h, cur, ss, cur.ReceiptNudge, lang, assistantwire.DeviceSessionSend); err != nil {
		return err
	}
	updated := false
	if _, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(cur *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, expected, at)
		}, now, func(latest *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			if !nudgeSendable(latest) || !nudgeTargetMatches(latest, cur) || factsBlockAuto(taskFactsOf(h, ctx)) {
				updated = false
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			latest.ReceiptNudge.SentAt = now
			latest.ReceiptNudge.NextAt = now.Add(ReceiptNudgeDelay)
			latest.UpdatedAt = now
			updated = true
			return assistantwire.RolePipelineDecision{}, true, nil
		}); err != nil {
		return err
	}
	if !updated {
		return ErrConflict
	}
	return nil
}

// SelfHealReceiptMissing observes the bound stage session and advances the bounded reminder/escalation loop for a
// single stage that stopped normally without delivering its receipt. It is idempotent and safe to call from the
// periodic sweep and from timers.
func SelfHealReceiptMissing(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, now time.Time) error {
	if p == nil || !h.On(ctx) || !NeedsReceiptWatch(p) {
		return nil
	}
	if facts := taskFactsOf(h, ctx); factsBlockAuto(facts) {
		return nil
	}
	source, ok := h.(SessionSource)
	if !ok {
		return nil
	}
	sessions, known := source.StageSessions(ctx, p)
	if !known {
		return nil
	}
	if ObserveSessions(p, sessions, now) != assistantwire.RolePipelineEffectiveStateReceiptMissing {
		return nil
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || ss.SessionID == "" || ss.MachineID == "" {
		return nil
	}
	var action receiptNudgeAction
	var planned *assistantwire.RolePipeline
	saved, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(cur *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, expected, at)
		}, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			// Reset every attempt's plan: a CAS loser whose retry finds nothing left to do must never reuse an
			// earlier attempt's action.
			action, planned = receiptNudgeNone, nil
			if !sameHealTarget(cur, p, ss) || factsBlockAuto(taskFactsOf(h, ctx)) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			a, changed := planReceiptNudge(cur, ss, now)
			if !changed || a == receiptNudgeNone {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			action = a
			planned = Clone(cur)
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	if err != nil || saved == nil || action == receiptNudgeNone || planned == nil {
		if err != nil && saved != nil {
			return err
		}
		return nil
	}
	if !nudgePlanMatches(saved, planned) {
		// Another writer changed the reminder between the CAS and the send; drop this observation.
		return nil
	}
	if action == receiptNudgeSend {
		lang := ""
		if l, ok := h.(LanguageSource); ok {
			lang = l.Lang(ctx)
		}
		if sendErr := SendReceiptNudge(ctx, h, saved, lang, now); sendErr != nil {
			if log, ok := h.(interface{ Logf(string, ...any) }); ok {
				log.Logf("task %s: stage %d receipt reminder: %v", saved.TodoID, saved.Current+1, sendErr)
			}
		}
		if cur, err := h.Load(ctx); err == nil && cur != nil {
			saved = cur
		}
	}
	ScheduleReceiptNudge(ctx, h, saved)
	return nil
}

// nudgePlanMatches verifies the saved document is still the exact reminder plan this call committed: same document,
// stage, round and reminder key, no recorded send, and the planned count/attempt state.
func nudgePlanMatches(saved, planned *assistantwire.RolePipeline) bool {
	if saved == nil || planned == nil || saved.ReceiptNudge == nil || planned.ReceiptNudge == nil {
		return false
	}
	if !saved.CreatedAt.Equal(planned.CreatedAt) || saved.Current != planned.Current ||
		saved.ReworkRounds != planned.ReworkRounds || saved.State != planned.State {
		return false
	}
	if !saved.ReceiptNudge.SentAt.IsZero() || saved.ReceiptNudge.LastKey != planned.ReceiptNudge.LastKey ||
		saved.ReceiptNudge.Escalated != planned.ReceiptNudge.Escalated ||
		saved.ReceiptNudge.Count != planned.ReceiptNudge.Count || saved.ReceiptNudge.Attempts != planned.ReceiptNudge.Attempts {
		return false
	}
	return true
}

// sameHealTarget verifies the loaded document still names the same todo, document, stage, round and bound session as
// the observation, so an old observation or timer can never touch a later stage or another document.
func sameHealTarget(cur, observed *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession) bool {
	if !NeedsReceiptWatch(cur) || !cur.CreatedAt.Equal(observed.CreatedAt) || string(cur.TodoID) != string(observed.TodoID) ||
		cur.Current != observed.Current || cur.ReworkRounds != observed.ReworkRounds {
		return false
	}
	curSS, ok := StageSessionFor(cur, cur.Current)
	if !ok || curSS.MachineID != ss.MachineID || curSS.SessionID != ss.SessionID || curSS.SessionID == "" || curSS.MachineID == "" {
		return false
	}
	if expSS, ok := StageSessionFor(observed, observed.Current); !ok || expSS.MachineID != ss.MachineID || expSS.SessionID != ss.SessionID {
		return false
	}
	if n := currentNudge(cur); n != nil && (n.MachineID != "" && n.MachineID != ss.MachineID ||
		n.SessionID != "" && n.SessionID != ss.SessionID) {
		return false
	}
	return true
}

type receiptTimerTarget struct {
	todoID    string
	createdAt time.Time
	stage     int
	round     int
	machine   string
	session   string
	lastKey   string
}

func receiptTimerMatches(cur *assistantwire.RolePipeline, t receiptTimerTarget) bool {
	if cur == nil || !NeedsReceiptWatch(cur) || string(cur.TodoID) != t.todoID || !cur.CreatedAt.Equal(t.createdAt) ||
		cur.Current != t.stage || cur.ReworkRounds+1 != t.round {
		return false
	}
	ss, ok := StageSessionFor(cur, cur.Current)
	if !ok || string(ss.MachineID) != t.machine || string(ss.SessionID) != t.session {
		return false
	}
	n := currentNudge(cur)
	return n != nil && !n.Escalated && n.LastKey == t.lastKey && n.Count > 0
}

// ScheduleReceiptNudge arms a timer for the next missing-receipt reminder deadline of p. The timer carries the exact
// document, stage, round, session and reminder key it was armed for and does nothing if any of them changed.
func ScheduleReceiptNudge(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline) {
	if p == nil || !h.On(ctx) {
		return
	}
	if _, ok := h.(SessionSource); !ok {
		return
	}
	deadline, ok := nextReceiptNudgeAt(p, time.Now())
	if !ok {
		return
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || ss.SessionID == "" || p.ReceiptNudge == nil {
		return
	}
	target := receiptTimerTarget{todoID: string(p.TodoID), createdAt: p.CreatedAt, stage: p.Current,
		round: p.ReworkRounds + 1, machine: string(ss.MachineID), session: string(ss.SessionID), lastKey: p.ReceiptNudge.LastKey}
	wait := time.Until(deadline)
	if wait < 0 {
		wait = 0
	}
	time.AfterFunc(wait, func() {
		runCtx := context.Background()
		if !h.On(runCtx) {
			return
		}
		cur, err := h.Load(runCtx)
		if err != nil || cur == nil || !receiptTimerMatches(cur, target) {
			return
		}
		if err := SelfHealReceiptMissing(runCtx, h, cur, time.Now()); err != nil {
			if log, ok := h.(interface{ Logf(string, ...any) }); ok {
				log.Logf("task %s: receipt self-heal: %v", target.todoID, err)
			}
		}
	})
}

func sendReceiptReminder(ctx context.Context, h DeliveryHost, cur *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession, n *assistantwire.RolePipelineReceiptNudge, lang, method string) (bool, error) {
	text := ReceiptNudgeMessage(cur, n, lang)
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var reply struct {
		OK      bool `json:"ok"`
		Queued  bool `json:"queued"`
		Waits   bool `json:"waits_on_computer"`
		Compact bool `json:"compact_after_turn"`
	}
	err := h.Call(sendCtx, string(ss.MachineID), method, map[string]any{
		"session_id": string(ss.SessionID), "client_msg_id": n.LastKey, "text": text,
	}, &reply)
	if err != nil {
		return false, err
	}
	if reply.Queued || reply.Waits || reply.Compact {
		return false, nil
	}
	if !reply.OK {
		return false, errors.New("the computer did not accept the stage reminder")
	}
	return true, nil
}

func stageActiveState(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p != nil && len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].ToStage == p.Current && p.ReworkRounds > 0 {
		return assistantwire.RolePipelineStateRework
	}
	return assistantwire.RolePipelineRunning
}

// ResumePipeline gates ResumeStageRequest on the stored needs_user state and a cleared decision/hold before asking
// the caller for its live facts and sessions. The facts and sessions providers are consulted afresh inside the
// compare-and-set loop and again after the write, so a decision or hold landing meanwhile is never bypassed.
func ResumePipeline(ctx context.Context, h ResumeHost, todoID string, trigger ResumeTrigger, now time.Time,
	facts func() TaskFacts, sessions func() []proto.Session) bool {
	if p, err := h.Load(ctx, todoID); err != nil || p == nil || p.State != assistantwire.RolePipelineNeedsUser {
		return false
	}
	return resumeStage(ctx, h, todoID, trigger, now, facts, func(*assistantwire.RolePipeline) []proto.Session { return sessions() })
}

// ResumePipelineWithTodo resolves the task again on every facts/session observation through lookup, so production
// callers never resume on a stale Todo snapshot captured before the compare-and-set.
func ResumePipelineWithTodo[T any](ctx context.Context, h ResumeHost, todoID string, trigger ResumeTrigger, now time.Time,
	lookup func(string) (T, bool), factsFn func(T) TaskFacts, sessionsFn func(T) []proto.Session, decidedAt time.Time) bool {
	facts := func() TaskFacts {
		if t, ok := lookup(todoID); ok {
			return factsFn(t)
		}
		return TaskFacts{Closed: true}
	}
	resumed := resumeStage(ctx, h, todoID, trigger, now, facts,
		func(*assistantwire.RolePipeline) []proto.Session {
			if t, ok := lookup(todoID); ok {
				return sessionsFn(t)
			}
			return nil
		}, decidedAt)
	if !trigger.decisionDelivered || decidedAt.IsZero() || !h.On(ctx) {
		return resumed
	}
	p, err := h.Load(ctx, todoID)
	return err == nil && (trigger.decisionResumeSettled(p, decidedAt) || taskFactsClosed(facts()))
}

func (trigger ResumeTrigger) decisionResumeSettled(p *assistantwire.RolePipeline, acceptedAt time.Time) bool {
	if p == nil || settled(p) || handoffClaimed(p) || p.CreatedAt.After(acceptedAt) {
		return true
	}
	if p.State == assistantwire.RolePipelineNeedsUser {
		return !trigger.matches(p) || blockedOccurrence(p).After(acceptedAt)
	}
	for _, op := range p.RecoveryOps {
		if op.Pending && op.DecisionResume && op.DocCreatedAt.Equal(p.CreatedAt) && op.DecisionAcceptedAt.Equal(acceptedAt) {
			return false
		}
	}
	return true
}

func blockedOccurrence(p *assistantwire.RolePipeline) time.Time {
	if !p.BlockedAt.IsZero() {
		return p.BlockedAt
	}
	// Older documents have no occurrence stamp, but may retain the receipt.
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == p.Current && a.Round == p.ReworkRounds+1 &&
			(a.Kind == assistantwire.RoleReceiptBlocked || a.Reason == "rework budget exhausted") {
			return a.At
		}
	}
	if n := currentNudge(p); n != nil && n.Escalated {
		return n.EscalatedAt
	}
	return p.UpdatedAt
}

// ResumeTrigger distinguishes a working-session observation from an answered owner decision.
type ResumeTrigger struct {
	decisionDelivered bool
	block             string
}

// BindDecision captures the block at receipt of the owner's words. A missing
// or unreadable pipeline cannot authorize a future block, even on the same task.
func BindDecision(ctx context.Context, h PipelineStoreHost, id string) string {
	if h.On(ctx) && h.Store() != nil {
		h = seatStore{h} // read the current row even if this manager has an older cache entry
	}
	p, err := LoadReadOnly(ctx, h, id)
	if err != nil {
		return "unavailable"
	}
	if p == nil {
		return "none"
	}
	if p.State != assistantwire.RolePipelineNeedsUser || settled(p) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return fmt.Sprintf("inactive/%s/%d/%d", p.CreatedAt.UTC().Format(time.RFC3339Nano), p.ReworkRounds, p.Current)
	}
	return decisionBlock(p)
}

// CanRetryDecision requires a known, unchanged pipeline observation. An
// unavailable read cannot stand in for a task with no pipeline.
func CanRetryDecision(ctx context.Context, h PipelineStoreHost, id, original string) bool {
	return original != "" && original != "unavailable" && original == BindDecision(ctx, h, id)
}

func decisionBlock(p *assistantwire.RolePipeline) string {
	stage := p.Stages[p.Current]
	return fmt.Sprintf("%s/%d/%d/%q/%d/%s", p.CreatedAt.UTC().Format(time.RFC3339Nano),
		p.ReworkRounds, p.Current, stage.ID, stage.VerifyGeneration, blockedOccurrence(p).UTC().Format(time.RFC3339Nano))
}

func (trigger ResumeTrigger) matches(p *assistantwire.RolePipeline) bool {
	// Historical receipts without a binding still have the answer-time fence.
	return trigger.block == "" || p.Current >= 0 && p.Current < len(p.Stages) && trigger.block == decisionBlock(p)
}

// ResumeForDecision scopes an outbox delivery to its original block.
func ResumeForDecision(block string) ResumeTrigger {
	return ResumeTrigger{decisionDelivered: true, block: block}
}

// ResumeOnWorking requires the bound session to stay working through the write.
func ResumeOnWorking() ResumeTrigger { return ResumeTrigger{} }

// ResumeOnDecision follows a confirmed answer and may need to dispatch the stage again.
func ResumeOnDecision() ResumeTrigger { return ResumeTrigger{decisionDelivered: true} }

// ResumeHost is the manager side of resuming a stale blocked pipeline after a supervisor or user continuation.
type ResumeHost interface {
	On(context.Context) bool
	Load(context.Context, string) (*assistantwire.RolePipeline, error)
	Save(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
	Redispatch(context.Context, string, *assistantwire.RolePipeline, time.Time) error
	Logf(string, ...any)
}

// ResumeStageRequest converges a stale needs_user pipeline when work genuinely continues or the owner resolves the
// decision that held it. It refuses while a real owner decision is still open, while follow-ups are held, or for a
// terminal/waiting task, and requires the same document, stage, round and bound session under the compare-and-set.
// Hosts that implement TaskFactSource or SessionSource are re-read inside every attempt.
func ResumeStageRequest(ctx context.Context, h ResumeHost, todoID string, facts TaskFacts, sessions []proto.Session, trigger ResumeTrigger, now time.Time) bool {
	return resumeStage(ctx, h, todoID, trigger, now,
		func() TaskFacts {
			if src, ok := h.(TaskFactSource); ok {
				return src.TaskFactsFor(ctx)
			}
			return facts
		},
		func(p *assistantwire.RolePipeline) []proto.Session {
			if src, ok := h.(SessionSource); ok {
				if list, known := src.StageSessions(ctx, p); known {
					return list
				}
			}
			return sessions
		})
}

func resumeStage(ctx context.Context, h ResumeHost, todoID string, trigger ResumeTrigger, now time.Time,
	facts func() TaskFacts, sessions func(*assistantwire.RolePipeline) []proto.Session, decidedAt ...time.Time) bool {
	if !h.On(ctx) {
		return false
	}
	p, err := h.Load(ctx, todoID)
	if err != nil || p == nil {
		return false
	}
	if p.State != assistantwire.RolePipelineNeedsUser || p.HandedOffToSupervisor || p.Delivery != nil || !p.ArchivedAt.IsZero() {
		return false
	}
	var acceptedAt time.Time
	blockedAt := blockedOccurrence(p)
	if !trigger.matches(p) {
		return false
	}
	if trigger.decisionDelivered && len(decidedAt) > 0 {
		acceptedAt = decidedAt[0]
		if !acceptedAt.IsZero() && (p.CreatedAt.After(acceptedAt) || blockedAt.After(acceptedAt)) {
			return false
		}
	}
	if p.Current < 0 || p.Current >= len(p.Stages) || len(p.Stages[p.Current].ParallelRoles) > 0 {
		return false
	}
	pss, hasBound := StageSessionFor(p, p.Current)
	if !trigger.decisionDelivered {
		if !hasBound || pss.SessionID == "" || pss.MachineID == "" || !HasActiveSession(p, sessions(p), now) {
			return false
		}
	}
	changed, saved := false, (*assistantwire.RolePipeline)(nil)
	var before *assistantwire.RolePipeline
	var dispatch bool
	saved, _, err = Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx, todoID) },
		func(cur *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, expected, at)
		}, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			changed, before = false, nil
			f := facts()
			if factsBlockAuto(f) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			if cur.State != assistantwire.RolePipelineNeedsUser || cur.HandedOffToSupervisor || cur.Delivery != nil || !cur.ArchivedAt.IsZero() ||
				!cur.CreatedAt.Equal(p.CreatedAt) || cur.Current != p.Current || cur.ReworkRounds != p.ReworkRounds {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			curSS, curBound := StageSessionFor(cur, cur.Current)
			if curBound != hasBound || (hasBound && (curSS.MachineID != pss.MachineID || curSS.SessionID != pss.SessionID)) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			if !trigger.matches(cur) || !blockedOccurrence(cur).Equal(blockedAt) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			working := HasActiveSession(cur, sessions(cur), now)
			if !trigger.decisionDelivered && !working {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			cur.BlockedAt = blockedAt
			before = Clone(cur)
			cur.State = stageActiveState(cur)
			preserveReceiptBudget(cur, now)
			dispatch = trigger.decisionDelivered
			if dispatch {
				op := newRecoveryOp(cur, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage}, RecoveryResult{}, nil, now)
				op.DecisionResume, op.DecisionAcceptedAt = true, acceptedAt
				recordPendingRecovery(cur, op)
			}
			cur.UpdatedAt = now
			changed = true
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	if err != nil || !changed || saved == nil {
		if err != nil && !errors.Is(err, ErrNotFound) {
			h.Logf("task %s: resume collaboration pipeline: %v", todoID, err)
		}
		return false
	}
	// Recheck the observed session and task facts after the CAS. The rollback only replaces the revision we saved.
	if !trigger.decisionDelivered && !HasActiveSession(saved, sessions(saved), now) || factsBlockAuto(facts()) {
		revertResumedStage(ctx, h, todoID, saved, before, now)
		return false
	}
	if dispatch {
		if err := h.Redispatch(context.WithoutCancel(ctx), todoID, saved, now); err != nil {
			h.Logf("task %s: dispatch resumed collaboration pipeline: %v", todoID, err)
		}
	}
	return true
}

// preserveReceiptBudget keeps the spent reminder budget for the same stage round across a resume so a later stop
// does not reopen a fresh budget or re-Send an old reminder. An escalated reminder stays consumed; the next stop
// escalates after the quiet period once the budget is spent.
func preserveReceiptBudget(p *assistantwire.RolePipeline, now time.Time) {
	n := currentNudge(p)
	if n == nil {
		p.ReceiptNudge = nil
		return
	}
	n.Escalated, n.EscalatedAt, n.PriorState = false, time.Time{}, ""
	if n.Count > 0 {
		n.NextAt = now.Add(ReceiptNudgeDelay)
	}
}

func revertResumedStage(ctx context.Context, h ResumeHost, todoID string, saved, before *assistantwire.RolePipeline, now time.Time) {
	if saved == nil || before == nil {
		return
	}
	for attempt := 0; attempt < 4; attempt++ {
		cur, err := h.Load(ctx, todoID)
		if err != nil || cur == nil || !cur.CreatedAt.Equal(saved.CreatedAt) || cur.Revision != saved.Revision || cur.State == assistantwire.RolePipelineNeedsUser {
			return
		}
		next := Clone(cur)
		next.State = before.State
		next.ReceiptNudge, next.RecoveryOps = before.ReceiptNudge, before.RecoveryOps
		next.RecoveryReceipts = before.RecoveryReceipts
		if _, err := h.Save(ctx, next, cur.Revision, now); err == nil || errors.Is(err, ErrNotFound) {
			return
		}
	}
}
