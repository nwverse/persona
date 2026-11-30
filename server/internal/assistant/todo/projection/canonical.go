package projection

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The section table already ran in state. This table translates the canonical sections to the existing list
// vocabulary, which has no separate pending-review or cancelled section. The board uses the canonical section.
var canonicalListSections = map[string]struct{ phase, section, reason string }{
	"todo":           {assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest},
	"working":        {assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning},
	"needs_you":      {assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides},
	"can_wait":       {assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionCanWait, assistantwire.TodoReasonCanWait},
	"waiting":        {assistantwire.TodoPhaseWaiting, assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked},
	"pending_review": {assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking},
	"someday":        {assistantwire.TodoPhaseSomeday, assistantwire.TodoListSectionSomeday, assistantwire.TodoReasonDeferred},
	"done":           {assistantwire.TodoPhaseDone, assistantwire.TodoListSectionDone, assistantwire.TodoReasonCompleted},
	"cancelled":      {assistantwire.TodoPhaseDone, assistantwire.TodoListSectionDone, assistantwire.TodoReasonCanceled},
}

func (r *reading) canonicalPlace() placement {
	f, state := r.f, r.f.Canonical
	section := string(state.Section)
	blocker := -1
	if state.Lifecycle == "open" && (state.ExecutionState == "idle" || state.ExecutionState == "queued") {
		blocker = slices.IndexFunc(f.ActiveBlockers, func(b assistantwire.TodoActiveBlocker) bool {
			return b.State == assistantwire.TodoBlockerStateActive
		})
		if blocker >= 0 {
			section = "waiting"
		}
	}
	display := canonicalListSections[section]
	p := r.at(display.phase, display.section, display.reason)
	p.boardSection = section
	if len(f.Steps) > 0 {
		p.Steps = &assistantwire.TodoStepCount{Total: len(f.Steps)}
		for i := range f.Steps {
			if f.Steps[i].closed() {
				p.Steps.Done++
			}
		}
	}
	switch section {
	case "waiting":
		if blocker >= 0 {
			p.blocker = &f.ActiveBlockers[blocker]
			p.wait = copyWait(BlockerWait(*p.blocker))
		} else {
			p.wait, p.blocker = canonicalExternalWait(f)
		}
		p.Line = line(assistantwire.TodoLineKeyParked, assistantwire.TodoLineArgReason, cmp.Or(p.wait.Reason, p.wait.WaitingOn),
			assistantwire.TodoLineArgUntil, stamp(p.wait.Until))
		if p.wait.Kind == assistantwire.TodoWaitKindPrMerge {
			p.Reason, p.Line = assistantwire.TodoReasonPrOpen, line(assistantwire.TodoLineKeyPrOpen)
		}
		p.Since, p.wake = p.wait.Since, p.wait.WakeAt
	case "needs_you", "can_wait":
		r.canonicalAttention(&p)
	case "working":
		r.canonicalWork(&p)
	case "pending_review":
		p.Line, p.Since = line(assistantwire.TodoLineKeyPersonaWorking), utc(pendingReviewSince(f))
	case "done", "cancelled":
		p.Since = utc(r.completionTime())
		p.Seen = r.seenSince(p.Since)
		switch {
		case section == "cancelled":
			p.Line = line(assistantwire.TodoLineKeyCanceled, "reason", cancelNote(f))
		case state.CloseReason == "concern_reported":
			p.Reason, p.Line = assistantwire.TodoReasonReported, line(assistantwire.TodoLineKeyReported)
		default:
			p.Line = line(assistantwire.TodoLineKeyCompleted, "by", f.DoneBy)
		}
	case "someday":
		p.Line = line(assistantwire.TodoLineKeySomeday)
		if until := f.SomedayUntil; until != nil && until.Before(somedayNoDate) {
			p.Line, p.back = line(assistantwire.TodoLineKeySomeday, assistantwire.TodoLineArgUntil, stamp(*until)), *until
			p.NextChangeAt = utc(p.back)
		}
	case "todo":
		r.markInactive(&p)
	}
	return p
}

func (r *reading) completionTime() time.Time {
	if r.f.DoneAt != nil {
		return *r.f.DoneAt
	}
	return r.f.UpdatedAt
}

func (r *reading) canonicalAttention(p *placement) {
	f, state := r.f, r.f.Canonical
	switch {
	case state.Lifecycle == "delivered":
		p.Reason = assistantwire.TodoReasonFinishedUnseen
		p.Line, p.Since = line(assistantwire.TodoLineKeyFinished), utc(r.completionTime())
	case state.ExecutionState == "start_failed":
		at := r.completionTime()
		p.Reason = assistantwire.TodoReasonFailedStart
		p.Line, p.Since = line(assistantwire.TodoLineKeyFailedStart, "error", f.StartError), utc(at)
		if f.Origin != "" {
			p.Asks = []assistantwire.OwnerAsk{withRisk(assistantwire.OwnerAsk{ID: "todo:retry@" + listed(at),
				Kind: assistantwire.OwnerAskKindRetry, Home: assistantwire.OwnerAskHomeTodo}, assistantwire.OwnerAskRiskSafe)}
		}
	case state.ExecutionState == "waiting_agent_input":
		p.Reason = assistantwire.TodoReasonAgentAsks
		for _, rn := range r.runs {
			if rn.s == nil {
				continue
			}
			ask := runAsk(rn)
			if ask.ID == string(state.AskID) || ask.Interaction != "" && ask.Interaction == string(state.AskID) {
				p.Asks = []assistantwire.OwnerAsk{ask}
				p.Line, p.Since = line(assistantwire.TodoLineKeyAgentAsks, "run", rn.title(), "text", ask.Text), utc(rn.since())
				break
			}
		}
	case state.ExecutionState == "waiting_owner":
		p.Line = line(assistantwire.TodoLineKeyDecision)
		if ask, src := r.ownAsk(); src != nil && DecisionAskID(src.AskedAt.UTC()) == string(state.AskID) {
			ask.ID, ask.CanWait = string(state.AskID), p.CanWait
			p.addAsk(ask, src)
			p.Line = line(assistantwire.TodoLineKeyDecision, "text", ask.Text, "recommend", ask.Recommend)
			p.Since = utc(src.AskedAt)
		}
	}
}

func (r *reading) canonicalWork(p *placement) {
	f, state := r.f, r.f.Canonical
	switch state.ExecutionState {
	case "queued":
		p.Reason, p.Line = assistantwire.TodoReasonStarting, line(assistantwire.TodoLineKeyStarting)
	case "waiting_agent_input":
		p.Reason, p.Line = assistantwire.TodoReasonPersonaWorking, line(assistantwire.TodoLineKeyPersonaWorking)
	case "running":
		if external := f.ExternalRun; external != nil {
			p.Line, p.Since = line(assistantwire.TodoLineKeyWorking, "run", external.Source, "text", external.Summary), utc(external.UpdatedAt)
		} else if i := slices.IndexFunc(r.runs, func(rn run) bool { return rn.found }); i >= 0 {
			rn := r.runs[i]
			p.Line = line(assistantwire.TodoLineKeyWorking, "run", rn.title(), "text", cmp.Or(rn.s.Activity, firstLine(rn.s.LastText)))
			p.Since = utc(rn.since())
		}
	}
}
