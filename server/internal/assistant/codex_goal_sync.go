package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Codex goal parking follows the task's wait state, not the wording of its reports. This book keeps
// the last generation sent to each Agent. The dedupe book stays in memory: a manager restart does one
// reconciliation for connected machines, the node's durable pause ownership prevents a resume of
// somebody else's pause, and the wake fence is persisted in codex_wake_fences (#33849).
type goalSyncBook struct {
	mu       sync.Mutex
	sessions codexgoal.DedupeBook
	armed    map[string]bool
	wake     dispatchguard.WakeBook
	terminal codexgoal.Book // the durable suppression of terminal failures
	// wakeFences holds wait episodes whose goal was just resumed for a hub wake; durable across restarts.
	wakeFences codexwake.FenceBook
}

func wakeKey(ref SessionRef) codexwake.Key {
	return codexwake.Key{Machine: wireids.MachineID(ref.MachineID), Session: wireids.SessionID(ref.SessionID)}
}

func (s *Service) wakeStore() codexwake.Store {
	store, _ := s.store().(codexwake.Store)
	return store
}

func (s *Service) fenceStore() codexwake.FenceStore {
	store, _ := s.store().(codexwake.FenceStore)
	return store
}

var _ codexwake.Store = (*db.DB)(nil)

// syncCodexGoalsSoon coalesces the several task writes of one review/report. It is not a retry
// timer: it only schedules one comparison after a task change.
func (s *Service) syncCodexGoalsSoon(ctx context.Context) {
	if s.devs == nil {
		return
	}
	s.goalSync.mu.Lock()
	if s.goalSync.armed == nil {
		s.goalSync.armed = map[string]bool{}
	}
	if s.goalSync.armed["all"] {
		s.goalSync.mu.Unlock()
		return
	}
	s.goalSync.armed["all"] = true
	s.goalSync.mu.Unlock()
	runCtx := context.WithoutCancel(ctx)
	time.AfterFunc(todosSettle, func() {
		s.goalSync.mu.Lock()
		delete(s.goalSync.armed, "all")
		s.goalSync.mu.Unlock()
		if err := s.ensureTodosLoaded(runCtx); err != nil {
			return
		}
		s.todos.mu.RLock()
		tasks := make([]Todo, 0, len(s.todos.todos))
		for _, t := range s.todos.todos {
			if t.DoneAt == nil || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
				return a.ReleasedAt == nil && a.DismissedAt == nil
			}) {
				tasks = append(tasks, copyTodoLocked(t))
			}
		}
		s.todos.mu.RUnlock()
		for _, t := range tasks {
			s.syncCodexGoalsForTask(runCtx, t)
		}
	})
}

var goalResumeRetryDelay = time.Minute

var errGoalResumeFailed = errors.New("the paused Codex goal could not be resumed")

// taskGoalWait adapts the root Todo to codexgoal's wait-generation identity (legacy query and push sync).
func taskGoalWait(t Todo) (bool, string) {
	var parkAt time.Time
	parked := false
	if p := t.Supervision.parking(); p != nil {
		parked, parkAt = true, p.At
	}
	return codexgoal.WaitGeneration(t.DoneAt != nil, parked, parkAt,
		t.Phase == assistantwire.TaskPhaseWaiting, t.WaitState)
}

