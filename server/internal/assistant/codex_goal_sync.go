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

type goalSyncBook struct {
	mu         sync.Mutex
	sessions   codexgoal.DedupeBook
	armed      map[string]bool
	wake       dispatchguard.WakeBook
	terminal   codexgoal.Book
	wakeFences codexwake.FenceBook
}

func wakeKey(ref SessionRef) codexwake.Key {
	return codexwake.Key{Machine: wireids.MachineID(ref.MachineID), Session: wireids.SessionID(ref.SessionID)}
}

func (s *Service) wakeStore() codexwake.Store { st, _ := s.store().(codexwake.Store); return st }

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

func (s *Service) sessionWaitAggregate(cur Todo, machine, session string) (bool, string) {
	match := func(a TodoAgent) bool {
		return a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil
	}
	link := func(t Todo) codexgoal.Link { w, g := taskGoalWait(t); return codexgoal.NewLink(w, g) }
	links := []codexgoal.Link{link(cur)}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && t.ID != cur.ID && slices.ContainsFunc(t.Agents, match) {
			links = append(links, link(copyTodoLocked(t)))
		}
	}
	s.todos.mu.RUnlock()
	return codexgoal.AllWaiting(links), codexgoal.AggregateGeneration(links)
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
		allWaiting, sessionGen := s.sessionWaitAggregate(t, machine, a.SessionID)
		if waiting && allWaiting && row.Goal == nil {
			continue
		}
		if s.goalSync.terminal.Suppressed(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID), codexgoal.Incarnation(row)) {
			continue
		}
		if waiting && !allWaiting {
			s.logf("task %s: Codex goal pause for %s blocked by a linked active task (reconcile=%v)", t.ID, ref.SessionID, reconcile)
			continue
		}
		if !waiting && !allWaiting {
			if _, err := s.goalSync.wakeFences.Clear(ctx, codexwake.AsFenceStore(s.store()), key); err != nil {
				s.logf("task %s: wake fence clear failed for %s: %v", t.ID, ref.SessionID, err)
			}
		}
		if waiting {
			if generation = sessionGen; generation == "" {
				generation = "clear"
			}
		} else if generation == "" {
			generation = "clear"
		}
		if waiting {
			fenced, ferr := s.goalSync.wakeFences.Fenced(ctx, codexwake.AsFenceStore(s.store()), key, generation, time.Now())
			if ferr != nil {
				s.logf("task %s: wake fence read unavailable for %s: %v", t.ID, ref.SessionID, ferr)
			} else if fenced {
				s.logf("task %s: Codex goal pause for %s suppressed by fence %s (reconcile=%v)", t.ID, ref.SessionID, generation, reconcile)
				continue
			}
		}
		if !s.goalSync.sessions.ShouldSend(ref, waiting, generation, reconcile) {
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
			params.ForceWake = true // live goal/get authority, not a stale snapshot (#33849)
			if _, err := s.resumeCodexGoalForWake(ctx, t, ref, params); err != nil {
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
func (s *Service) resumeCodexGoalForWake(ctx context.Context, t Todo, ref SessionRef, params assistantwire.GoalSyncParams) (resumed bool, err error) {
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
				s.goalSync.sessions.MarkSucceeded(ref, params.Generation)
				if reply.Action == assistantwire.GoalSyncResumed { // confirmed resume arms durable fence
					resumed = true
					if armErr := s.goalSync.wakeFences.Arm(callCtx, codexwake.AsFenceStore(s.store()), wakeKey(ref), params.Generation, time.Now()); armErr != nil {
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
	return resumed, err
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
	knownPark, err := s.goalSync.wake.Known(ctx, s.wakeStore(), key)
	if err != nil {
		return err
	}
	if !dispatchguard.WakeRequired(waiting, knownPark, goalPaused) {
		return nil
	}
	ref := SessionRef{MachineID: machine, SessionID: sid}
	generation, err := s.goalSync.wake.RetryGeneration(ctx, s.wakeStore(), key)
	if err != nil {
		return err
	}
	paramsSync := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(sid), Waiting: false,
		Generation: generation, WakeCheck: true, ForceWake: true}
	resumed, err := s.resumeCodexGoalForWake(ctx, t, ref, paramsSync)
	if err != nil {
		return err
	}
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
