package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	taskResultWaiting     = "waiting"
	taskResultSending     = "sending"
	taskResultDelivered   = "delivered"
	taskResultRetryable   = "retryable"
	taskResultUnconfirmed = "unconfirmed"
)

// deferredTaskAction belongs to the judgment for one stopped stretch of one run.
// Legacy reporting tasks have only a pending auto-close. For supervised tasks the
// result can be released without authorizing any close or retirement.
type deferredTaskAction struct {
	DeferUntil time.Time `json:"defer_until,omitzero"`
	Parent     string    `json:"parent,omitempty"`
	Close      bool      `json:"close,omitempty"`
	ResultID   string    `json:"result_id,omitempty"`
	Released   bool      `json:"released,omitempty"`
	Round      int       `json:"round,omitempty"`
	Attempt    uint64    `json:"attempt,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	// A refused ordinary review reuses the existing result release protocol.
	// Bind it to the pending round so an old retry can never reopen another one.
	ReviewSince          time.Time `json:"review_since,omitzero"`
	OrchestratorConflict bool      `json:"orchestrator_conflict,omitempty"`
}

type taskResultReport struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	CanSend      bool   `json:"can_send,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Conversation string `json:"conversation,omitempty"`
}

func (d deferredTaskAction) signalKey() string {
	return "result@" + d.ResultID + "/" + strconv.FormatUint(d.Attempt, 10)
}

func (e taskTurn) deferredAction() *deferredTaskAction {
	if e.State != turnDone || e.Judged == nil {
		return nil
	}
	return e.Judged.Deferred
}

// The deadline follows the most recent input on a current Agent. Read receipts
// and live views belong to the unread and retirement paths.
func (s *Service) taskInputDeadline(ctx context.Context, t Todo) time.Time {
	_ = s.loadTaskActivity(ctx)
	var newest time.Time
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil || agent.SessionID == "" {
			continue
		}
		if at, _ := s.taskUserActivityAt(agent.MachineID, agent.SessionID); at.After(newest) {
			newest = at
		}
	}
	if newest.IsZero() {
		return time.Time{}
	}
	return newest.Add(taskUserIdle)
}

func (s *Service) saveDeferredTaskAction(ctx context.Context, todo string, work time.Time, c taskDoneCheck, action deferredTaskAction) bool {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return false
	}
	e, ok := b.doc.Turns[todo]
	if !ok || e.State != turnDone || !e.Work.Equal(work) {
		return false
	}
	if e.deferredAction() != nil {
		return true // re-entry for the same work preserves its original receipt
	}
	if e.Signal != nil && e.Signal.Kind == sigReview {
		return false // the review for this work is already in the delivery path
	}
	e.Signal = nil
	e.Judged = &turnJudged{Check: c, Run: c.run, ReasonKey: c.reasonKey, Unlinked: c.unlinked, At: time.Now().UTC(), Deferred: &action}
	e.JudgeFailures, e.JudgeError, e.restoreUnlinked = 0, "", false
	b.doc.Turns[todo] = e
	key := turnRecoveryKey{Todo: todo, Machine: e.Machine, Session: e.Session}
	delete(b.looked, key)
	delete(b.retry, key)
	s.saveTurnsLocked(ctx)
	return true
}

func (s *Service) taskResultStillCurrent(t Todo, e taskTurn) bool {
	d := e.deferredAction()
	if d == nil || autoDoneSkip(t, e.Work, true) != "" || !s.taskWorkCurrent(t.ID, e.Work) {
		return false
	}
	if d.Close {
		return t.Supervision == nil
	}
	v := t.Supervision
	if !e.resultReviewCurrent(v) || v.state(t) == reviewUserCheck || v.state(t) == reviewClosing {
		return false
	}
	for _, agent := range t.Agents {
		if agent.MachineID == e.Machine && agent.SessionID == e.Session && agent.ReleasedAt == nil && agent.DismissedAt == nil {
			return true
		}
	}
	return false
}

func (e taskTurn) resultReviewCurrent(v *Supervision) bool {
	d := e.deferredAction()
	if d == nil || v == nil || v.Round != d.Round || v.Supervisor != d.Parent {
		return false
	}
	if !d.ReviewSince.IsZero() && (v.State != reviewPending || v.PendingSince == nil ||
		!v.PendingSince.Truncate(time.Microsecond).Equal(d.ReviewSince)) {
		return false
	}
	review := triageLatestReview(v)
	return review == nil || !review.At.After(e.Judged.At)
}