// sessionGoalLinks aggregates every open, non-released task linked to one Codex session and maps
// each to its wait identity. The triggering task is always included first (it may be absent from
// the loaded map in narrow unit harnesses); sibling tasks come from the loaded todo set.
func (s *Service) sessionGoalLinks(current Todo, machine, session string) []codexgoal.Link {
	seen := map[string]bool{current.ID: true}
	links := make([]codexgoal.Link, 0, 2)
	add := func(tt Todo) {
		w, g := taskGoalWait(tt)
		links = append(links, codexgoal.NewLink(w, g))
	}
	for _, a := range current.Agents {
		if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
			add(current)
			break
		}
	}
	s.todos.mu.RLock()
	for _, candidate := range s.todos.todos {
		if candidate.DoneAt != nil || seen[candidate.ID] {
			continue
		}
		for _, a := range candidate.Agents {
			if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
				seen[candidate.ID] = true
				add(copyTodoLocked(candidate))
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	return links
}

// syncCodexGoalsForTask is called after task and supervision writes. It sends only changed generations;
// a failed generation is marked and is not retried by subsequent unrelated task updates.
func (s *Service) syncCodexGoalsForTask(ctx context.Context, t Todo, reconnect ...bool) {
	reconcile := len(reconnect) > 0 && reconnect[0]
	if s.devs == nil {
		return
	}
	waiting, generation := taskGoalWait(t)
	for _, a := range t.Agents {
		if a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		machine := s.canonical(a.MachineID)
		summary, ok := s.devs.Summary(machine)
		if machine == "" || !ok || !summary.GoalSync {
			continue
		}
		row, listed := s.devs.Session(machine, a.SessionID)
		if !listed || row.Agent != "codex" {
			continue
		}
		ref := SessionRef{MachineID: machine, SessionID: a.SessionID}
		key := wakeKey(ref)
		// Session-wide aggregation: a pause is allowed only when every linked task is waiting. One
		// active/just-woken sibling blocks the pause even when this task is waiting (#33849).
		links := s.sessionGoalLinks(t, machine, a.SessionID)
		allWaiting := len(links) > 0
		for _, l := range links {
			if !l.Waiting() {
				allWaiting = false
				break
			}
		}
		if waiting && allWaiting && row.Goal == nil {
			continue
		}
		// A terminal failure (dead terminal/thread/goal) is suppressed durably until the session
		// incarnation changes or a sync succeeds; this beats the restart reconciliation retry.
		if s.goalSync.terminal.Suppressed(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID), codexgoal.Incarnation(row)) {
			continue
		}
		if waiting && !allWaiting {
			s.logf("task %s: Codex goal pause for %s suppressed by session aggregation: a linked task is active or just woken (reconcile=%v)", t.ID, ref.SessionID, reconcile)
			continue
		}
		if !waiting && !allWaiting {
			// Every linked task has left the wait: release the durable fence promptly. If a
			// sibling still waits, its own aggregation/fence keeps the thread protected.
			if _, err := s.goalSync.wakeFences.Clear(ctx, s.fenceStore(), key); err != nil {
				s.logf("task %s: wake fence clear failed for %s: %v", t.ID, ref.SessionID, err)
			}
		}
		if waiting {
			generation = codexgoal.AggregateWaitGeneration(links)
			if generation == "" {
				generation = "clear"
			}
		} else if generation == "" {
			generation = "clear"
		}
		if waiting {
			fenced, ferr := s.goalSync.wakeFences.Fenced(ctx, s.fenceStore(), key, generation, time.Now())
			if ferr != nil {
				s.logf("task %s: wake fence read unavailable for %s: %v", t.ID, ref.SessionID, ferr)
			} else if fenced {
				// The goal was just confirmed resumed for the wake this same session episode started.
				// A pause computed from a pre-clear snapshot must not land inside the wake work
				// (#30468), and the durable fence survives a manager restart (#33849). The fence keys
				// the exact aggregated generation; a genuinely new wait gets a new generation.
				s.logf("task %s: Codex goal pause for %s suppressed by active wake fence generation %s (reconcile=%v)", t.ID, ref.SessionID, generation, reconcile)
				continue
			}
		}
		if !s.goalSyncShouldSend(ref, waiting, generation, reconcile) {
			continue
		}
		params := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(a.SessionID), Waiting: waiting, Generation: generation, Reconcile: reconcile}
		if waiting {
			s.goalSync.wake.RememberPark(key, generation)
		}
		if !waiting && !reconcile {
			generation, err := s.goalSync.wake.Generation(ctx, s.wakeStore(), key)
			if err != nil {
				s.logf("task %s: wake state unavailable: %v", t.ID, err)
				continue
			}
			params.Generation = generation
			params.WakeCheck = true
			if _, _, err := s.resumeCodexGoalForWake(ctx, t, ref, params); err != nil {
				s.logf("task %s: wake goal resume blocked: %v", t.ID, err)
			}
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		var reply assistantwire.GoalSyncReply
		err := s.nodeCall(callCtx, machine, assistantwire.NodeGoalSync, params, &reply)
		cancel()
		if err != nil {
			reply = assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}
		}
		if err == nil && reply.Action != assistantwire.GoalSyncFailed {
			// A confirmed transition proves the session is usable again: lift terminal suppression.
			s.goalSync.terminal.Clear(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID))
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, waiting, reply, err, row)
	}
}

func (s *Service) goalSyncShouldSend(ref SessionRef, waiting bool, generation string, reconnect bool) bool {
	return s.goalSync.sessions.ShouldSend(ref, waiting, generation, reconnect)
}

