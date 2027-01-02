package assistant

import (
	"context"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/proto"
)

// The To-dos view stays fresh (#10226; docs/assistant/todos.md "Live WebSocket pushes"). The view book in
// task/revision owns what the apps were told and the settle and clock timers; this file keeps the read-side
// orchestration: classifying a projection, reading the to-do store and its run sessions, and pushing. A client files
// each row by its view, and what files a row can change with no write to its to-do: one of its runs starts asking,
// stops or finishes, a turn is seen, or a window of the view ends (Just finished's 24 hours, the 48 hours to the
// Inactive mark). The manager then sends the settled {"type":"todos"} a write sends (todosPushSoon), so every client
// reads the list again. The manager names todo_view in every hello (bus.go), so this always runs.

// ViewActive reports whether Run's context is alive for the view timers.
func (s *Service) ViewActive() bool { return s.runCtx().Err() == nil }

// ViewRunning reports whether Run stored its context.
func (s *Service) ViewRunning() bool { return s.running.Load() != nil }

// ViewLoaded reports whether the to-do book has finished its first load.
func (s *Service) ViewLoaded() bool { return s.todosLoaded() }

// ViewSettle is the settle timer callback: a difference a list read found is told, and the to-dos with a run on the
// computers that changed are worked out again.
func (s *Service) ViewSettle() {
	differs := s.viewBook.SettleFired()
	if s.runCtx().Err() != nil {
		return
	}
	if differs {
		s.todosPushSoon()
	}
	s.viewBook.RunRecheck(s, &s.revision)
}

// ViewWake is the clock's check seq: the due to-dos are read with what they read and committed through the view
// operation; a failed read arms the next check.
func (s *Service) ViewWake(seq uint64) {
	if s.runCtx().Err() != nil {
		return
	}
	loaded := s.todosLoaded() // before the view lock: the to-dos' lock is never taken under it
	due, gen, writes, now, ok := s.viewBook.WakeDue(s, &s.revision, seq, loaded)
	if !ok {
		return
	}
	ids := s.book().AroundIDs(due) // the due ones too, so one that is gone is dropped
	if s.todoViewsCheck(gen, writes, ids, now) != nil {
		s.viewBook.Arm(s)
	}
}

// ViewRecheckBatch reads the to-dos for one detached batch of changed machines and works their views out.
func (s *Service) ViewRecheckBatch(machines map[string]bool, gen, writes uint64) {
	if ids := s.todosOnRuns(machines); len(ids) > 0 {
		_ = s.todoViewsCheck(gen, writes, ids, s.viewBook.Now())
	}
}

// ---- the runs ----

func (s *Service) markTodoRunsChanged(machine string, refreshTree bool) {
	if s.runCtx().Err() == nil {
		s.viewBook.MarkMachine(s, machine)
		if refreshTree {
			s.refreshDirectionTree(false)
		}
	}
}

// todoRunsChanged schedules a recheck for open to-dos with runs on machine after its list, cards, or seen turns change.
func (s *Service) todoRunsChanged(machine string, refreshTree bool) {
	if s.runCtx().Err() == nil && s.todoRunsOn(machine) {
		s.markTodoRunsChanged(machine, refreshTree)
	}
}

func (s *Service) todoRunEvents() todolist.RunEvents[todobook.Todo] {
	return todolist.NewRunEvents(&s.todoListResponses.runTracker, s.canonical, s.foldPlacement, s.book().WithActiveRunsRead,
		func(t *todobook.Todo) (*time.Time, string) { return t.SeenAt, t.PartOf },
		func(t *todobook.Todo) string {
			if t.DoneAt == nil && todobook.HasParkInteractionLink(t.Supervision) {
				return t.Supervision.Parked.Evidence.InteractionID
			}
			return ""
		},
		s.markTodoRunsChanged, s.directionTreeMachine, func() { s.refreshDirectionTree(false) })
}

func todoRunsChangedForSessions(s *Service, source, machine string, sessions []proto.Session, refreshTree bool) bool {
	return s.runCtx().Err() == nil && s.todoRunEvents().SessionsChanged(source, machine, sessions, refreshTree)
}

// todoRunsOn: an open to-do has an active run on machine (activeBySession, as the direction tree reads it).
func (s *Service) todoRunsOn(machine string) bool {
	return s.book().RunsOn(machine)
}

// todosOnRuns are the to-dos whose views a change of the runs on machines can change: the open ones with an active
// run there (activeBySession; a failed start's runs never ran, and it holds none), with what their views read
// (todobook.AroundIDs). The to-dos are let go before any session is read.
func (s *Service) todosOnRuns(machines map[string]bool) map[string]bool {
	return s.book().AffectedByMachines(machines)
}

// todoViewsCheck works out the views of ids (todoViewsOf) at now from to-dos read while gen pushes had gone out, and
// tells the apps when one reads differently. A to-do of ids that is gone has its next_change_at dropped.
func (s *Service) todoViewsCheck(gen, writes uint64, ids map[string]bool, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, err := s.todoViewsOf(ctx, ids, now)
	if err != nil {
		return err
	}
	if s.todoReads().ViewsSeen(s, gen, writes, p, ids) {
		s.todosPushSoon()
	}
	return nil
}

// todoViewsOf are the views of the to-dos ids at now as a list read works them out; ids hold every to-do their views
// read (todobook.AroundIDs). Only their rows and their runs' sessions are read. Legacy failed starts look up
// related-work keys in the book so they read as the whole list has them.
func (s *Service) todoViewsOf(ctx context.Context, ids map[string]bool, now time.Time) (readmodel.TodoProjection, error) {
	cfg, _ := s.settingsLastGood(ctx)
	reads := s.todoReads()
	list, err := reads.Collect(ctx, false, true, ids, cfg.Zone.Location())
	if err != nil {
		return readmodel.TodoProjection{}, err
	}
	superseded := s.todoSupersededFor(list, now)
	s.populateTodoEffectiveDirections(list, s.todoDirectionLabels(ctx, cfg)) // keep the shared task fingerprint equal to the Core list
	p := reads.Project(ctx, list, now, s.todoReadRequest(ctx, cfg), superseded, true, true)
	return p, p.Err
}