func (s *Service) taskResultRunCurrent(ctx context.Context, id string, e taskTurn) (bool, error) {
	if e.Judged.Run == nil {
		return true, nil
	}
	run, err := s.readTodoRun(ctx, id)
	return err == nil && run != nil && *run == *e.Judged.Run, err
}

// The bool distinguishes an unavailable ledger from a loaded ledger with no turn.
func (s *Service) readResultTurn(ctx context.Context, id string) (taskTurn, bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := s.turnsReadLocked(ctx)
	return b.doc.Turns[id], loaded
}

func (s *Service) taskResultReport(ctx context.Context, t Todo) *taskResultReport {
	if t.DoneAt != nil || t.Supervision == nil || t.Origin == "" {
		return nil
	}
	e, loaded := s.readResultTurn(ctx, t.ID)
	if !loaded {
		rejectTodoListCache(ctx)
	}
	if !loaded || !s.taskResultStillCurrent(t, e) || !s.supervisionAllowed(ctx, superviseSignal{Kind: sigReview}) ||
		s.reporterStopped(ctx, t.Origin) {
		return nil
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); !current {
		if err != nil {
			rejectTodoListCache(ctx)
		}
		return nil
	}
	return s.resultReport(ctx, e)
}

func (s *Service) resultReport(ctx context.Context, e taskTurn) *taskResultReport {
	d := e.deferredAction()
	report := &taskResultReport{ID: d.ResultID, State: d.Outcome, Conversation: d.Parent}
	if report.State == "" {
		if d.Released {
			report.State = taskResultSending
		} else {
			report.State = taskResultWaiting
			report.Reason = i18n.T(s.lang(ctx), "assistant-tasks.result_waiting")
		}
	}
	report.CanSend = report.State == taskResultWaiting || report.State == taskResultRetryable
	if report.State == taskResultRetryable && d.OrchestratorConflict {
		report.Reason = i18n.T(s.lang(ctx), "assistant-tasks.result_model_conflict")
	}
	return report
}

// replaceDeferredTaskAction compares the judgment receipt under the ledger lock.
// A release must be durable before it can enter the supervision outbox.
func (s *Service) replaceDeferredTaskAction(ctx context.Context, id string, expected taskTurn, d deferredTaskAction, retry bool) (taskTurn, error) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[id]
	if !ok || e.Judged != expected.Judged || !e.Work.Equal(expected.Work) ||
		(e.deferredAction() == nil && e.Signal != expected.Signal) {
		return taskTurn{}, errTaskResultChanged
	}
	next := e
	j := *e.Judged
	j.Deferred = &d
	next.Judged = &j
	if retry {
		next.Signal = nil
	}
	b.doc.Turns[id] = next
	if err := s.saveTurnsLocked(ctx); err != nil {
		b.doc.Turns[id] = e
		return taskTurn{}, err
	}
	if retry {
		key := turnRecoveryKey{Todo: id, Machine: e.Machine, Session: e.Session}
		delete(b.looked, key)
		delete(b.retry, key)
	}
	return next, nil
}

// Recovery has already matched the current end of the turn. Manual releases also
// come here, after checking that the Agent is stopped. Both use the same ledger
// receipt and normal supervisor routing, under the lock used for new work.
func (s *Service) resumeDeferredTaskAction(ctx context.Context, t Todo, expected taskTurn) bool {
	var closed time.Time // the close stored as the review is released (roundClosed): its round is marked past the lock
	defer markClosed(ctx, s, t.ID, &closed)
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	e, ok := s.turnOf(ctx, t.ID)
	if !ok || e.deferredAction() == nil || !e.Work.Equal(expected.Work) || e.deferredAction().ResultID != expected.deferredAction().ResultID ||
		e.deferredAction().Attempt != expected.deferredAction().Attempt {
		return true
	}
	t, ok = s.todoNow(t.ID)
	if !ok || !s.taskResultStillCurrent(t, e) {
		return true
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); err != nil || !current {
		return err == nil
	}
	d := *e.deferredAction()
	if e.Signal != nil || d.Outcome != "" {
		return true // the durable review signal or its final outcome owns delivery
	}
	if !d.Released {
		if until := s.taskInputDeadline(ctx, t); until.After(d.DeferUntil) {
			d.DeferUntil = until
		}
		d.Released = !s.taskActivityNow().Before(d.DeferUntil)
		if d != *e.deferredAction() {
			var err error
			e, err = s.replaceDeferredTaskAction(ctx, t.ID, e, d, false)
			if err != nil {
				return false
			}
		}
		if !d.Released {
			return false
		}
	}
	j := e.Judged
	c := j.Check
	c.run, c.reasonKey, c.unlinked = j.Run, j.ReasonKey, j.Unlinked
	if !d.ReviewSince.IsZero() {
		// This round was already closed and judged. Retry only the review
		// handback, never the work, automatic review or acceptance.
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(t.Supervision), Detail: c.Reason})
		now, _ := s.turnOf(ctx, t.ID)
		return now.Work.Equal(e.Work) && now.Signal.matches(superviseSignal{Kind: sigReview, Key: d.signalKey(), To: d.Parent})
	}
	if d.Close {
		reason := c.Reason
		if reason == "" {
			reason = models.Mc(s.lang(ctx), doneReasonFallback)
		}
		closed, err := s.autoDoneTodo(ctx, t.ID, reason, e.Work, c.run)
		if closed {
			s.taskClosedReport(t, reason)
		}
		return err == nil
	}
	// The round closes now, stored before the review is asked for: after a link written again while the review waited
	// (it carried a start read before), before a rework of the review (it opens the next round). Not stored: not asked.
	if closed, ok = roundClosed(ctx, s, t.ID, time.Now().UTC()); !ok {
		closed = time.Time{}
		return false
	}
	s.superviseJudged(ctx, t, e.Work, c, nil)
	s.todosChanged(ctx)
	now, _ := s.turnOf(ctx, t.ID)
	// An independent review can take ownership before the parent is woken.
	latest, _ := s.todoNow(t.ID)
	a := latest.Supervision
	return now.Signal != nil || a != nil && a.AutoReview != nil && a.AutoReview.Work == e.Work.UTC().Format(time.RFC3339Nano)
}

