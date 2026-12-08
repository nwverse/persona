package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

const staleTodoDetail = "No active Agent, structured wait, owner/review decision, reminder, prerequisite or queued start has recorded a next step."

var errStaleAcceptanceUnreadable = errors.New("stale todo: acceptance ledger is unreadable")

// sweepStaleTodos emits at most one supervisor review request per to-do and stagnation phase. It never dispatches an
// Agent, changes the to-do, closes it or schedules a follow-up. The durable supervision fingerprint deduplicates the
// same key across scans, restarts and manager replacement; this in-memory clock only bounds inventory work.
//
// Independent schedule_followup runs are deliberately not parsed or inferred: their linkage to a to-do is not durable
// and reliable enough. Consequently a to-do whose only future check is an independently scheduled follow-up may still
// be reported here. RemindAt, structured runtime waits, Park/review/owner decisions and after prerequisites are
// linked and do suppress it.
func (s *Service) sweepStaleTodos(ctx context.Context, now time.Time) {
	s.supervise.staleTodoMu.Lock()
	if !s.supervise.lastStaleSweep.IsZero() && now.After(s.supervise.lastStaleSweep) && now.Sub(s.supervise.lastStaleSweep) < staleTodoSweepEvery {
		s.supervise.staleTodoMu.Unlock()
		return
	}
	s.supervise.lastStaleSweep = now
	s.supervise.staleTodoMu.Unlock()

	tasks := s.staleOpenTodos()
	if len(tasks) == 0 {
		return
	}
	queued, err := s.staleQueuedTodoIDs(ctx)
	if err != nil {
		s.logf("stale todo: read queued starts: %v", err)
		return
	}
	ownerAsks := s.todoAsks(ctx)
	threshold := staleTodoAfterOf(s.settings(ctx))
	for _, t := range tasks {
		key, minutes, ok := staleTodoCandidate(t, now, threshold)
		if !ok || queued[t.ID] {
			continue
		}
		if _, waitingOwner := ownerAsks[t.ID]; waitingOwner {
			continue
		}
		if _, readable, _ := s.askCopyReadable(t.ID); !readable {
			s.logf("stale todo: acceptance ledger is unreadable; defer scan")
			return
		}
		cfg := s.settings(ctx)
		g := superviseSignal{
			Todo:    t.ID,
			Kind:    sigStaleTodo,
			Key:     key,
			Minutes: minutes,
			Detail:  staleTodoDetail,
			To:      s.todoReadySupervisor(ctx, cfg, t),
		}
		s.signal(g)
	}
}

// staleOpenTodos copies every open to-do, including Origin=="" personal notes that todosWhere("*") deliberately
// excludes. Explicit personal item_type and ask/concern rows are filtered by the pure predicate.
func (s *Service) staleOpenTodos() []Todo {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range s.todos.todos {
		if t.DoneAt == nil {
			out = append(out, copyTodoLocked(t))
		}
	}
	return out
}

// staleQueuedTodoIDs returns plan tasks with a live queue record. A queued start already has a concrete next attempt
// and its own orphan/capacity supervision, even when no Agent link exists yet.
func (s *Service) staleQueuedTodoIDs(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plans {
		if p == nil || p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.TodoID != "" && pt.Queue != nil {
				out[pt.TodoID] = true
			}
		}
	}
	return out, nil
}

// staleTodoSignalCurrent rechecks a queued signal before delivery. The exact key prevents an old stagnation phase
// from being delivered after a real edit/review/link, and the predicate drops the signal as soon as any known next
// step appears. Queue/acceptance read errors are transient: the caller retains the durable signal for a later retry
// rather than treating an unreadable store as proof that no next step exists.
func (s *Service) staleTodoSignalCurrent(ctx context.Context, g superviseSignal, now time.Time) (bool, error) {
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false, nil
	}
	key, _, ok := staleTodoCandidate(t, now, staleTodoAfterOf(s.settings(ctx)))
	if !ok || key != g.Key {
		return false, nil
	}
	if _, waitingOwner := s.todoAsks(ctx)[t.ID]; waitingOwner {
		return false, nil
	}
	if _, readable, _ := s.askCopyReadable(t.ID); !readable {
		return false, errStaleAcceptanceUnreadable
	}
	queued, err := s.staleQueuedTodoIDs(ctx)
	if err != nil {
		return false, err
	}
	return !queued[t.ID], nil
}

func (s *Service) staleTodoDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false, false
	}
	current, err := s.staleTodoSignalCurrent(ctx, g, time.Now())
	if err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	if !current {
		return prompts.SuperviseEntry{}, false, false
	}
	if g.Minutes <= 0 {
		// Queued/restored signals may predate the Minutes field. Recompute from the same stagnation baseline rather
		// than rendering a misleading "0 minutes"; live sweep signals already carry the elapsed value.
		g.Minutes = int(time.Since(staleTodoBaseline(t)).Minutes())
	}
	var doneWhen []string
	if t.Supervision != nil {
		doneWhen = t.Supervision.DoneWhen
	}
	e := prompts.SuperviseEntry{
		ID: t.ID, Title: t.Title, Kind: sigStaleTodo, Detail: strings.TrimSpace(g.Detail), Minutes: g.Minutes,
		DoneWhen: doneWhen, Link: todoLink(web, t.ID), Quiet: t.Quiet,
	}
	s.setEntryOrigin(ctx, t, web, &e)
	return e, true, false
}

// staleBriefWait renders the owner-facing 72h+ row. It is derived from the same deterministic predicate as the
// supervisor signal, so a current review, Agent, reminder, structured wait or someday marker removes it immediately.
func staleBriefWait(l i18n.Lang, t Todo, web string, now time.Time, loc *time.Location) prompts.BriefWait {
	w := prompts.BriefWait{TodoID: t.ID, Title: clip(oneLine(t.Title), 80), Kind: sigStaleTodo,
		WaitingOn: "supervisor", Since: staleTodoBaseline(t), Link: todoLink(web, t.ID),
		Reason: i18n.T(l, "assistant-briefing.wait_stale_no_next_step", nil)}
	w.Line = briefWaitLine(l, w, now, loc)
	return w
}
