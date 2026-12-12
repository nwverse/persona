package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
// the last generation sent to each Agent. It is deliberately in memory: a manager restart does one
// reconciliation for connected machines, and the node's durable pause ownership prevents a resume
// of somebody else's pause.
type goalSyncBook struct {
	mu       sync.Mutex
	sessions map[SessionRef]goalSyncSent
	armed    map[string]bool
	wake     dispatchguard.WakeBook
	terminal codexgoal.Book // the durable suppression of terminal failures
	// fences hold wait episodes whose goal was just resumed for a hub wake. A pause sync for the
	// same base generation can still be in flight from a task write that raced the resume barrier;
	// without the fence it re-pauses the goal 1-3 s into the wake turn (#30468).
	fences map[SessionRef]goalWakeFence
}

// goalWakeFence matches late pause syncs to the wake episode that resumed the goal.
type goalWakeFence struct {
	base    string
	expires time.Time
}

// goalWakeFenceTTL bounds a fence when the wait-cleared sync that removes it is lost (manager
// restart drops the in-memory fence anyway). It covers the bounded wake recovery attempts.
var goalWakeFenceTTL = 10 * time.Minute

// wakeFenceBase reduces a resume generation to the bare wait generation the pause sync carries.
// It strips the "wake:" resume namespace and any ":retryN" recovery suffix, so a retried wake
// fences the same underlying wait episode.
func wakeFenceBase(generation string) string {
	generation = strings.TrimPrefix(generation, "wake:")
	if i := strings.LastIndex(generation, ":retry"); i >= 0 {
		suffix := generation[i+len(":retry"):]
		if suffix != "" && allDigits(suffix) {
			generation = generation[:i]
		}
	}
	return generation
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// armWakeFence records a confirmed resume for one wake generation.
func (b *goalSyncBook) armWakeFence(ref SessionRef, generation string, now time.Time) {
	base := wakeFenceBase(generation)
	if base == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fences == nil {
		b.fences = map[SessionRef]goalWakeFence{}
	}
	b.fences[ref] = goalWakeFence{base: base, expires: now.Add(goalWakeFenceTTL)}
}

// wakeFenced reports whether a pause generation belongs to a just-resumed wake episode. An expired
// fence is removed and no longer blocks the pause.
func (b *goalSyncBook) wakeFenced(ref SessionRef, generation string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	fence, ok := b.fences[ref]
	if !ok {
		return false
	}
	if now.After(fence.expires) {
		delete(b.fences, ref)
		return false
	}
	return fence.base == generation
}

// clearWakeFence drops the fence once the wake turn ends, so the task's current wait state can
// re-assert the pause. It reports whether a fence was present.
func (b *goalSyncBook) clearWakeFence(ref SessionRef) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.fences[ref]; !ok {
		return false
	}
	delete(b.fences, ref)
	return true
}

func wakeKey(ref SessionRef) codexwake.Key {
	return codexwake.Key{Machine: wireids.MachineID(ref.MachineID), Session: wireids.SessionID(ref.SessionID)}
}