var errTaskResultChanged = errors.New("the task result has changed")

func (s *Service) requestTaskResult(ctx context.Context, id, resultID string) (*taskResultReport, error) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.todoNow(id)
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	e, ok := s.turnOf(ctx, id)
	d := e.deferredAction()
	if !ok || d == nil || d.ResultID == "" || d.ResultID != resultID || !s.taskResultStillCurrent(t, e) ||
		!s.supervisionAllowed(ctx, superviseSignal{Kind: sigReview}) || s.reporterStopped(ctx, t.Origin) {
		return nil, errTaskResultChanged
	}
	if current, err := s.taskResultRunCurrent(ctx, id, e); err != nil {
		return nil, err
	} else if !current {
		return nil, errTaskResultChanged
	}
	report := s.resultReport(ctx, e)
	if !report.CanSend {
		return report, nil // repeated clicks and the automatic expiry share this delivery
	}
	next := *d
	next.Released = true
	retry := next.Outcome == taskResultRetryable
	if retry {
		next.Outcome = ""
		next.OrchestratorConflict = false
		next.Attempt++
	}
	e, err := s.replaceDeferredTaskAction(ctx, id, e, next, retry)
	if err != nil {
		return nil, err
	}
	s.todosChanged(ctx)
	go func() {
		send, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskDoneTimeout)
		defer cancel()
		if s.taskCompletionCurrent(send, t, e.Work) {
			s.resumeDeferredTaskAction(send, t, e)
		}
	}()
	return s.resultReport(ctx, e), nil
}

