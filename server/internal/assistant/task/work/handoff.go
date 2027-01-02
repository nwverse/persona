package work

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// deviceSessionSend is the node method that delivers a handoff message. It mirrors assistantwire.DeviceSessionSend.
const deviceSessionSend = "session.send"

// AgentSendReply is the node acknowledgement for a session.send call.
type AgentSendReply struct {
	OK               bool `json:"ok"`
	Queued           bool `json:"queued"`
	CompactAfterTurn bool `json:"compact_after_turn"`
	Compacted        bool `json:"compacted"`
}

// HandoffCommit is one earlier ledger commit's detached outcome inside a handoff operation.
type HandoffCommit struct {
	ledger   todobook.LedgerResult
	progress taskapp.TerminalEvent
}

// Ledger returns the commit's published ledger result.
func (c HandoffCommit) Ledger() todobook.LedgerResult { return c.ledger }

// Progress returns the commit's terminal progress event.
func (c HandoffCommit) Progress() taskapp.TerminalEvent { return c.progress }

// HandoffResult is the detached outcome of a handoff write. The root applies the ledger and progress effects and the
// handoff result signal after the work call returns, outside the review/completion locks. Ledger and Progress describe
// the final commit; Preceding carries earlier commits of the same call whose effects must publish first (SendHandoff
// records the park and may immediately finish it for a compact-delivery failure).
type HandoffResult struct {
	id        string
	ledger    todobook.LedgerResult
	progress  taskapp.TerminalEvent
	handoff   *todobook.TaskHandoff
	preceding []HandoffCommit
}

// ID returns the originating to-do.
func (r HandoffResult) ID() string { return r.id }

// Ledger returns the final ledger commit result.
func (r HandoffResult) Ledger() todobook.LedgerResult { return r.ledger }

// Progress returns the final commit's terminal progress event.
func (r HandoffResult) Progress() taskapp.TerminalEvent { return r.progress }

// Handoff returns the handoff whose result changed, for the root signal; nil when nothing changed.
func (r HandoffResult) Handoff() *todobook.TaskHandoff { return r.handoff }

// Preceding returns earlier commits in order, whose root effects publish before the final commit.
func (r HandoffResult) Preceding() []HandoffCommit { return r.preceding }

type workHandoffChecks struct {
	state *State
}

func (c workHandoffChecks) OwnerWait(t todobook.Todo) bool {
	return c.state.cfg.host.OwnerWait(t)
}

func (c workHandoffChecks) WorkStarted(id string) time.Time {
	return c.state.WorkStarted(id)
}

// SendHandoff sends the prepared handoff and records it only after an explicit node acknowledgement. The source
// review lock spans the freshness check, node send and ledger confirmation. reason is the localized wait wording the
// root formatted; store and persisted are the root supervision store facts for the durable ledger write.
func (s *State) SendHandoff(ctx context.Context, h *todobook.PreparedHandoff, params map[string]any, sent *AgentSendReply, reason string, store roundbind.SupervisionStore, persisted bool) (HandoffResult, error) {
	origin, handoff := h.Origin(), h.Task()
	s.acquireReview(origin)
	defer s.releaseReview(origin)

	checks := workHandoffChecks{state: s}
	if !s.rows().HandoffCurrent(*h, checks) {
		return HandoffResult{}, fmt.Errorf("the originating to-do changed; nothing was sent")
	}

	receiving, ok := s.rows().LoadedTaskOf(handoff.Machine, handoff.Session)
	if !ok || receiving.ID != handoff.Target.TodoID || receiving.Cancelled() || receiving.AgentAborted(handoff.Machine, handoff.Session) {
		return HandoffResult{}, fmt.Errorf("the receiving Agent no longer belongs to the named to-do; nothing was sent")
	}

	if err := s.cfg.host.Call(ctx, handoff.Machine, deviceSessionSend, params, sent); err != nil {
		if callerror.SendUnknown(err) {
			return HandoffResult{}, fmt.Errorf("%w (handoff delivery is unconfirmed; no wait was recorded)", err)
		}
		return HandoffResult{}, err
	}
	if sent == nil || !sent.OK {
		return HandoffResult{}, fmt.Errorf("the node did not confirm delivery of the send; no handoff was recorded")
	}

	// Once acknowledged (immediate, queued, or held for post-turn compaction), persist the parked handoff ledger
	// even if the supervisor stopped waiting for the answer.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	var recorded todobook.LedgerResult
	err := func() error {
		s.completionMu.Lock()
		defer s.completionMu.Unlock()
		out, err := s.rows().RecordHandoff(pctx, *h, reason, checks, store, persisted)
		if err != nil {
			return err
		}
		recorded = out
		s.logf("task %s: handoff %s confirmed for task %s", origin, handoff.ID, handoff.Target.TodoID)
		return nil
	}()
	if err != nil {
		return HandoffResult{}, fmt.Errorf("the node accepted the message, but the wait could not be confirmed: %w", err)
	}

	result := HandoffResult{id: origin, ledger: recorded, progress: recorded.Progress()}

	if detail, failed := s.cfg.compact.Take(handoff.Machine, handoff.Session, handoff.ID); failed {
		finish, _, ferr := s.finishHandoff(pctx, origin, handoff.ID, "failed", detail, s.now(), true, store, persisted)
		if ferr == nil {
			result.preceding = []HandoffCommit{{ledger: recorded, progress: recorded.Progress()}}
			result.ledger = finish.ledger
			result.progress = finish.progress
			result.handoff = finish.handoff
		}
	}
	return result, nil
}

