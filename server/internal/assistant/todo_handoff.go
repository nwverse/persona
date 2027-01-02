package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/proto"
)

// A handoff park has its own source. In particular, the PR and external-reply
// observers must never treat its title or check as external wait evidence.
const (
	parkTodoHandoff = "todo_handoff"
)

// taskHandoffRequest is the stage-gated handoff contract: the caller names the exact evidence the receiver must
// verify (a commit head, or a verifiable artifact_ref for non-code stages) plus optional structured context.
type taskHandoffRequest struct {
	TodoID          string   `json:"todo_id"`
	ReceivingTodoID string   `json:"receiving_todo_id"`
	Head            string   `json:"head,omitempty"`
	ArtifactRef     string   `json:"artifact_ref,omitempty"`
	Stage           string   `json:"stage,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	Deliverables    []string `json:"deliverables,omitempty"`
	OpenRisks       []string `json:"open_risks,omitempty"`
	Check           string   `json:"check"`
	Until           string   `json:"until"`
}

func (s *Service) handoffOwnerWait(t todobook.Todo) bool {
	if t.Supervision.Waits != nil || t.Supervision.State == todobook.ReviewNeedsUser {
		return true
	}
	a, ok := s.accept.Ask(t.ID)
	return ok && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && !a.Stale(taskFacts(t)) && !a.Ended(taskFacts(t), "")
}

func (s *Service) prepareTaskHandoff(ctx context.Context, self, machine, session string, req taskHandoffRequest) (*todobook.PreparedHandoff, error) {
	var err error
	req.TodoID, req.ReceivingTodoID, req.Head, req.ArtifactRef, req.Stage, req.Summary, req.Deliverables, req.OpenRisks, req.Check, req.Until, err = todohandoff.NormalizeRequest(
		req.TodoID, req.ReceivingTodoID, req.Head, req.ArtifactRef, req.Stage, req.Summary, req.Deliverables, req.OpenRisks, req.Check, req.Until)
	if err != nil {
		return nil, err
	}
	until, err := parseParkUntil(req.Until, time.Now())
	if err != nil {
		return nil, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	origin, ok := s.book().Now(req.TodoID)
	if !ok || origin.DoneAt != nil || origin.Supervision == nil || self == "" || origin.Supervision.Supervisor != self {
		return nil, fmt.Errorf("handoff requires an open to-do that this conversation supervises")
	}
	if s.handoffOwnerWait(origin) || origin.Supervision.AutoReview != nil && origin.Supervision.AutoReview.State == todobook.AutoRunning {
		return nil, fmt.Errorf("the originating to-do already has a decision or review in progress")
	}
	working := s.tasks.work.WorkStarted(origin.ID)
	runs, reached := s.taskAgentsReached(ctx, origin)
	runs = todobook.CurrentTaskAgents(runs, todobook.SupersededAgents(origin, runs))
	if !reached || len(runs) == 0 {
		return nil, fmt.Errorf("could not confirm that the originating to-do has a stopped Agent")
	}
	for _, run := range runs {
		if run.State == proto.StateWorking || run.Status == proto.StatusWorking || run.State == proto.StateNeedsYou || run.PendingInteractions > 0 {
			return nil, fmt.Errorf("the originating to-do has an Agent working or waiting for an answer")
		}
	}
	receiving, ok := s.taskOf(ctx, machine, session)
	if !ok || receiving.ID != req.ReceivingTodoID || receiving.Cancelled() || receiving.Supervision == nil ||
		receiving.AgentAborted(machine, session) {
		return nil, fmt.Errorf("the receiving Agent must belong to the named open supervised to-do")
	}
	return todobook.NewPreparedHandoff(todobook.TaskHandoff{
		ID: "handoff_" + randomHex(16), Machine: machine, Session: session,
		Target: todobook.TaskHandoffTarget{TodoID: receiving.ID, Title: clip(oneLine(receiving.Title), 120), Check: req.Check},
		Head:   req.Head, ArtifactRef: req.ArtifactRef, Stage: req.Stage, Summary: req.Summary,
		Deliverables: req.Deliverables, OpenRisks: req.OpenRisks, Round: origin.Supervision.Round,
	}, origin.ID, origin.Supervision.UpdatedAt, working, until), nil
}

func (s *Service) checkTaskHandoff(ctx context.Context, t todobook.Todo, now time.Time) todobook.Todo {
	p := t.Supervision.Parking()
	if p == nil || p.Handoff == nil {
		return t
	}
	target, exists := s.book().Now(p.Handoff.Target.TodoID)
	if exists && !target.Cancelled() && target.StartError == "" && now.Before(p.Until) {
		return t
	}
	result, changed, err := s.tasks.work.FinishHandoff(ctx, t.ID, p.Handoff.ID, "", "", now, false,
		s.supervisionDB(), s.supervisionDB() != nil && s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: handoff %s: %v", t.ID, p.Handoff.ID, err)
	}
	if changed {
		s.publishHandoffResult(ctx, t.ID, result)
		if cur, ok := s.book().Now(t.ID); ok {
			return cur
		}
	}
	return t
}

func matchingParkedHandoffs(s *Service, ctx context.Context, machine, session, clientMsgID string) []todobook.Todo {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil
	}
	return s.book().PendingHandoffs(ctx, machine, session, clientMsgID)
}

func handoffResultSignal(id string, h *todobook.TaskHandoff) supervisequeue.Signal {
	return supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigHandoffResult, Key: h.ID}
}

func (s *Service) handoffResultsTold(ctx context.Context, signals []supervisequeue.Signal) {
	for _, g := range signals {
		if g.Kind != supervisequeue.SigHandoffResult {
			continue
		}
		out, _, err := s.book().MarkHandoffResultTold(ctx, g.Todo, g.Key, time.Now().UTC(), s.supervisionDB(), s.todoDB() != nil)
		if err != nil {
			s.logf("task %s: recording handoff result delivery: %v", g.Todo, err)
			continue
		}
		s.ledgerCommitEffects(ctx, g.Todo, out)
		s.notifyLedgerProgress(out.Progress())
	}
}

func handoffResultDetail(h *todobook.TaskHandoff) string {
	detail := agentdelivery.BoundDiagnosticExcerpt(h.Detail, h.ArtifactRef, "handoff detail", agentdelivery.DefaultDiagnosticExcerptBytes)
	return todohandoff.FormatResultDetail(h.Target.TodoID, h.Target.Title, h.Head, h.ArtifactRef, h.Target.Check, h.Result, detail)
}