func (s *Service) taskResultRoutes() {
	taskRoutesOf(s).HandleWave0S1("POST /api/v1/todos/{id}/send-result", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-tasks.result_owner_only"))
			return
		}
		var in struct {
			ResultID string `json:"result_id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in) != nil || in.ResultID == "" {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-tasks.result_id_required"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		out, err := s.requestTaskResult(r.Context(), r.PathValue("id"), in.ResultID)
		switch {
		case errors.Is(err, db.ErrTodoNotFound):
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-todos.not_found"))
		case errors.Is(err, errTaskResultChanged):
			apierr.WriteCode(w, http.StatusConflict, "task_result_changed", i18n.Err("assistant-tasks.result_changed"))
		case err != nil:
			s.logf("task result: release: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-tasks.result_retryable"))
		default:
			if out.State == taskResultSending {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(out)
			} else {
				apierr.WriteJSON(w, out)
			}
		}
	})
}

func (s *Service) taskResultReviewSignal(ctx context.Context, g superviseSignal) (superviseSignal, bool) {
	if g.Kind != sigReview || g.Recipient != "" || g.externalPRReview() {
		return g, true
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil {
		return g, true
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsReadLocked(ctx) {
		return g, false // a retry can read the durable result and preserve its identity
	}
	e := b.doc.Turns[g.Todo]
	d := e.deferredAction()
	if d == nil || d.ResultID == "" || !e.resultReviewCurrent(t.Supervision) {
		return g, true
	}
	if !d.Released || d.Outcome != "" {
		return g, false
	}
	g.Key, g.TaskResultID, g.To = d.signalKey(), d.ResultID, d.Parent
	return g, true
}

func (g superviseSignal) ordinaryTaskReview() bool {
	return g.Kind == sigReview && g.Recipient == "" && !g.ParkWake && !g.Handoff && !g.externalPRReview()
}

func (s *Service) taskResultSignalCurrent(ctx context.Context, g superviseSignal) (bool, error) {
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false, nil
	}
	e, loaded := s.readResultTurn(ctx, t.ID)
	if !loaded {
		return false, errors.New("the task turn ledger is unavailable")
	}
	d := e.deferredAction()
	if g.TaskResultID == "" {
		// A crash after recording a refusal can leave the original digest
		// in the outbox. Only the explicit retry can now send this review.
		return d == nil || d.ReviewSince.IsZero() || !e.resultReviewCurrent(t.Supervision), nil
	}
	if d == nil || d.ResultID != g.TaskResultID || d.signalKey() != g.Key ||
		d.Outcome != "" || !s.taskResultStillCurrent(t, e) {
		return false, nil
	}
	return s.taskResultRunCurrent(ctx, t.ID, e)
}

func (s *Service) markTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome string) {
	s.recordTaskResultOutcome(ctx, signals, outcome, "")
}

func (s *Service) saveReviewRefusal(ctx context.Context, to string, msg relayMsg, outcome string) bool {
	signals, ok := decodeDigestSignals(msg.Signals)
	if !ok {
		return true // legacy unstructured supervision has no result identity
	}
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	return s.ensureTodosLoaded(ctx) == nil && s.recordTaskResultOutcome(ctx, signals, outcome, to)
}

// A normal review has no deferred result. Only promote its exact, still-current
// turn on a model refusal. Other signals in the digest have their own owners.
func (s *Service) refusedReviewResult(g superviseSignal, e taskTurn, to string) (deferredTaskAction, bool) {
	if to == "" || !g.ordinaryTaskReview() ||
		e.State != turnDone || e.Judged == nil || e.Judged.Check.Verdict != verdictDone ||
		e.Signal == nil || !e.Signal.matches(g) || e.deferredAction() != nil {
		return deferredTaskAction{}, false
	}
	t, ok := s.todoNow(g.Todo)
	v := t.Supervision
	if !ok || v == nil || v.Supervisor != to || v.PendingSince == nil || v.state(t) != reviewPending ||
		(g.Key != reviewKey(v) && g.Key != ordinaryReviewKey(*v.PendingSince)) || v.handoffResult() != nil {
		return deferredTaskAction{}, false
	}
	d := deferredTaskAction{Parent: to, Round: v.Round, ResultID: randomHex(12), Released: true,
		ReviewSince: v.PendingSince.UTC().Truncate(time.Microsecond)}
	j := *e.Judged
	j.Deferred, e.Judged = &d, &j
	return d, s.taskResultStillCurrent(t, e)
}

func (s *Service) recordTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome, refusedTo string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	for _, g := range signals {
		if g.TaskResultID == "" && (refusedTo == "" || !g.ordinaryTaskReview()) {
			continue
		}
		for {
			e, loaded := s.readResultTurn(ctx, g.Todo)
			if !loaded {
				return false
			}
			d := e.deferredAction()
			var next deferredTaskAction
			if g.TaskResultID == "" {
				var ok bool
				if next, ok = s.refusedReviewResult(g, e, refusedTo); !ok {
					break
				}
			} else if d == nil || d.ResultID != g.TaskResultID || d.signalKey() != g.Key || d.Outcome == taskResultDelivered || d.Outcome == outcome ||
				(d.Outcome == taskResultUnconfirmed && outcome != taskResultDelivered) {
				break
			} else {
				next = *d
			}
			next.Outcome = outcome
			next.OrchestratorConflict = refusedTo != "" && outcome == taskResultRetryable
			_, err := s.replaceDeferredTaskAction(ctx, g.Todo, e, next, false)
			if errors.Is(err, errTaskResultChanged) {
				continue
			}
			if err == nil {
				s.todosChanged(ctx)
			} else {
				s.logf("task %s: save result outcome: %v", g.Todo, err)
				return false
			}
			break
		}
	}
	return true
}

func (s *Service) markRelayTaskResultOutcome(ctx context.Context, msg relayMsg, outcome string) {
	if signals, ok := decodeDigestSignals(msg.Signals); ok {
		s.markTaskResultOutcome(ctx, signals, outcome)
	}
}