// ReportHandoff records a done/blocked receipt for the matching active handoff.
func (s *State) ReportHandoff(ctx context.Context, machine, session string, receipt todobook.TaskHandoffReceipt, kind, text string, evidence []string, now time.Time, store roundbind.SupervisionStore, persisted bool) (string, HandoffResult, error) {
	if kind != supervisequeue.UpReportDone && kind != supervisequeue.UpReportBlocked {
		return "", HandoffResult{}, fmt.Errorf("a handoff receipt requires kind done or blocked")
	}

	todoID := strings.TrimSpace(string(receipt.TodoID))
	receiptID := strings.TrimSpace(string(receipt.ID))
	receipt.Head = strings.ToLower(strings.TrimSpace(receipt.Head))
	receipt.Check = strings.TrimSpace(receipt.Check)
	receipt.ArtifactRef = strings.TrimSpace(receipt.ArtifactRef)
	if todoID == "" || receiptID == "" {
		return "", HandoffResult{}, fmt.Errorf("a handoff receipt requires the originating to-do and handoff ID")
	}

	if err := s.cfg.host.EnsureLoaded(ctx); err != nil {
		return "", HandoffResult{}, err
	}

	s.acquireReview(todoID)
	defer s.releaseReview(todoID)

	origin, ok := s.rows().Now(todoID)
	if !ok || origin.DoneAt != nil {
		return "", HandoffResult{}, fmt.Errorf("no current handoff for that to-do")
	}

	receiving, owns := s.rows().LoadedTaskOf(machine, session)
	matches := func(h *todobook.TaskHandoff) bool {
		return h != nil && owns && !receiving.Cancelled() && !receiving.AgentAborted(machine, session) &&
			h.Target.TodoID == receiving.ID && h.Machine == machine && h.Session == session &&
			h.ID == receiptID && h.Target.Check == receipt.Check && h.MatchesEvidence(receipt)
	}

	if h := origin.Supervision.HandoffResult(); matches(h) {
		if h.Result != "received" && h.Result != "failed" {
			return "", HandoffResult{}, fmt.Errorf("the handoff already ended (%s)", h.Result)
		}
		return "That handoff result is already recorded.", HandoffResult{id: todoID}, nil
	}

	p := origin.Supervision.Parking()
	if p == nil || !matches(p.Handoff) || !now.Before(p.Until) {
		return "", HandoffResult{}, fmt.Errorf("no matching confirmed handoff; check the originating to-do, handoff ID, evidence (head or artifact_ref) and check")
	}

	outcome := "received"
	if kind == supervisequeue.UpReportBlocked {
		outcome = "failed"
	}
	for _, item := range evidence[:min(8, len(evidence))] {
		if item = textfmt.Clip(strings.TrimSpace(item), 300); item != "" {
			text += "\n" + item
		}
	}

	result, changed, err := s.finishHandoff(ctx, origin.ID, p.Handoff.ID, outcome,
		agentdelivery.BoundDiagnosticExcerpt(text, p.Handoff.ArtifactRef, "handoff report", agentdelivery.DefaultDiagnosticExcerptBytes), now, false, store, persisted)
	if err != nil {
		return "", HandoffResult{}, err
	}
	if !changed {
		return "", HandoffResult{}, fmt.Errorf("the originating to-do no longer waits for this handoff")
	}
	return "Handoff result recorded for the originating to-do's supervisor.", result, nil
}

// FailCompactHandoff closes the exact parked handoff named by the latest resident row for one compact-delivery failure.
// The root owns matching and Remember for an unmatched client message.
func (s *State) FailCompactHandoff(ctx context.Context, id, detail string, now time.Time, store roundbind.SupervisionStore, persisted bool) (HandoffResult, bool) {
	s.acquireReview(id)
	defer s.releaseReview(id)

	cur, exists := s.rows().Now(id)
	if !exists {
		return HandoffResult{}, false
	}
	p := cur.Supervision.Parking()
	if p == nil || p.Handoff == nil {
		return HandoffResult{}, false
	}
	result, changed, _ := s.finishHandoff(ctx, id, p.Handoff.ID, "failed", detail, now, true, store, persisted)
	return result, changed
}

func (s *State) finishHandoff(ctx context.Context, id, handoffID, result, detail string, now time.Time, deliveryFailed bool, store roundbind.SupervisionStore, persisted bool) (HandoffResult, bool, error) {
	out, changed, err := s.rows().FinishHandoff(
		ctx, id, handoffID, result, detail, now, deliveryFailed,
		workHandoffChecks{state: s}, store, persisted,
	)
	res := HandoffResult{id: id, ledger: out, progress: out.Progress()}
	if err == nil && changed {
		ledger := out.Ledger()
		if handoff := ledger.HandoffResult(); handoff != nil {
			res.handoff = handoff
		}
		s.logf("task %s: handoff %s result %s", id, handoffID, result)
	}
	return res, changed, err
}

// FinishHandoff applies a handoff result outside the per-source review section; callers that own that section
// use ReportHandoff or FailCompactHandoff.
func (s *State) FinishHandoff(ctx context.Context, id, handoffID, result, detail string, now time.Time, deliveryFailed bool, store roundbind.SupervisionStore, persisted bool) (HandoffResult, bool, error) {
	return s.finishHandoff(ctx, id, handoffID, result, detail, now, deliveryFailed, store, persisted)
}

// Deferred reports whether the node queued the send or compacted it after the turn.
func (r AgentSendReply) Deferred() bool { return r.Queued || r.CompactAfterTurn }
