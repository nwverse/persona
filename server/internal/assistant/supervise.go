package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/proto"
)

// Supervised tasks (#3124, docs/assistant/unified-entry.md"Supervision"). A task the main conversation hands out (task_plan, or an
// agent_start that became a quiet task) has the main conversation as its supervisor: the task keeps a ledger (what
// done means, how long it should take, where its review stands) and the hub watches it without a model call. What
// needs the supervisor — the work looks finished and waits for review, an agent stopped short of it, waits for an
// answer too long, makes no progress, was cut off or did not start — becomes a signal; the signals of all tasks go to
// the main conversation as one supervision message (the quiet tasks' notices are among them), at most every few minutes, and
// the turn it starts is not pushed unless the assistant pushes (notify_user). The assistant answers with task_review:
// accepted closes the todo unless personal verification is pending (user_check); its agents close later, tasks_close.go.
// rework sends the gaps back to the agent (at
// most maxReworkRounds times), needs_user waits for the user, parked waits for something else until a time
// (parked.go), cancelled ends it.
//
// A supervised todo is never closed by the hub's judge (done.go): a finished stretch of work waits for review instead.
const (
	reviewClosing  = "timeout_closing"
	reviewTimedOut = "timed_out"
)

// Optional rework_kind values on task_review(verdict="rework").
const (
	reworkExternalInput  = "external_input"
	reworkSubstantiveNew = "substantive_new"
	reworkRepeatedError  = "repeated_error"
	reworkLowROIEdge     = "low_roi_edge"
)

// commitTaskReview runs the joint review transaction. Accepted closes take C here; tool-only non-close review
// callers retain their explicit C section so the round recheck stays inside it.
func (s *Service) commitTaskReview(ctx context.Context, in todobook.ReviewInput) (out todobook.ReviewOutcome, err error) {
	var progress taskapp.TerminalEvent
	defer func() {
		if progress.Valid() {
			s.notifyInboxTaskProgress(progress)
		}
	}()
	if in.Close() != nil {
		if in.Close().Accepted() {
			if err = s.outboundCompletionError(ctx, in.ID()); err != nil {
				return out, err
			}
		}
		s.fleet.list.LoadSeen(ctx, activityHost{s})
		_ = s.loadTaskActivity(ctx)
	}
	out, err = func() (todobook.ReviewOutcome, error) {
		if in.Close() != nil && in.Close().Accepted() {
			s.tasks.completionMu.Lock()
			defer s.tasks.completionMu.Unlock()
		}
		if in.Close() != nil {
			s.logicalHistory().RefreshLogicalIndex()
		}
		if in.RehomeCancel() {
			reason := ""
			if in.Close() != nil {
				reason = in.Close().Reason()
			}
			return s.book().CancelRehomed(ctx, in.ID(), reason, in.Store(), in.Persisted(), in.HasStore(), s)
		}
		return s.book().Review(ctx, in)
	}()
	progress = out.Progress()
	if err == nil {
		if !out.Closed() {
			published := out.Published()
			s.ledgerCommitEffects(ctx, in.ID(), published)
		}
		s.book().PublishReview(ctx, out, s)
	}
	return out, err
}

