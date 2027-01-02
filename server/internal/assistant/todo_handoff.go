package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/i18n"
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

type handoffChecks struct{ s *Service }

func (h handoffChecks) OwnerWait(t todobook.Todo) bool  { return h.s.handoffOwnerWait(t) }
func (h handoffChecks) WorkStarted(id string) time.Time { return taskWorkAt(h.s, id) }

type agentSendReply struct {
	OK               bool `json:"ok"`
	Queued           bool `json:"queued"`
	CompactAfterTurn bool `json:"compact_after_turn"`
	Compacted        bool `json:"compacted"`
}

func (r agentSendReply) deferred() bool { return r.Queued || r.CompactAfterTurn }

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
	working := taskWorkAt(s, origin.ID)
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

func (s *Service) sendTaskHandoff(ctx context.Context, h *todobook.PreparedHandoff, params map[string]any, sent *agentSendReply) error {
	origin, handoff := h.Origin(), h.Task()
	// A receiving Agent can report as soon as its input starts. Let its receipt
	// wait for the send acknowledgement and ledger write for this origin.
	s.tasks.reviews.acquire(origin)
	defer s.tasks.reviews.release(origin)
	if !s.book().HandoffCurrent(*h, handoffChecks{s}) {
		return fmt.Errorf("the originating to-do changed; nothing was sent")
	}
	receiving, ok := s.taskOf(ctx, handoff.Machine, handoff.Session)
	if !ok || receiving.ID != handoff.Target.TodoID || receiving.Cancelled() || receiving.AgentAborted(handoff.Machine, handoff.Session) {
		return fmt.Errorf("the receiving Agent no longer belongs to the named to-do; nothing was sent")
	}
	if err := s.call(ctx, handoff.Machine, DeviceSessionSend, params, sent); err != nil {
		if sendUnknown(err) {
			return fmt.Errorf("%w (handoff delivery is unconfirmed; no wait was recorded)", err)
		}
		return err
	}
	if !sent.OK {
		return fmt.Errorf("the node did not confirm delivery of the send; no handoff was recorded")
	}
	// Once acknowledged (immediate, queued, or held for post-turn compaction), persist the parked handoff ledger
	// even if the supervisor stopped waiting for the answer.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var recorded todobook.LedgerResult
	err := func() error {
		s.tasks.completionMu.Lock()
		defer s.tasks.completionMu.Unlock()
		reason := i18n.T(s.lang(ctx), "assistant-tasks.handoff_wait", i18n.Args{"task": handoff.Target.Title, "check": handoff.Target.Check})
		out, err := s.book().RecordHandoff(pctx, *h, reason, handoffChecks{s}, s.supervisionDB(), s.todoDB() != nil)
		if err != nil {
			return err
		}
		recorded = out
		s.logf("task %s: handoff %s confirmed for task %s", origin, handoff.ID, handoff.Target.TodoID)
		return nil
	}()
	if err != nil {
		return fmt.Errorf("the node accepted the message, but the wait could not be confirmed: %w", err)
	}
	s.ledgerCommitEffects(pctx, origin, recorded)
	s.notifyLedgerProgress(recorded.Progress())
	if detail, failed := s.tasks.compactFailures.Take(handoff.Machine, handoff.Session, handoff.ID); failed {
		_, _ = s.finishTaskHandoff(pctx, origin, handoff.ID, "failed", detail, time.Now(), true)
	}
	return nil
}

func (s *Service) reportTaskHandoff(ctx context.Context, machine, session string, receipt todobook.TaskHandoffReceipt, kind, text string, evidence []string, now time.Time) (string, error) {
	if kind != supervisequeue.UpReportDone && kind != supervisequeue.UpReportBlocked {
		return "", fmt.Errorf("a handoff receipt requires kind done or blocked")
	}
	todoID, receiptID := strings.TrimSpace(string(receipt.TodoID)), strings.TrimSpace(string(receipt.ID))
	receipt.Head, receipt.Check = strings.ToLower(strings.TrimSpace(receipt.Head)), strings.TrimSpace(receipt.Check)
	receipt.ArtifactRef = strings.TrimSpace(receipt.ArtifactRef)
	if todoID == "" || receiptID == "" {
		return "", fmt.Errorf("a handoff receipt requires the originating to-do and handoff ID")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	s.tasks.reviews.acquire(todoID)
	defer s.tasks.reviews.release(todoID)
	origin, ok := s.book().Now(todoID)
	if !ok || origin.DoneAt != nil {
		return "", fmt.Errorf("no current handoff for that to-do")
	}
	receiving, owns := s.taskOf(ctx, machine, session)
	matches := func(h *todobook.TaskHandoff) bool {
		return h != nil && owns && !receiving.Cancelled() && !receiving.AgentAborted(machine, session) &&
			h.Target.TodoID == receiving.ID && h.Machine == machine && h.Session == session &&
			h.ID == receiptID && h.Target.Check == receipt.Check && h.MatchesEvidence(receipt)
	}
	if h := origin.Supervision.HandoffResult(); matches(h) {
		if h.Result != "received" && h.Result != "failed" {
			return "", fmt.Errorf("the handoff already ended (%s)", h.Result)
		}
		return "That handoff result is already recorded.", nil
	}
	p := origin.Supervision.Parking()
	if p == nil || !matches(p.Handoff) || !now.Before(p.Until) {
		return "", fmt.Errorf("no matching confirmed handoff; check the originating to-do, handoff ID, evidence (head or artifact_ref) and check")
	}
	outcome := "received"
	if kind == supervisequeue.UpReportBlocked {
		outcome = "failed"
	}
	for _, item := range evidence[:min(8, len(evidence))] {
		if item = clip(strings.TrimSpace(item), 300); item != "" {
			text += "\n" + item
		}
	}
	changed, err := s.finishTaskHandoff(ctx, origin.ID, p.Handoff.ID, outcome,
		agentdelivery.BoundDiagnosticExcerpt(text, p.Handoff.ArtifactRef, "handoff report", agentdelivery.DefaultDiagnosticExcerptBytes), now, false)
	if err != nil {
		return "", err
	}
	if !changed {
		return "", fmt.Errorf("the originating to-do no longer waits for this handoff")
	}
	return "Handoff result recorded for the originating to-do's supervisor.", nil
}

// finishTaskHandoff rechecks the exact park while holding the lock shared
// with to-do completion and Agent reassignment. Only a current park can move.
func (s *Service) finishTaskHandoff(ctx context.Context, id, handoffID, result, detail string, now time.Time, deliveryFailed bool) (bool, error) {
	out, changed, err := s.book().FinishHandoff(ctx, id, handoffID, result, detail, now, deliveryFailed, handoffChecks{s}, s.supervisionDB(), s.todoDB() != nil)
	if err == nil {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if changed {
		v := out.Ledger()
		s.signal(handoffResultSignal(id, v.HandoffResult()))
		s.logf("task %s: handoff %s result %s", id, handoffID, result)
	}
	return changed, err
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
	changed, err := s.finishTaskHandoff(ctx, t.ID, p.Handoff.ID, "", "", now, false)
	if err != nil {
		s.logf("task %s: handoff %s: %v", t.ID, p.Handoff.ID, err)
	}
	if changed {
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