func (s *Service) wakeStore() codexwake.Store {
	store, _ := s.store().(codexwake.Store)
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

type goalSyncSent struct {
	generation string
	waiting    bool
	failed     bool
}

var goalResumeRetryDelay = time.Minute

var errGoalResumeFailed = errors.New("the paused Codex goal could not be resumed")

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
		if !listed || row.Agent != "codex" || waiting && row.Goal == nil {
			continue
		}
		if generation == "" {
			generation = "clear"
		}
		ref := SessionRef{MachineID: machine, SessionID: a.SessionID}
		// A terminal failure (dead terminal/thread/goal) is suppressed durably until the session
		// incarnation changes or a sync succeeds; this beats the restart reconciliation retry.
		if s.goalSync.terminal.Suppressed(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID), codexgoal.Incarnation(row)) {
			continue
		}
		if !waiting {
			// The latest task snapshot has left the wait: the wake episode is over, so release its
			// fence promptly. A late snapshot that still shows waiting=true keeps the fence and is
			// matched by generation below; a genuinely new wait carries a new generation anyway.
			s.goalSync.clearWakeFence(ref)
		}
		if waiting && s.goalSync.wakeFenced(ref, generation, time.Now()) {
			// The goal was just confirmed resumed for the wake this same wait episode started. A
			// pause computed from a pre-clear task snapshot (the wait outcome and the runtime clear
			// are written a few seconds apart) must not land inside the wake work, including Codex's
			// immediate goal-driven follow-up turns, nor a same-process node reconnect
			// reconciliation (#30468). The fence keys the exact wait generation: the same identity
			// was already consumed by the wake, while a genuinely new wait gets a new generation
			// and is paused normally. A manager restart drops this in-memory fence, so the
			// reconnect reconciliation after a real restart still authoritatively re-applies the
			// wait state; the TTL bounds a lost clear.
			s.logf("task %s: Codex goal pause for %s suppressed by active wake fence generation %s (reconcile=%v)", t.ID, ref.SessionID, generation, reconcile)
			continue
		}
		if !s.goalSyncShouldSend(ref, waiting, generation, reconcile) {
			continue
		}
		params := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(a.SessionID), Waiting: waiting, Generation: generation, Reconcile: reconcile}
		if waiting {
			s.goalSync.wake.RememberPark(wakeKey(ref), generation)
		}
		if !waiting && !reconcile {
			generation, err := s.goalSync.wake.Generation(ctx, s.wakeStore(), wakeKey(ref))
			if err != nil {
				s.logf("task %s: wake state unavailable: %v", t.ID, err)
				continue
			}
			params.Generation = generation
			params.WakeCheck = true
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
				s.goalSyncSucceeded(ref, params.Generation)
				// Only a confirmed resume needs the same-episode pause fence. An unchanged reply
				// means the goal was already active or is a pause this guard does not own (for
				// example an owner manual pause); there is no restored-active race to fence.
				if reply.Action == assistantwire.GoalSyncResumed {
					resumed = true
					s.goalSync.armWakeFence(ref, params.Generation, time.Now())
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

// goalSyncSucceeded records the in-memory pause/wake comparison after a confirmed resume. The
// caller arms the wake fence only when the node actually changed paused -> active.
func (s *Service) goalSyncSucceeded(ref SessionRef, generation string) {
	s.goalSync.mu.Lock()
	defer s.goalSync.mu.Unlock()
	if s.goalSync.sessions == nil {
		s.goalSync.sessions = map[SessionRef]goalSyncSent{}
	}
	s.goalSync.sessions[ref] = goalSyncSent{generation: generation, waiting: false}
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
	if !dispatchguard.WakeRequired(waiting, knownPark, goalPaused) {
		return nil
	}
	ref := SessionRef{MachineID: machine, SessionID: sid}
	generation, err := s.goalSync.wake.RetryGeneration(ctx, s.wakeStore(), key)
	if err != nil {
		return err
	}
	paramsSync := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(sid), Waiting: false,
		Generation: generation, WakeCheck: true}
	resumed, err := s.resumeCodexGoalForWake(ctx, t, ref, paramsSync)
	if err != nil {
		return err
	}
	// The guard only resumes pauses it owns. A goal that was paused on entry and was not changed
	// to active by the barrier is therefore an owner manual pause (or an unsupported old node):
	// append the guard line so the woken Agent does not read "goal paused" as a stop order
	// (#30468). The entry snapshot is used rather than a cached re-read, which can lag the resume.
	// Owner card answers are the owner's own words and must never be annotated.
	if goalPaused && !resumed && !devicewire.IsOwnerAnswer(ctx) {
		if text, _ := p["text"].(string); text != "" {
			p["text"] = appendPausedGoalWakeGuidance(text)
		}
	}
	return nil
}

// pausedGoalWakeGuidance is the one-line guard appended to a wake that reaches a Codex goal still
// paused by the owner. It is idempotent so a retried/second send never duplicates it.
const pausedGoalWakeGuidance = "Note: the Codex thread goal is paused, but a paused goal does not pause the task or cancel this message: continue the assigned work from its current state unless the owner explicitly asked to stop."

func appendPausedGoalWakeGuidance(text string) string {
	if strings.Contains(text, pausedGoalWakeGuidance) {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n" + pausedGoalWakeGuidance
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