func (s *Service) registerAskUserOwnerWait(ctx context.Context, id, ixID, reason string) {
	if id == "" || ixID == "" {
		return
	}
	now := time.Now().UTC()
	if out, _, err := s.book().RegisterAskUserWait(ctx, id, ixID, reason, now, s.supervisionDB(), s.todoDB() != nil); err != nil {
		s.logf("task %s: register ask_user owner wait %s: %v", id, ixID, err)
	} else {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
}
func (s *Service) clearAskUserOwnerWait(ctx context.Context, ix proto.Interaction, r proto.Resolution) bool {
	id := string(ix.TodoID)
	if id == "" {
		return false
	}
	out, _, cleared, err := s.book().ClearAskUserWait(ctx, id, ix, r, time.Now().UTC(), s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: clear ask_user owner wait %s: %v", id, ix.ID, err)
		return false
	}
	s.ledgerCommitEffects(ctx, id, out)
	s.notifyLedgerProgress(out.Progress())
	return cleared
}
func (s *Service) bindExplicitAskTodo(ctx context.Context, machine, session, explicit string) (string, bool) {
	id := strings.TrimSpace(explicit)
	if id == "" || s.ensureTodosLoaded(ctx) != nil {
		return "", false
	}
	t, ok := s.book().Now(id)
	if !ok || t.DoneAt != nil || t.Cancelled() {
		return "", false
	}
	// A task may not yet have a supervision ledger row; canReviewLedger handles a nil ledger, and the active-agent
	// match below still binds the calling worker.
	if t.Supervision != nil && s.canReviewLedger(ctx, session, t, t.Supervision) {
		return id, true
	}
	for _, a := range t.Agents {
		if a.SessionID == session && a.MachineID == machine && a.Active() {
			return id, true
		}
	}
	return "", false
}
func parkedDueReminder(r *todobook.TaskReview, key string) (int, bool) {
	if r == nil || key == todobook.ParkKey(r)+supervisequeue.WakeRefusalSuffix {
		return 0, r != nil && r.AgentWait != nil && r.AgentWait.RefusalPending
	}
	return taskapp.ParkReminderReceipt(key, todobook.ParkKey(r), !r.DueAt.IsZero(), r.DueResends)
}
func (s *Service) restoreParkAfterSideTurn(ctx context.Context, id string, work time.Time) {
	now := time.Now().UTC()
	out, changed, absorb, err := s.book().RestoreParkAfterSideTurn(ctx, id, now, work, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: restore park after unrelated side turn: %v", id, err)
		return
	}
	s.ledgerCommitEffects(ctx, id, out)
	s.notifyLedgerProgress(out.Progress())
	if changed {
		s.logf("task %s: unrelated turn ended; restored the original park", id)
	}
	if absorb && s.storeTaskCheck(ctx, id, nil) {
		s.todosChanged(ctx)
	}
}

// supervisionDB is the ledgers' store (nil: they are kept in memory only) through the gate of task supervision's
// writes: a service stopped for good writes no ledger, whatever context its caller has (stopTasks).
func (s *Service) supervisionDB() roundbind.SupervisionStore {
	st, _ := s.store().(roundbind.SupervisionStore)
	return s.tasks.judging.GatedSupervision(st)
}

func cleanDoneWhen(list []string) []string { return taskapp.CleanDoneWhen(list) }

// superviseTodo makes todo id a supervised task of conversation supervisor. A persistence failure leaves its in-memory
// ledger untouched; callers that must not start untracked work check the returned error.
func (s *Service) superviseTodo(ctx context.Context, id, supervisor string, doneWhen []string, expect int, source ...string) error {
	_, err := s.superviseTodoGuarded(ctx, id, supervisor, doneWhen, expect, false, source...)
	return err
}
func (s *Service) superviseTodoGuarded(ctx context.Context, id, supervisor string, doneWhen []string, expect int, onlyIfNil bool, source ...string) (bool, error) {
	sourceName := ""
	if len(source) > 0 {
		sourceName = source[0]
	}
	if onlyIfNil {
		s.supervise.routingMu.Lock()
		defer s.supervise.routingMu.Unlock()
	}
	direction := ""
	if dir := tododir.SupervisorDirection(ctx, supervisor, todobook.Todo{Supervision: &todobook.Supervision{Supervisor: supervisor}}, s.isLeader, s.directionForTodo); dir != "" {
		direction = dir
	}
	out, _, err := s.book().AssignSupervisor(ctx, id, supervisor, doneWhen, expect, onlyIfNil, direction, sourceName, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: supervision: %v", id, err)
	} else {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	return out.Applied(), err
}

// startSupervisionRound: a plan's task took todo id over to start a new Agent on it (task_plan continues, or its
// todo_id; takeTodoForTask), so the work from here is a new round of its supervision (#11553). A terminal review of the
// work before it (accepted or cancelled) stays in the ledger's reviews, as history, and no longer decides the to-do's
// state: the ledger goes back to going on, with no reworks and no owner wait yet. Otherwise every client (web
// acceptanceStands, Apple, Android and the hub's triage alike) went on showing the earlier round's acceptance on the
// new work, filed the to-do under Just finished or Done whenever its new Agent stopped, and superviseJudged dropped the
// new round's stops as more work sent after an acceptance. That rule stays for what it was made for (#3156, #7539):
// more work sent to an accepted task's Agent, a message on its card, a Reopen by hand. A to-do with no ledger gets
// none here, and a ledger in any other state is the current round's already.
func (s *Service) startSupervisionRound(ctx context.Context, id string) {
	t, ok := s.book().Now(id)
	if !ok || t.Supervision == nil {
		return
	}
	s.clearDriftCheck(id)
	s.tasks.turns.ClearPlaceholder(ctx, id, false)
	wasParked := t.Supervision.Parking() != nil
	out, _, err := s.book().StartSupervisionRound(ctx, id, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: new supervision round: %v", id, err)
		return
	}
	s.ledgerCommitEffects(ctx, id, out)
	s.notifyLedgerProgress(out.Progress())
	if wasParked {
		s.dropPendingSignals(id, supervisequeue.SigParkedDue)
	}
}

func (s *Service) dropPendingSignals(id string, kinds ...string) { // named in-process/durable pending keys
	keys := make([]string, len(kinds))
	for i, kind := range kinds {
		keys[i] = id + "|" + kind
	}
	s.supervise.mu.Lock()
	forgetPendingLocked(s, keys...)
	s.supervise.mu.Unlock()
}

// noteProgress keeps p as supervised task id's progress (in memory, no ledger write: see Supervision.Progress) and
// tells the apps; false when id is no supervised task or p is a legacy startup notice.
func (s *Service) noteProgress(ctx context.Context, id string, p todobook.TaskProgress) bool {
	if todobook.IsCodexRouteProgress(&p) {
		return false
	}
	ok := s.book().SetLedgerProgress(id, p)
	if ok {
		s.todosChanged(ctx)
	}
	return ok
}

// clearDoneProgress drops a prior turn's in-memory done report when a new turn begins on supervised task id, so an
// earlier done report cannot settle shells left behind by a later turn (#16418).
func (s *Service) clearDoneProgress(ctx context.Context, id string) {
	if s.book().ClearDoneProgress(id) {
		s.todosChanged(ctx)
	}
}

// ---- the snapshot ----
// taskHealth is how supervised task t stands, for the snapshot: a label and a rank (lower: the more it needs the
// assistant). "" for a task that is not supervised.
func taskHealth(t todobook.Todo, agents []proto.Session, now time.Time) (string, int) {
	v := t.Supervision
	if v == nil {
		return "", 5
	}
	if label, rank, ok := taskapp.TaskHealthByState(v.StateOf(t), triageReviewState(t) == todobook.ReviewNeedsUser, func() string { return parkedHealth(v.ParkedOf(), now.Location()) }); ok {
		return label, rank
	}
	if t.FailedStart() {
		// Its agent never started: stored done (#1077) but nothing was done. Only the supervisor can retry it, so it
		// heads the list rather than sitting among the finished ones.
		return "启动失败，待你处理（重试只有你能做）", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if v.Investigation != nil && v.Investigation.Rejections.AwaitingAction() {
		return closeoutgate.HealthLabel(v.Investigation.Rejections.Count()), 0
	}
	if t.DoneAt != nil {
		return "", 8
	}
	if v.Waits != nil { // the judge found it stopped on what its agent says is the owner's decision (#1277)
		return "Agent 停下说要用户拍板：先判断是不是用户的事，别直接验收", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if snapshotDoneRule(t, agents, nil, nil, now, now.Location()) == ruleAccepted {
		// v.state masks an accepted review after reopening; acceptanceStands inside the shared triage rule still holds
		// until a newer review. Reopened accepted work is normal, not a second delivery awaiting review (#5732).
		return "正常", 5 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if deliveryAwaitsReview(t, agents) {
		return "已交付·待看", 1 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if b := t.StoppedRuntimeBlock(agents); b != nil {
		return blockHealth(*b, now), 2
	}
	if label, rank, ok := taskapp.TaskHealthByAgents(agents, now, stallAfter(v.ExpectMinutes), taskprojection.AliveBackgroundWork, taskprojection.LastSessionProgress, v.ActiveTimeSince, schedule.HumanDuration); ok {
		return label, rank
	}
	if v.StateOf(t) == todobook.ReviewRework {
		return fmt.Sprintf("返工第 %d 轮", v.Round), 3
	}
	return "正常", 5
}
