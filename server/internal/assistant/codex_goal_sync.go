package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Codex goal parking follows the task's wait state, not the wording of its reports. This book keeps
// the last generation sent to each Agent. It is deliberately in memory: a manager restart does one
// reconciliation for connected machines, and the node's durable pause ownership prevents a resume
// of somebody else's pause.
type goalSyncBook struct {
	mu       sync.Mutex
	sessions map[SessionRef]goalSyncSent
	armed    map[string]bool
	// terminalMu serializes read-modify-write of the durable terminal-suppression settings doc.
	terminalMu sync.Mutex
	// terminalDoc is the process-local cache of that document. The settings key is written only by
	// this manager process, so the cache stays coherent; a restart starts empty and reloads the
	// durable document. This keeps the per-agent pre-send suppression check off the database.
	terminalDoc       codexGoalTerminalDoc
	terminalDocLoaded bool
}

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
			if t.DoneAt == nil {
				tasks = append(tasks, copyTodoLocked(t))
			}
		}
		s.todos.mu.RUnlock()
		for _, t := range tasks {
			s.syncCodexGoalsForTask(runCtx, t)
		}
	})
}

type goalSyncSent struct {
	generation string
	waiting    bool
	failed     bool
}

// taskGoalWait is the single definition used by both the legacy query and the push sync. A supervisor
// park and a structured runtime wait mean the same thing here.
func taskGoalWait(t Todo) (bool, string) {
	if t.DoneAt != nil {
		return false, ""
	}
	if p := t.Supervision.parking(); p != nil {
		return true, "park:" + p.At.UTC().Format(time.RFC3339Nano)
	}
	if t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil {
		// The generation names the wait itself, not the last runtime write: RuntimeAt is refreshed by
		// every report/projection, so tying the generation to it made one unchanged wait look like a
		// new generation and defeated the per-generation dedupe. The stable identity is the wait kind,
		// target and deadline; a genuinely new wait changes one of those fields and gets a new digest.
		identity := struct {
			On     assistantwire.WaitKind       `json:"on"`
			Target assistantwire.TaskWaitTarget `json:"target"`
			Until  time.Time                    `json:"until"`
		}{t.WaitState.WaitingOn, t.WaitState.Target, t.WaitState.Until}
		raw, _ := json.Marshal(identity)
		digest := sha256.Sum256(raw)
		return true, "wait:" + hex.EncodeToString(digest[:8])
	}
	return false, ""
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
		if !listed || row.Agent != "codex" || row.Goal == nil {
			continue
		}
		if generation == "" {
			generation = "clear"
		}
		ref := SessionRef{MachineID: machine, SessionID: a.SessionID}
		// A terminal failure (dead terminal/thread/goal) is suppressed durably until the session
		// incarnation changes or a sync succeeds; this beats the restart reconciliation retry.
		if rec, suppressed := s.codexGoalTerminalSuppressed(ctx, ref, row); suppressed {
			if rec.Incarnation == "" && codexGoalIncarnation(row) != "" {
				// The record predates incarnation capture: adopt it instead of blocking a reopened
				// session forever when the node now reports a start time.
				s.mutateCodexGoalTerminalDoc(ctx, func(doc codexGoalTerminalDoc) bool {
					key := codexGoalTerminalDocKey(ref)
					cur, ok := doc[key]
					if !ok || cur.Incarnation != "" {
						return false
					}
					cur.Incarnation = codexGoalIncarnation(row)
					doc[key] = cur
					return true
				})
			}
			continue
		}
		if !s.goalSyncShouldSend(ref, waiting, generation, reconcile) {
			continue
		}
		params := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(a.SessionID), Waiting: waiting, Generation: generation}
		callCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		var reply assistantwire.GoalSyncReply
		err := s.nodeCall(callCtx, machine, assistantwire.NodeGoalSync, params, &reply)
		cancel()
		if err != nil {
			reply = assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}
		}
		if err == nil && reply.Action != assistantwire.GoalSyncFailed {
			// A confirmed transition proves the session is usable again: lift terminal suppression.
			s.clearCodexGoalTerminalSuppression(ctx, ref)
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, waiting, reply, err, row)
	}
}

func (s *Service) goalSyncShouldSend(ref SessionRef, waiting bool, generation string, reconnect bool) bool {
	s.goalSync.mu.Lock()
	defer s.goalSync.mu.Unlock()
	last, ok := s.goalSync.sessions[ref]
	if last.failed && last.waiting == waiting && last.generation == generation {
		return false // a reconnect is not permission to retry the same unresolved task state
	}
	if reconnect || !ok {
		return true
	}
	if last.generation == generation && last.waiting == waiting {
		return false
	}
	s.goalSync.sessions[ref] = goalSyncSent{generation: generation, waiting: waiting}
	return true
}

func (s *Service) goalSyncResult(ctx context.Context, t Todo, ref SessionRef, generation string, waiting bool, reply assistantwire.GoalSyncReply, callErr error, row proto.Session) {
	failed := callErr != nil || reply.Action == assistantwire.GoalSyncFailed
	s.goalSync.mu.Lock()
	if s.goalSync.sessions == nil {
		s.goalSync.sessions = map[SessionRef]goalSyncSent{}
	}
	s.goalSync.sessions[ref] = goalSyncSent{generation: generation, waiting: waiting, failed: failed}
	s.goalSync.mu.Unlock()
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
	code := classifyCodexGoalFailureCode(reply, callErr)
	terminal := assistantwire.TerminalGoalSyncCode(code)
	alert := true
	if terminal {
		// Persist the terminal class so restarts and reconciliation do not re-run or re-report it.
		alert = s.rememberCodexGoalTerminalFailure(ctx, ref, code, clip(detail, 500), generation, codexGoalIncarnation(row))
	}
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
		if t.DoneAt != nil {
			continue
		}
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