func (s *Service) goalSyncResult(ctx context.Context, t Todo, ref SessionRef, generation string, waiting bool, reply assistantwire.GoalSyncReply, callErr error, row proto.Session) {
	failed := callErr != nil || reply.Action == assistantwire.GoalSyncFailed
	s.goalSync.sessions.Record(ref, generation, waiting, failed)
	if !failed {
		return
	}
	detail := strings.TrimSpace(string(reply.Error))
	if callErr != nil {
		detail = callErr.Error()
	}
	if detail == "" {
		detail = "the node did not apply the goal transition"
	}
	s.logf("task %s: Codex goal sync for %s failed once: %s", t.ID, ref.SessionID, detail)
	code, terminal, alert := s.goalSync.terminal.Failed(ctx, s.store(), s.logf, codexgoal.Key(ref.MachineID, ref.SessionID), reply, callErr, clip(detail, 500), generation, codexgoal.Incarnation(row))
	if s.goalSyncReportFailure != nil {
		// Tests observe failures through this hook. The durable pre-send suppression is what keeps
		// restart/reconcile re-entry from reaching here; alert marks a new terminal episode.
		s.goalSyncReportFailure(t, ref, detail)
		return
	}
	if terminal && !alert {
		// This dead session was already reported for the same terminal episode; the durable record
		// survives restarts, so do not wake the supervisor again.
		return
	}
	// The existing check-error channel reaches the task's supervisor without inventing an Agent
	// report or changing its phase. For terminal failures the key is session-stable so the digest
	// dedupes across wait generations; transient failures keep the generation-scoped key.
	key := "codex_goal_sync:" + generation
	if terminal {
		key = "codex_goal_sync:terminal:" + ref.MachineID + ":" + ref.SessionID + ":" + string(code)
	}
	s.signal(superviseSignal{
		Todo: t.ID, Kind: sigCheck, Report: checkErrorReport,
		Key:     key,
		Machine: ref.MachineID, Session: ref.SessionID,
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.codex_goal_sync_failed", i18n.Args{"reason": clip(detail, 500)}),
	})
}

// resumeCodexGoalForWake is the synchronous barrier before an Agent receives a wake. The durable episode survives a
// manager restart; unsupported old nodes retain their previous send behavior. It returns resumed=true when the node
// actually changed the goal from paused to active; false covers an already-active goal, a pause this guard does not
// own (an owner manual pause), or an unsupported old node.
func (s *Service) resumeCodexGoalForWake(ctx context.Context, t Todo, ref SessionRef, params assistantwire.GoalSyncParams) (resumed bool, manual bool, err error) {
	var failureCode assistantwire.GoalSyncErrorCode
	result, err := s.goalSync.wake.Recover(ctx, s.wakeStore(), wakeKey(ref), params.Generation, goalResumeRetryDelay,
		func(callCtx context.Context, attempt int) error {
			params.Retry = attempt > 1
			rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(callCtx), 35*time.Second)
			defer cancel()
			rpcCtx = dispatchguard.WithWakeBypass(rpcCtx)
			var reply assistantwire.GoalSyncReply
			var callErr error
			if s.devs != nil {
				callErr = s.nodeCall(rpcCtx, ref.MachineID, assistantwire.NodeGoalSync, params, &reply)
			} else {
				callErr = s.call(rpcCtx, ref.MachineID, assistantwire.NodeGoalSync, params, &reply)
			}
			if callErr != nil && callerror.GoalSyncUnsupported(callErr) {
				return codexwake.ErrUnsupported
			}
			if callErr == nil && reply.Action != assistantwire.GoalSyncFailed {
				s.goalSync.terminal.Clear(callCtx, s.store(), s.logf, codexgoal.Key(ref.MachineID, ref.SessionID))
				s.goalSyncSucceeded(ref, params.Generation)
				manual = reply.ManualPause
				// Only a confirmed resume needs the same-episode pause fence. An unchanged reply
				// means the goal was already active or is an owner-manual pause; there is no
				// restored-active race to fence.
				if reply.Action == assistantwire.GoalSyncResumed {
					resumed = true
					if armErr := s.goalSync.wakeFences.Arm(callCtx, s.fenceStore(), wakeKey(ref), params.Generation, time.Now()); armErr != nil {
						s.logf("task %s: persist wake fence for %s failed: %v", t.ID, ref.SessionID, armErr)
					}
				}
				return nil
			}
			if callErr == nil {
				callErr = errors.New(strings.TrimSpace(string(reply.Error)))
				if callErr.Error() == "" {
					callErr = errGoalResumeFailed
				}
			}
			failureCode = codexgoal.FailureCode(reply, callErr)
			s.logf("task %s: Codex goal/wake recovery attempt %d/3 failed for %s: %v", t.ID, attempt, ref.SessionID, callErr)
			return callErr
		})
	if result.Alert {
		detail := codexwake.TerminalError(result.State)
		var row proto.Session
		if s.devs != nil {
			row, _ = s.devs.Session(ref.MachineID, ref.SessionID)
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, false,
			assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Code: failureCode, Error: result.State.LastError}, detail, row)
		if markErr := s.goalSync.wake.MarkAlerted(ctx, s.wakeStore(), result.State); markErr != nil {
			s.logf("task %s: persist wake alert marker: %v", t.ID, markErr)
		}
	}
	return resumed, manual, err
}

// goalSyncSucceeded records the in-memory pause/wake comparison after a confirmed resume. The
// caller arms the wake fence only when the node actually changed paused -> active.
func (s *Service) goalSyncSucceeded(ref SessionRef, generation string) {
	s.goalSync.sessions.MarkSucceeded(ref, generation)
}

// goalWakeBeforeSend applies the recovery barrier to ordinary live sends.
func (s *Service) goalWakeBeforeSend(ctx context.Context, device, method string, params any) error {
	if method != DeviceSessionSend && method != DeviceSessionSendOnce {
		return nil
	}
	p, ok := params.(map[string]any)
	if !ok {
		return nil
	}
	sid, _ := p["session_id"].(string)
	if sid == "" {
		return nil
	}
	machine := s.canonical(device)
	var row proto.Session
	var listed bool
	if s.devs != nil {
		row, listed = s.devs.Session(machine, sid)
	} else {
		row, listed = s.session(ctx, machine, sid)
	}
	if !listed || row.Agent != "codex" {
		return nil
	}
	if s.devs != nil {
		if summary, ok := s.devs.Summary(machine); !ok || !summary.GoalSync {
			return nil
		}
	}
	t, ok := s.openTodoOfAgent(machine, sid)
	if !ok {
		return nil
	}
	waiting, _ := taskGoalWait(t)
	goalPaused := row.Goal != nil && row.Goal.Status == proto.GoalPaused
	key := wakeKey(SessionRef{MachineID: machine, SessionID: sid})
	knownPark, knownErr := s.goalSync.wake.Known(ctx, s.wakeStore(), key)
	if knownErr != nil {
		return knownErr
	}
	// The cached snapshot/park book are only a fast pre-filter for whether a wake episode is
	// plausible. Once inside, ForceWake makes the node read the live goal: a lost pauseOwned marker
	// or a stale active snapshot can no longer make the barrier return unchanged (#33849).
	if !dispatchguard.WakeRequired(waiting, knownPark, goalPaused) {
		return nil
	}
	ref := SessionRef{MachineID: machine, SessionID: sid}
	generation, err := s.goalSync.wake.RetryGeneration(ctx, s.wakeStore(), key)
	if err != nil {
		return err
	}
	// ForceWake makes the node read thread/goal/get live and restore active unless the pause is
	// durably attributed to the owner; the cached snapshot only drives the guidance annotation.
	paramsSync := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(sid), Waiting: false,
		Generation: generation, WakeCheck: true, ForceWake: true}
	resumed, _, err := s.resumeCodexGoalForWake(ctx, t, ref, paramsSync)
	if err != nil {
		return err
	}
	// A live owner-manual pause (or an unsupported old node that could not confirm a restore) is
	// never force-resumed; append the guard line so the woken Agent does not read "goal paused" as
	// a stop order (#30468). The cached entry snapshot drives this annotation because the node's
	// read-back may already have moved the goal. Owner card answers are never annotated.
	if goalPaused && !resumed && !devicewire.IsOwnerAnswer(ctx) {
		if text, _ := p["text"].(string); text != "" {
			p["text"] = codexgoal.AppendPausedGoalWakeGuidance(text)
		}
	}
	return nil
}

// reconcileCodexGoalsForMachine runs after a node connects. Unlike ordinary updates it may ask once
// more for a failed generation, because the node may have restarted and its app-server route changed.
func (s *Service) reconcileCodexGoalsForMachine(ctx context.Context, machine string) {
	if s.devs == nil || !s.todosLoaded() {
		return
	}
	machine = s.canonical(machine)
	s.todos.mu.RLock()
	var tasks []Todo
	for _, t := range s.todos.todos {
		for _, a := range t.Agents {
			if s.canonical(a.MachineID) == machine && a.ReleasedAt == nil && a.DismissedAt == nil {
				tasks = append(tasks, copyTodoLocked(t))
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range tasks {
		s.syncCodexGoalsForTask(ctx, t, true)
	}
}
