package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projecttodo"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistant/todopush"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The todos (docs/assistant/todos.md): something to do, handed to one or more agents; a task the assistant hands out is a todo
// whose origin is the conversation (tasks.go). They are the assistant's: it keeps them (the hub's Postgres tables
// todos, todo_spaces, todo_agents, todo_decisions, as they were) and answers the apps' /api/v1/todos… routes, which the
// hub relays. The hub shows what the assistant reports of them (TodoReport, in the snapshot: the todo each agent works
// for, the quiet agents). What follows from the machines' session lists — agents joining the todo of their workspace or
// of the agent that spawned them, the herdr marks, the agents' titles — is todo_sessions.go's, on sessions.changed.

// The to-do row and its supervision ledger live in task/book.

// todoStore is what the todos keep in the database (internal/db). A Store without it (the unit tests' memStore) keeps
// them in memory only, as with no store at all.
type todoStore interface {
	ListTodos(ctx context.Context) ([]db.TodoRow, error)
	ListAllTodoSpaces(ctx context.Context) ([]db.TodoSpaceRow, error)
	ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error)
	CreateTodo(ctx context.Context, t db.TodoRow) error
	UpdateTodo(ctx context.Context, id string, title *string, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error)
	EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error)
	SeeTodo(ctx context.Context, id string, at *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(ctx context.Context, id string, doneAt time.Time, reopenedAt *time.Time, at time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(ctx context.Context, id string, at time.Time) (*db.TodoRow, error)
	SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(ctx context.Context, id string, remindAt, now time.Time) (bool, error)
	RetitleTodo(ctx context.Context, id, from, to string, at time.Time) (*db.TodoRow, bool, error)
	FailTodo(ctx context.Context, id, startError string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(ctx context.Context, id, reason string, at, workSince time.Time, guard func() error, runs ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(ctx context.Context, id string, at time.Time, failureAt ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(ctx context.Context, id string) error
	LinkTodoSpace(ctx context.Context, todoID, machineID, space string, linkedAt time.Time, keep db.KeptLinks) (string, error)
	UnlinkTodoSpace(ctx context.Context, todoID, machineID, space string, keep db.KeptLinks) error
	RenameTodoSpace(ctx context.Context, machineID, oldSpace, newSpace string, keep db.KeptLinks) (bool, error)
	LinkTodoAgentWithSource(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(ctx context.Context, todoID, machineID, sessionID string) error
	UpdateTodoAgentSnapshot(ctx context.Context, machineID, sessionID, title, startError string) error
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
	InsertTodoDecision(ctx context.Context, r db.TodoDecisionRow) (bool, error)
	CommitTodoAnswer(ctx context.Context, id string, decisions []db.TodoDecisionRow, settings map[string]any, at time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(ctx context.Context, todoID, id, supersedesID string, at time.Time) (*db.TodoDecisionRow, time.Time, error)
	ReportConcern(ctx context.Context, r db.TodoDecisionRow, reason string) (*db.TodoRow, bool, error)
	ListTodoThreads(ctx context.Context) (map[string]db.TodoThread, error)
	SetTodoThread(ctx context.Context, todoID string, th db.TodoThread, at time.Time) error
	ClearTodoThread(ctx context.Context, todoID string, at time.Time) (bool, error)
	SetTodoExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, at time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(ctx context.Context, id string, run db.TodoExternalRunReview, at time.Time, wake *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	GetTodo(ctx context.Context, id string) (*db.TodoRow, error)
	ClearTodoExternalRun(ctx context.Context, id string, at time.Time) (*db.TodoRow, error)
	ListTodoSources(ctx context.Context) (map[string]db.TodoSource, error)
	SetTodoSource(ctx context.Context, todoID string, src db.TodoSource) error
	StopTodoSourceReport(ctx context.Context, todoID string, at time.Time) (bool, error)
	PlanTodoSourceReport(ctx context.Context, todoID, text string, due time.Time, fullReply bool, doneAt *time.Time) (bool, error)
	ClaimTodoSourceReport(ctx context.Context, todoID string, now time.Time, maxAttempts int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(ctx context.Context, todoID string) error
	ClearTodoSourcePlan(ctx context.Context, todoID string) (bool, error)
}

// The database keeps them: a Store that is it but lacked one of these would keep them in memory only.
var _ todoStore = (*db.DB)(nil)

// todoDB is the store the todos are in; nil: they live in memory only.
func (s *Service) todoDB() todoStore {
	st, _ := s.store().(todoStore)
	return st
}

// ensureTodosLoaded reads the todos from the store the first time; an error says why they can't be read.
func (s *Service) ensureTodosLoaded(ctx context.Context) error {
	loaded, err := s.loadTodoInventory(ctx)
	if loaded {
		s.backfillPlanSupervisors(ctx)
		s.backfillPromotedDirectionTodos(ctx)
		s.restoreSupervisePending(ctx)
		s.migrateOwnerWaits(ctx) // waits earlier versions pushed straight to the owner go to the supervisor
		// The links as read are the ones the marks go by from now on: one that goes away later syncs its machine
		// again (syncLinkedTodoTokens), even before any of the links changed.
		s.syncLinkedTodoTokens()
		s.sweepSourceReports()
	}
	return err
}

// todosReadable is ensureTodosLoaded for a route: false once it answered that the to-dos cannot be read.
func (s *Service) todosReadable(ctx context.Context, w http.ResponseWriter) bool {
	err := s.ensureTodosLoaded(ctx)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
	}
	return err == nil
}

// loadTodoInventory reads durable state without publishing session lists.
func (s *Service) loadTodoInventory(ctx context.Context) (bool, error) {
	deps := todobook.NewInventoryDeps(s.inventoryReader(), todobook.WithInventoryDepsAttachObservations(s.attachObservations), todobook.WithInventoryDepsStages(s.stages().All), todobook.WithInventoryDepsLoadBriefs(func(ctx context.Context) error { return s.tbriefs.Load(ctx, s) }), todobook.WithInventoryDepsMarksBaseline(s.tevents.MarksBaseline), todobook.WithInventoryDepsReturnStages(s.stages().Return), todobook.WithInventoryDepsBriefs(&s.tbriefs))

	ok, err := s.book().LoadInventory(ctx, deps)
	if ok {
		s.reconcileDeploymentPolicy(ctx)
		s.tevents.ArmRecoveredChanged()
		s.rearmRolePipelineTimeouts(ctx)
		go projecttodo.Recover(context.WithoutCancel(ctx), s.book(), projectTodoHost{s}) // after the load, never under the book's lock
	}
	return ok, err
}

func (s *Service) inventory(ctx context.Context, st todoStore) (map[string]*todobook.Todo, map[[2]string]string, map[string]string, error) {
	return records.Inventory(ctx, st, todoFromRow,
		func(t *todobook.Todo, r db.TodoSpaceRow) {
			t.Spaces = append(t.Spaces, todobook.TodoSpace{MachineID: r.MachineID, Space: r.Space, LinkedAt: r.LinkedAt})
		},
		func(t *todobook.Todo, r db.TodoAgentRow) {
			t.Agents = append(t.Agents, todobook.TodoAgent{MachineID: r.MachineID, SessionID: r.SessionID, LinkedAt: r.LinkedAt, ReleasedAt: r.ReleasedAt, Title: r.Title, Cwd: r.Cwd, Agent: r.Agent, StartError: r.StartError, Source: r.Source, Via: r.Via, DismissedAt: r.DismissedAt})
		},
		func(t *todobook.Todo, r db.TodoSupervisionRow) bool {
			t.Supervision = todobook.DecodeSupervision(r)
			if t.Supervision == nil {
				return false
			}
			t.ResetReopenedUserCheck(time.Time{})
			return true
		}, func(t *todobook.Todo, th *db.TodoThread, src *db.TodoSource) { t.Thread, t.Source = th, src })
}

func (s *Service) attachObservations(ctx context.Context, rows map[string]*todobook.Todo) error {
	return records.AttachObservations(ctx, rows, func(t *todobook.Todo) bool { return len(t.RegisteredDeliverables()) > 0 }, s.criterionObservationRows, func(t *todobook.Todo, r []assistantwire.CriterionArtifact) { t.CriterionObservations = r })
}

func (s *Service) historyRows(ctx context.Context, ids []string, transient bool) (map[string]*todobook.Todo, error) {
	return s.book().HistoryRows(ctx, ids, transient, todobook.NewInventoryDeps(s.inventoryReader(), todobook.WithInventoryDepsAttachObservations(s.attachObservations)))
}

// inventoryReader lets the book read the stored rows through the root's store and row conversion.
func (s *Service) inventoryReader() func(*todobook.InventoryDeps) {
	return todobook.WithInventoryDepsInventory(func(ctx context.Context, st any) (map[string]*todobook.Todo, map[[2]string]string, map[string]string, error) {
		return s.inventory(ctx, st.(todoStore))
	})
}

func (s *Service) sweepTodoHistory(ctx context.Context, now time.Time) error {
	_, err := s.book().SweepHistory(ctx, now, todobook.NewHistorySweepDeps(todobook.WithHistorySweepDepsBriefs(&s.tbriefs), todobook.WithHistorySweepDepsStages(s.stages())))
	return err
}

// openTodoProjects are the project slugs the unfinished todos are filed under, read first when nothing read them
// yet; an error says why they can't be read. The knowledge base asks for them through its Host
// (knowledge_wire.go) to keep a project alive while a to-do is still in it.
func (s *Service) openTodoProjects(ctx context.Context) ([]string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	return s.book().OpenProjects(), nil
}

// todosLoaded: the todos were read (the session-list work waits for that rather than reading them on every list).
func (s *Service) todosLoaded() bool {
	return s.book().Loaded()
}

// todosChanged tells the apps to read the todos again ({"type":"todos"}), once the rest of the write is in
// (todosPushSoon).
func (s *Service) todosChanged(ctx context.Context) {
	s.book().BumpGen()
	s.syncCodexGoalsSoon(ctx)
	if s.originWorkChanged() {
		// New unlinked todos, supervision waits and start failures change TodoReport.Origins; publish them so the
		// hub refreshes the origin conversation even when no agent link changed.
		s.publish(context.WithoutCancel(ctx))
	}
	s.tasks.overlaps.TodoChanged()
	s.todoRevisionChanged() // seen/restored/Someday come through here too, without moving updated_at
	s.tevents.ChangedSoon()
	s.fleet.told.Changed(toldHost{s})
	s.remindSoon()        // a reminder set, moved or done (todo_plan.go)
	s.boardChanged()      // a to-do closed, reopened or gone leaves "Please verify"
	s.interruptsSoon()    // an interrupted receipt of it may read cancelled, rerouted or done now (interruptions.go)
	s.directionTreeSoon() // its direction's tasks and counts (direction_tree.go)
}

// todosChangedImmediate is todosChanged for a created/deleted to-do: its frame skips the settle and precedes plan/feed.
func (s *Service) todosChangedImmediate(ctx context.Context) {
	s.todosChanged(ctx)
	s.todosPushNow()
}

// todosSettle is how long a {"type":"todos"} waits for the rest of its write. One step of a task writes its to-do from
// several places a few milliseconds apart (the to-do, its report, its check, its supervision, its leader), and every
// event makes every app read the whole list again (#5995): they go out as one.
const todosSettle = 100 * time.Millisecond

// todosPush is the {"type":"todos"} scheduler; its timing and generation live in todopush.
type todosPush = todopush.Scheduler

func (s *Service) todosPushSoon() { s.tpush.Schedule(todosSettle, false, s.sendTodos) }

// todosPushNow sends without the settle delay, taking over a delayed notification already armed.
func (s *Service) todosPushNow() { s.tpush.Schedule(0, true, s.sendTodos) }

func (s *Service) sendTodos() {
	s.viewBook.Pushed(s) // every app reads the list again from here (todo_view_push.go)
	s.todosCountSoon()   // and the counts view's to-dos follow, read by the manager if no app does (counts_view.go)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.broadcastEvent(ctx, assistantwire.ChangedEvent{Type: assistantwire.TodosChanged})
}

// linksChanged: which todo an agent works for changed (or a todo's title, or whether it is done): the hub is told
// (the snapshot's TodoReport: it pushes the session lists that look different now) and the herdr marks follow.
func (s *Service) linksChanged(ctx context.Context) {
	s.mcpChanges.Notify()
	s.taskPlanApproval()
	s.publish(context.WithoutCancel(ctx))
	s.syncLinkedTodoTokens()
}

// quietTask: a task opened now from conversation origin is quiet (#1731): it comes from the main conversation while
// the user wants those told only there (its own settings: the main conversation, main_tasks_quiet), or from a
// reporting conversation (#3192, reporters.go). The one place this is decided.
func (s *Service) quietTask(ctx context.Context, origin string) bool {
	if origin == "" {
		return false
	}
	if _, ok := s.reporterOf(ctx, origin); ok {
		return true
	}
	return s.settings(ctx).Main == origin && s.mainTasksQuiet(ctx)
}

// removeTodo deletes todo id from the store and from memory (its agents' and spaces' links with it) and tells the
// apps; db.ErrTodoNotFound when it is not there. The DELETE route and the code that must take back a todo it just
// made (a topic that turned out to be taken, the lark module's thread_open.go) both go through it.
func (s *Service) removeTodo(ctx context.Context, id string) error {
	return s.removeTodoIn(ctx, nil, id, nil, true)
}

func (s *Service) removeTodoRollback(ctx context.Context, id string) error {
	return s.removeTodoIn(ctx, nil, id, nil, false)
}

// removeTodoIn deletes through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) removeTodoIn(ctx context.Context, personal db.PersonalTodoStore, id string, check func(todobook.Todo) error, recordReplenishDelete bool) error {
	if err := s.book().Warm(ctx, id); err != nil {
		return err
	}
	var staleChecked []todobook.TodoAgent
	var staleGone bool
	if pre, ok := s.book().Now(id); ok {
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
	}
	goneSnap, parents, err := s.book().Remove(ctx, todobook.NewRemoveRequest(todobook.WithRemoveRequestID(id), todobook.WithRemoveRequestPersonal(personal), todobook.WithRemoveRequestCheck(check), todobook.WithRemoveRequestCurrent(s.book().Now), todobook.WithRemoveRequestHasFindings(func(t todobook.Todo) bool { return len(s.investigationReceivedFindings(t.ID)) > 0 }), todobook.WithRemoveRequestCanRemove(func(ctx context.Context, current todobook.Todo) error {
		err := s.receivedFindingsTransitionError(ctx, current, nil, current.Cancelled())
		if err == nil {
			err = s.investigationParentDeleteError(ctx, current)
		}
		if err == nil && current.Supervision != nil && current.Supervision.Investigation != nil &&
			(current.Supervision.Investigation.Version != 0 || current.Supervision.Investigation.Stale) {
			err = s.investigationTransitionErrorWithProbe(ctx, current, current.Supervision, nil, staleChecked, staleGone)
		}
		return err
	}), todobook.WithRemoveRequestAbandonments(deletedAbandonmentHost{s}, s.supervisionDB(), s.todoDB() != nil), todobook.WithRemoveRequestDeletePipeline(func(ctx context.Context, todoID string) error {
		s.deleteRolePipeline(ctx, todoID)
		return nil
	})),
	)
	for _, p := range parents {
		s.ledgerCommitEffects(ctx, p.TodoID(), p.Result())
	}
	if err != nil {
		return err
	}
	afterDeletedTodo(ctx, s, goneSnap, id, recordReplenishDelete)
	return nil
}

func afterDeletedTodo(ctx context.Context, s *Service, goneSnap *todobook.Todo, id string, recordReplenishDelete bool) {
	if goneSnap != nil {
		s.tevents.GonePersist(goneSnap)
		s.forgetLocalTodoCategory(id)
		if recordReplenishDelete {
			s.recordAutopullReplenishTodoDeleted(ctx, *goneSnap, s.autopullNow())
		}
	}
	s.autonomyEngine().RetireTodo(s.store(), id)
	s.dismissAgentSendReplyWaitsForTodo("", id, time.Now())
	s.linksChanged(ctx)
	s.todosChangedImmediate(ctx)
}

// createTodo makes a todo (origin and planID set when a plan from an assistant conversation opens it as a task) and
// tells the apps.
func (s *Service) createTodo(ctx context.Context, title, notes, origin, planID string) (todobook.Todo, error) {
	return s.newTodo(ctx, title, notes, origin, planID, s.quietTask(ctx, origin))
}

// createTaskTodo is createTodo for a plan's task, in the knowledge-base project the task names (a slug; "" for none).
func (s *Service) createTaskTodo(ctx context.Context, title, notes, origin, planID, project string) (todobook.Todo, error) {
	return s.createTaskTodoAs(ctx, "todo_"+randomHex(8), title, notes, origin, planID, project, "", "", "")
}

func (s *Service) createTaskTodoAs(ctx context.Context, id, title, notes, origin, planID, project, inboxItem, audience, directionID string) (todobook.Todo, error) {
	return s.insertTodo(ctx, s.newTaskTodoRow(ctx, id, title, notes, origin, planID, project, inboxItem, audience, directionID))
}

func (s *Service) newTaskTodoRow(ctx context.Context, id, title, notes, origin, planID, project, inboxItem, audience, directionID string) db.TodoRow {
	now := time.Now().UTC()
	return db.TodoRow{ID: id, Title: title, Notes: notes, CreatedAt: now, UpdatedAt: now,
		Origin: origin, PlanID: planID, Quiet: s.quietTask(ctx, origin), Project: project, InboxItem: inboxItem, Audience: audience, DirectionID: strings.TrimSpace(directionID), ItemType: tododir.CreatedItemType("", origin, planID)}
}

// newTodo is createTodo, quiet or not as given (a launcher repair's has no conversation and is quiet,
// launcher_repair.go).
func (s *Service) newTodo(ctx context.Context, title, notes, origin, planID string, quiet bool) (todobook.Todo, error) {
	return s.newTodoAs(ctx, "todo_"+randomHex(8), title, notes, origin, planID, quiet)
}

// newTodoAs is newTodo with the id given (a question's to-do has its card's, ask_todo.go).
func (s *Service) newTodoAs(ctx context.Context, id, title, notes, origin, planID string, quiet bool) (todobook.Todo, error) {
	now := time.Now().UTC()
	return s.insertTodo(ctx, db.TodoRow{ID: id, Title: title, Notes: notes, CreatedAt: now, UpdatedAt: now, Origin: origin, PlanID: planID,
		Quiet: quiet, ItemType: tododir.CreatedItemType("", origin, planID)})
}

func (s *Service) insertTodo(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (todobook.Todo, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, err
	}
	row = lifecycle.CreationDefaults(ctx, s.store(), row, row.LifecycleProtected)
	if row.PartOf != "" || len(row.After) > 0 {
		if row.Responsible != nil && row.Responsible.Kind == db.ResponsibleSession && row.Responsible.SessionID != "" {
			if err := s.waitIdleCloseFence(ctx, row.Responsible.MachineID, row.Responsible.SessionID); err != nil {
				return todobook.Todo{}, err
			}
		}
	}
	out, err := s.insertPiece(ctx, row, bindings...)
	if err != nil {
		return todobook.Todo{}, err
	}
	s.categoryAfterTodoWrite(ctx, out.ID)
	s.todosChangedImmediate(ctx)
	return out, nil
}

// insertPiece is putNewTodo for a piece of a request: its links checked again and the row stored with the book write
// boundary held, as editTodo writes them (todo_pieces.go).
func (s *Service) insertPiece(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (todobook.Todo, error) {
	if f := s.pieceWriteHook; f != nil {
		f(row.ID)
	}
	out, err := s.book().Create(ctx, todobook.NewCreateRequest(todobook.WithCreateRequestRow(row), todobook.WithCreateRequestBindings(bindings), todobook.WithCreateRequestFence(s.idleCloseFenceForSessions), todobook.WithCreateRequestPrepareRow(func(ctx context.Context, row *db.TodoRow) { s.setCreatedDirection(ctx, row) }), todobook.WithCreateRequestRecheckLinks(func(ctx context.Context, id string, edit db.TodoEdit) (db.TodoEdit, error) {
		return s.recheckPieces(id, edit)
	})),
	)
	if err != nil {
		return todobook.Todo{}, err
	}
	return formatOwnedTodo(out), nil
}

// putNewTodo is the root entry used by the personal-todo path while its write boundary is held.
func (s *Service) putNewTodo(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (todobook.Todo, error) {
	out, err := s.book().Create(ctx, todobook.NewCreateRequest(todobook.WithCreateRequestRow(row), todobook.WithCreateRequestBindings(bindings), todobook.WithCreateRequestFence(s.idleCloseFenceForSessions), todobook.WithCreateRequestPrepareRow(func(ctx context.Context, row *db.TodoRow) { s.setCreatedDirection(ctx, row) })))
	if err != nil {
		return todobook.Todo{}, err
	}
	return formatOwnedTodo(out), nil
}

func todoFromRow(tr db.TodoRow) *todobook.Todo {
	images, imageData := todoImageMetadata(tr.ID, tr.Images)
	t := &todobook.Todo{
		Terminal:    tr.Terminal,
		ID:          tr.ID,
		Title:       tr.Title,
		Notes:       tr.Notes,
		DoneAt:      tr.DoneAt,
		CreatedAt:   tr.CreatedAt,
		UpdatedAt:   tr.UpdatedAt,
		Origin:      tr.Origin,
		PlanID:      tr.PlanID,
		StartError:  tr.StartError,
		DoneBy:      tr.DoneBy,
		DoneReason:  tr.DoneReason,
		ReopenedAt:  tr.ReopenedAt,
		Spaces:      make([]todobook.TodoSpace, 0),
		Agents:      make([]todobook.TodoAgent, 0),
		Images:      images,
		ImageData:   imageData,
		ExternalRun: cloneExternalRun(tr.ExternalRun),
	}
	t.SetPlan(tr)
	return t
}

// formatTodo is a todo as the apps get it: no dismissed agents, the active ones first (newest link first), then those
// that worked for it (latest released first).
func formatTodo(t todobook.Todo) todobook.Todo {
	return formatTodoWithSupervision(t, t.Supervision.View())
}
func formatOwnedTodo(t todobook.Todo) todobook.Todo {
	return formatTodoWithSupervision(t, t.Supervision)
}

func formatTodoWithSupervision(t todobook.Todo, supervision *todobook.Supervision) todobook.Todo {
	out := t
	out.Delivery = currentDelivery(t)
	out.Stage = t.DisplayStage(out.Delivery)
	out.StageDone = todobook.StageDone(out) // before the wire's done_by hides a cancellation
	if out.Source != nil && out.Source.ReportFullReply {
		source := *out.Source
		source.ReportText = "" // the delivery payload is not part of the to-do list
		out.Source = &source
	}
	// Existing clients use review for cancellation labels and reasons. Keep that wire value; Cancelled covers both the
	// stored marker and legacy review rows whose supervision verdict records the cancellation (#5732).
	if out.Cancelled() {
		// Cancellation is stored as a closed row. Derive its independent outcome at the API boundary so every client,
		// including one without a supervision ledger, can keep it out of Completed (#5732).
		out.DirectCancel = projection.DirectCancelOverride(out.DoneBy, out.DoneReason)
		if out.CancelledAt == nil {
			out.CancelledAt = out.DoneAt
		}
		if out.CancelledReason == "" {
			out.CancelledReason = out.DoneReason
			if !out.DirectCancel && out.Supervision != nil {
				for i := len(out.Supervision.Reviews) - 1; i >= 0; i-- {
					if r := out.Supervision.Reviews[i]; r.Verdict == todobook.ReviewCancelled && r.Note != "" && projection.ReviewCancelApplies(r.At, out.ReopenedAt) {
						out.CancelledReason = r.Note
						break
					}
				}
			}
		}
		out.DoneBy, out.StartError = db.DoneByReview, "" // a cancelled failed start reads as #5322 leaves one (#24264)
	}
	if out.Spaces == nil {
		out.Spaces = []todobook.TodoSpace{}
	}
	// Dismissed rows are not returned by the API (#762)
	out.Agents, out.HasDismissedAgents = todolist.OrderAgentsWithDismissed(t.Agents, func(a todobook.TodoAgent) bool { return a.DismissedAt != nil },
		func(a todobook.TodoAgent) time.Time { return a.LinkedAt }, func(a todobook.TodoAgent) *time.Time { return a.ReleasedAt })
	out.Supervision = supervision
	if out.Supervision != nil && out.Supervision.State == todobook.ReviewNeedsUser && triageReviewState(out) != todobook.ReviewNeedsUser {
		out.Supervision.State = "" // its old review stays in history; only a fresh review may ask the owner again
	}
	projectCriterionReviews(&out)
	return out
}

// ---- reading them ----

// todoView is todo id as the apps get it.
func (s *Service) todoView(ctx context.Context, id string) (json.RawMessage, error) {
	t, ok, err := s.todo(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return json.Marshal(s.withBrief(formatOwnedTodo(*t.Told(ctx, s.taskRunLinks))))
}

func (s *Service) taskOf(ctx context.Context, mid, sid string) (todobook.Todo, bool) {
	if s.ensureTodosLoaded(ctx) != nil {
		return todobook.Todo{}, false
	}
	return s.loadedTaskOf(mid, sid)
}

func (s *Service) loadedTaskOf(mid, sid string) (todobook.Todo, bool) {
	return s.book().LoadedTaskOf(mid, sid)
}

// completedTodo reports whether mid/sid still belongs to a completed todo and no open one, or to an open task whose
// timeout holds automatic follow-ups. Unlike closedTaskOf, manual todos and user completions count too: a new turn
// alone does not authorize automatic follow-ups.
func (s *Service) completedTodo(ctx context.Context, mid, sid string) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	return s.book().CompletedSession(mid, sid), nil
}

// closedTaskOf is the task the hub closed (judged done, or accepted by its supervisor) the agent mid/sid still belongs
// to: linked, neither released nor dismissed, and working for no open todo since; the one closed last when there are
// several (#5892). Cancelled tasks and ones the user closed stay theirs to reopen, even when an agent starts work.
func (s *Service) closedTaskOf(ctx context.Context, mid, sid string) (todobook.Todo, bool) {
	if s.ensureTodosLoaded(ctx) != nil {
		return todobook.Todo{}, false
	}
	return s.book().ClosedSessionTask(mid, sid)
}

// ---- HTTP ----

var errTodosUnavailable = errors.New("todos service unavailable")

func ownerReadCloseCtx(ctx context.Context, r *http.Request) context.Context {
	return lifecycleapi.OwnerReadCloseCtx(ctx, r)
}

func (s *Service) todoRoutes() {
	s.parkWatchRoutes()
	s.criterionEvidenceRefreshRoutes()
	s.todoCategoryRoutes()
	s.todoImageRoutes()
	s.handleTodoAndTask("GET /api/v1/todos/{id}/reports/{report}", assistantwire.RouteTaskReport, cardreport.Handler(func() cardreport.Store {
		st, _ := s.store().(cardreport.Store)
		return st
	}))
	s.todoRepositoryRoutes()
	s.workspaceNamingRoutes()
	s.taskWorkspaceRoutes()
	s.taskReviewDismissalRoutes()
	s.taskDecisionLaterRoutes()
	s.todoDecisionRoutes()
	s.outsideDecisionRoutes()
	s.handleTodoAndTask(assistantwire.RouteSourceTodo, assistantwire.RouteTaskFromSource, lifecycle.SourceTodoHandler(func() lifecycle.SettingsReader { return s.store() }, s.publishSourceTodo))
	s.todoThreadRoutes()
	s.todoSeenRoutes()
	s.todoMarkRoutes()
	s.todoReorganizeRoute()
	s.todoDecisionsBatchRoute()
	s.todoAcceptVerificationsRoute()
	s.todoBlockersRoutes()
	projecttodo.Routes(projectTodoHost{s}, s.book(), s.handle)      // the integration's routes (assistant/todo/projecttodo)
	projecttodo.AdminRoutes(projectTodoHost{s}, s.book(), s.handle) // the owner's admin commands
	s.todoMergeTrainRoutes()
	s.todoImportRoutes()
	s.todoViewRoutes()
	s.todoHandoffRoutes()
	s.todoAskRoutes()
	s.todoTimelineRoutes()
	s.todoCausalTraceRoutes()
	s.todoExternalRunRoute()
	s.taskResultRoutes()
	// GET /api/v1/todos: list all todos (newest created_at first), agents sorted (active first, then released); a todo
	// waiting for the owner carries its ask (todo_ask.go), an open one nobody works on why (tasks_orphan.go); each its
	// view, and the list its counts (todo_view_routes.go); to an extension's token without the to-dos it is not shown,
	// marked partial when one it cannot be told about yet is left out, 503 when the store cannot tell (todo_scope.go).
	// Without parameters the answer is complete. ?closed_limit= bounds the closed rows for clients that opt in
	// (todo_pagination.go). With ?limit or ?cursor it answers one page of the whole list and how to read the next.
	s.handle("GET /api/v1/todos", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		limit, after, paged, err := todolist.ListPageQuery(query)
		if err != nil {
			code := "invalid_todo_limit"
			if errors.Is(err, errTodoPageCursor) {
				code = "invalid_todo_cursor"
			}
			apierr.WriteCode(w, http.StatusBadRequest, code, err)
			return
		}
		closedLimit, boundedClosed := 0, false
		if !paged {
			closedLimit, boundedClosed, err = todolist.ClosedLimitQuery(query)
			if err != nil {
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_todo_closed_limit", err)
				return
			}
		}
		hot, err := todolist.ParseQuery(query.Get("closed_window"), paged || boundedClosed)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_closed_window", err)
			return
		}
		filterConvID := strings.TrimSpace(query.Get("conversation_id"))
		filterRelatedConvID := strings.TrimSpace(query.Get("related_conversation_id"))
		filterWaitingKind, err := tododir.WaitingKind(query.Get("waiting_kind"))
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_todo_waiting_kind", err)
			return
		}
		fields, err := todolist.ParseFields(query, todoFieldsFull, todoFieldsList, todoFieldsNotes)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeInvalidTodoFields, err)
			return
		}
		filtered := filterConvID != "" || filterRelatedConvID != "" || filterWaitingKind != ""
		key := todoListQuery{
			closedLimit:         closedLimit,
			limit:               limit,
			paged:               paged,
			fields:              fields,
			conversation:        filterConvID,
			relatedConversation: filterRelatedConvID,
			waitingKind:         filterWaitingKind,
		}
		if after != nil {
			key.after = *after
		}
		if hot {
			key.closedWindow = todolist.Cutoff(s.viewBook.Now()).Unix()
		}
		s.serveCachedTodoList(w, r, key, func(w http.ResponseWriter, ctx context.Context) {
			revision := s.revision.ListRevision()
			w.Header().Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(revision.Rows(), 10))
			isExtension := r.Header.Get(RoleHeader) == roleExtension
			readCtx := ownerReadCloseCtx(ctx, r)
			_, window := s.todoDB().(records.WindowStore)
			bounded := window && (paged || boundedClosed || hot || filtered)
			if bounded {
				readCtx = db.WithTerminalHeaders(records.WithHeaderOnly(readCtx))
			}
			snapshot, err := s.readTodoList(readCtx, true)
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
				return
			}
			list, p, cfg := snapshot.rows, snapshot.projection, snapshot.settings
			var counts assistantwire.TodoCounts
			if !paged {
				counts = p.counts()
			}
			partial := false
			if isExtension {
				if list, partial, err = s.extensionRows(ctx, list, p); err != nil {
					apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
					return
				}
			}
			var sharedBlockers []assistantwire.TodoSharedBlocker
			var board *assistantwire.TodoBoardProjection
			var metadata assistantwire.TodoReadMetadata
			var countRevision string
			var prefs todoRevisionPrefs
			var directions map[string]string
			if !isExtension {
				metadata = todoReadMetadataOf(cfg)
				sharedBlockers = p.sharedBlockers()
				prefs = todoRevisionPrefsOf(cfg)
				if prefs.V2 || !paged {
					directions = snapshot.directions
				}
				if prefs.V2 {
					populateTodoParentTitles(list)
					s.observeTodoDirectionAliases(ctx, list)
					if !paged {
						// The board is the same complete projection as Counts. The closed_limit option bounds the rows a list
						// client has to parse; it does not silently create a second, smaller set of board totals.
						board = s.todoBoardOf(ctx, list, p, directions, todoBoardOptions{foldChildren: prefs.FoldChildren, listCounts: &counts})
						board.Due = duegroups.Board(p.facts, func(i int) bool { section, _ := classifyBoardSection(list[i]); return isBoardOpenSection(section) }, s.viewBook.Now(), cfg.Zone.Location())
						if p.taskListErr == nil && revision.Rows() == s.revision.Writes() {
							countRevision = s.todoCountRevision(revision.Rows(), cfg, board.Counts)
						}
					}
				}
			}
			list = todolist.Filter(list, filterConvID, filterRelatedConvID, filterWaitingKind, taskConversationFields, func(t listedTodo) string { return t.WaitingKind })
			var closedNext string
			var closedHasMore bool
			if boundedClosed {
				list, closedNext, closedHasMore = boundedTodoList(list, closedLimit)
			}
			if key.closedWindow != 0 {
				var boundary listedTodo
				list, boundary, closedHasMore = todolist.Select(list, time.Unix(key.closedWindow, 0).UTC(), func(row listedTodo) todolist.Meta { return hotTodoMeta(&row.Todo) })
				if closedHasMore {
					closedNext = todolist.ContinueAfter(boundary.CreatedAt, boundary.ID)
				}
			}
			if bounded {
				if !paged {
					limit = 0
				}
				err = todolist.FillPage(ctx, list, limit, after, func(r listedTodo) (time.Time, string, bool) {
					return r.CreatedAt, r.ID, r.Historical != nil || r.HistoryHeader
				}, s.historyRows, fillHistoricalTodo)
				if err != nil {
					apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
					return
				}
			}
			categoriesRead := !fullRole(r) || s.decorateTodoCategories(ctx, list)
			if !categoriesRead {
				rejectTodoListCache(ctx)
			}
			if paged {
				writeTodoPage(w, list, p, sharedBlockers, limit, after, fields)
				return
			}
			if !isExtension && !filtered && categoriesRead && p.taskListErr == nil {
				s.tagTodoRevision(w, revision, p, prefs, directions)
				if w.Header().Get(assistantwire.TodoRevisionHeader) == "" {
					rejectTodoListCache(ctx)
				}
			}
			response := todosList{
				TodoReadMetadata: metadata,
				TodoBoardRead: assistantwire.TodoBoardRead{
					CountRevision: countRevision, SharedBlockers: sharedBlockers, Board: board,
				},
				TodoClosedWindow: assistantwire.TodoClosedWindow{ClosedNextCursor: closedNext, ClosedHasMore: closedHasMore},
				Todos:            list,
				Counts:           counts,
				TodoWriteSeq:     revision.Rows(),
				Partial:          partial,
			}
			switch fields {
			case todoFieldsList:
				rows := make([]todoListRow, len(list))
				for i := range list {
					rows[i] = list[i].listRow()
				}
				apierr.WriteJSON(w, projectedTodosList{todosList: response, Todos: rows})
			case todoFieldsNotes:
				rows := make([]todoNotesRow, len(list))
				for i := range list {
					rows[i] = list[i].notesRow()
				}
				apierr.WriteJSON(w, notesTodosList{todosList: response, Todos: rows})
			default:
				apierr.WriteJSON(w, response)
			}
		})
	})
	s.handle("GET /api/v1/todos/revision", s.todoRevisionRead)

	// POST /api/v1/todos: create todo {title, notes, due_at | due_date, remind_at, priority, project, kind}; kind concern
	// records one of the owner's concerns (concerns.go): it closes only once its outcome is reported (…/decisions
	// {source: "reported"}).
	s.handleTodoAndTask("POST /api/v1/todos", assistantwire.RouteTaskCreate, lifecycleapi.ServeCreate(todoWriter, s.todosReadable, func(ctx context.Context, w http.ResponseWriter, r *http.Request, core bool) error {
		var in struct {
			Title                 assistantwire.TaskTitle `json:"title"`
			Notes                 string                  `json:"notes"`
			Images                []todoImageInputJSON    `json:"images"`
			Project               *string                 `json:"project"`
			Kind                  string                  `json:"kind"`
			RequireAcceptedAfter  *bool                   `json:"require_accepted_after"`
			OwnerRequested        *bool                   `json:"owner_requested"`
			OwnerPriorityOverride *bool                   `json:"owner_priority_override"`
			RepositoryBindings    json.RawMessage         `json:"repository_bindings"`
			Responsible           json.RawMessage         `json:"responsible"`
			todoPlanIn
		}
		if err := decodeLargeBody(w, r, &in, proto.MessageBodyLimit); err != nil {
			writeBodyErr(w, err, err)
			return nil
		}
		images, imageStatus, err := parseTodoImages(in.Images)
		if err != nil {
			apierr.Write(w, imageStatus, err)
			return nil
		}
		title, kind, plan, ownerReq, ok := lifecycleapi.ParseCreatePlan(w, core, fullRole(r), string(in.Title), in.Kind,
			in.Responsible, in.RequireAcceptedAfter, in.OwnerRequested, in.OwnerPriorityOverride, in.todoPlanIn, errRequestGateRoot)
		if !ok {
			return nil
		}
		if err := s.setTodoProject(ctx, in.Project, &plan); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return nil
		}
		bindings, err := parseCreateBindings(in.RepositoryBindings)
		if err == nil {
			err = s.resolveCreateBindings(ctx, bindings) // before the store, outside the book's writer
		}
		if err != nil {
			taskRepositoriesError(w, err)
			return nil
		}
		var resTodo todobook.Todo
		if kind == db.KindConcern {
			resTodo, err = s.createConcernWithImages(ctx, title, strings.TrimSpace(in.Notes), plan, ownerReq, images, bindings)
		} else {
			resTodo, err = s.createPlainTodoWithImages(ctx, title, in.Notes, plan, ownerReq, images, bindings)
		}
		if bindings != nil && err != nil {
			taskRepositoriesError(w, err)
			return nil
		}
		if err != nil {
			return err
		}
		if core {
			s.writeTaskReply(w, resTodo)
			return nil
		}
		if fullRole(r) {
			s.decorateTodoCategory(ctx, &resTodo)
		}
		apierr.WriteJSON(w, map[string]any{"todo": resTodo.Told(ctx, s.taskRunLinks)})
		return nil
	}, errConcernNoStore))

	// PATCH /api/v1/todos/{id}: update title, notes, done, due_at | due_date, remind_at, priority, project ("" clears it),
	// part_of ("" clears it), after ([] clears it), and responsible (null clears it), checked as todo_pieces.go and
	// todo_responsible.go say
	s.handleTodoAndTask("PATCH /api/v1/todos/{id}", assistantwire.RouteTaskEdit, lifecycleapi.ServePatch(
		todoWriter, s.todosReadable,
		func(id string) (bool, string, string, bool) {
			cur, ok := s.book().Now(id)
			return cur.OwnerRequested, cur.WaitingKind, cur.WaitingOn, ok
		},
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, e db.TodoEdit, inProject *string, inPartOf, inAfter json.RawMessage, ownerCancelID string, closeWarnings *[]assistantwire.TodoCloseBlocker) (bool, error) {
			cur, ok := s.book().Now(id)
			if !ok {
				return false, db.ErrTodoNotFound
			}
			if err := s.setTodoProject(ctx, inProject, &e); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return true, nil
			}
			ext := r.Header.Get(RoleHeader) == roleExtension
			pieces, err := pieceArgs(inPartOf, inAfter)
			if err == nil && pieces.set() && cur.IsConcern() {
				err = errors.New("a concern is no piece of a request")
			}
			var links db.TodoEdit
			if err == nil {
				if ext {
					var handled bool
					links, err, handled = s.checkPiecesForExtension(ctx, w, id, pieces)
					if handled {
						return true, nil
					}
				} else {
					links, err = s.checkPieces(id, pieces)
				}
			}
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return true, nil
			}
			e.PartOf, e.After = links.PartOf, links.After
			var stillRunning *taskCloseWork
			if e.Done != nil && *e.Done {
				ctx = context.WithValue(ctx, stillRunningRecorderKey{}, func(work *taskCloseWork) { stillRunning = work })
				if fullRole(r) && !ext {
					ctx = lifecycleapi.WithOwnerOutsideWithdraw(ownerPressedClose(ctx, cur))
				}
			}
			var observation *todoWriteObservation
			if !ext && !taskItemRequest(r) {
				newParent := ""
				if e.PartOf != nil {
					newParent = *e.PartOf
				}
				observation = s.observeTodoWrite(ctx, id, newParent, e.Done != nil)
			}
			var resTodo todobook.Todo
			if ownerCancelID != "" {
				resTodo, err = recoverOwnerCancelTodo(ctx, s, id, "", e.ExpectedVersion, ownerCancelID, false, true)
			} else {
				resTodo, err = s.editTodo(ctx, id, e)
			}
			if err != nil {
				return false, err
			}
			if ext {
				if taskItemRequest(r) {
					if !s.extensionTaskAllowed(w, r, resTodo, nil) {
						return true, nil
					}
				} else if !s.extensionTodoAllowed(ctx, w, id, &resTodo, nil) {
					return true, nil
				}
			}
			if taskItemRequest(r) {
				apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: s.taskWritten(resTodo), StillRunning: stillRunning.stillRunning(), CloseWarnings: *closeWarnings})
				return true, nil
			}
			if fullRole(r) {
				s.decorateTodoCategory(ctx, &resTodo)
			}
			reply := s.todoWriteReply(ownerReadCloseCtx(ctx, r), id, observation, &resTodo)
			reply.StillRunning, reply.CloseWarnings = stillRunning.stillRunning(), *closeWarnings
			apierr.WriteJSON(w, reply)
			return true, nil
		},
		isOutsideStoreError,
		func(err error) bool {
			return errors.Is(err, errOutsideDecisionPending) || isInvestigationGuardError(err)
		},
		func(err error) bool { var hold *taskCloseHoldError; return errors.As(err, &hold) },
		func(err error) bool { var pe *pieceError; return errors.As(err, &pe) },
		func(ctx context.Context, r *http.Request, id string, done *bool, err error) {
			if done != nil && *done && r.Header.Get(RoleHeader) != roleExtension && fullRole(r) {
				if latest, ok := s.book().Now(id); ok {
					s.notifySupervisorInvestigationReviewBlocked(ctx, latest, err)
				}
			}
		},
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, inPartOf, inAfter json.RawMessage) (error, bool) {
			if r.Header.Get(RoleHeader) != roleExtension {
				return nil, false
			}
			pieces, _ := pieceArgs(inPartOf, inAfter)
			_, sanitized, handled := s.checkPiecesForExtension(ctx, w, id, pieces)
			return sanitized, handled
		},
	))

	s.handleTodoAndTask(assistantwire.RouteTodoCancel, assistantwire.RouteTaskCancel, lifecycleapi.ServeCancel(todoCancelHost{s}))

	// DELETE /api/v1/todos/{id}: delete todo
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}", assistantwire.RouteTaskDelete, lifecycleapi.ServeDelete(
		s.todosReadable,
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
			if _, ok := s.book().Now(id); !ok {
				return db.ErrTodoNotFound
			}
			var obs *todoWriteObservation
			if !taskItemRequest(r) {
				obs = s.observeTodoWrite(ctx, id, "", true)
			}
			if decisionID := lifecycleapi.OwnerCancelDecision(ctx); decisionID != "" {
				if _, err := recoverOwnerCancelTodo(ctx, s, id, "", lifecycleapi.OwnerCancelExpectedVersion(ctx), decisionID, true, false); err != nil {
					return err
				}
			} else {
				if err := s.withdrawOutsideForOwnerBacking(ctx, id); err != nil {
					return err
				}
				if err := s.deleteTodo(ctx, id); err != nil {
					return err
				}
			}
			if taskItemRequest(r) {
				apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
				return nil
			}
			apierr.WriteJSON(w, s.todoWriteReply(ctx, id, obs, nil))
			return nil
		},
		isOutsideStoreError,
		func(err error) bool {
			return errors.Is(err, errOutsideDecisionPending) || isInvestigationGuardError(err)
		},
		func(ctx context.Context, id string, err error) {
			if latest, ok := s.book().Now(id); ok {
				s.notifySupervisorInvestigationReviewBlocked(ctx, latest, err)
			}
		},
	))

	s.handleTodoAndTask("PUT /api/v1/todos/{id}/spaces/{mid}/{space...}", assistantwire.RouteTaskPutSpace, lifecycleapi.ServeLinkSpace(
		todoWriter, s.todosReadable,
		func(id string) (bool, bool) { t, ok := s.book().Now(id); return t.DoneAt != nil, ok },
		s.spaceTakeRefused, s.linkTodoSpace, todoErr,
	))
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/spaces/{mid}/{space...}", assistantwire.RouteTaskDeleteSpace, lifecycleapi.ServeUnlinkSpace(
		todoWriter, s.todosReadable,
		func(id string) bool { _, ok := s.book().Now(id); return ok },
		s.unlinkTodoSpace, todoErr,
	))

	// PUT /api/v1/todos/{id}/agents/{mid}/{sid}: link existing agent
	s.handleTodoAndTask("PUT /api/v1/todos/{id}/agents/{mid}/{sid}", assistantwire.RouteTaskBindAgent, lifecycleapi.ServeBindAgent(
		todoWriter, s.todosReadable,
		func(id string) (bool, bool) { t, ok := s.book().Now(id); return t.DoneAt != nil, ok },
		func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string) {

			var title, cwd, agent, startErr string
			c, found, getErr := s.sessionNow(r.Context(), mid, sid)
			if found {
				title, cwd, agent, startErr = c.Title, c.Cwd, c.Agent, c.StartError
			}
			// A run its computer does not list answers by the computer. On one that is on, the owner's token gets 409
			// agent_not_listed, to be tried again, only when the live node confirms the session missing
			// (probeUnlistedSession): an id the computer never lists (a guessed one: a T3 Code thread started over MCP is
			// not "t3code-" and its UUID, docs/integrations/engines.md) would otherwise be a link no state ever reaches, its
			// task "working" for good (#27110), while the hub's cached read also misses a session during a reconnect or a
			// slow list push, so a miss the node does not confirm (unknown) links as before (#27139). It also links one on
			// a computer that is off or gone, where nothing can tell.
			// An extension's token takes no run it cannot be shown (todo_scope.go): one in a hidden space or one off a
			// to-do it is not shown answers 404, and an unlisted one, whose space cannot be told, answers by the computer
			// whatever it stands (#12216): 404 machine_not_found for a computer that is not one of the hub's, 503
			// machine_offline for one that is off now.
			extension := r.Header.Get(RoleHeader) == roleExtension
			if !found {
				switch s.takeComputer(r.Context(), mid, getErr) {
				case standingComputerRemoved:
					if extension {
						apierr.WriteCode(w, http.StatusNotFound, "machine_not_found", i18n.Err("assistant-todos.machine_not_found"))
						return
					}
				case standingListUnknown:
					if extension {
						w.Header().Set("Retry-After", strconv.Itoa(todoTakeRetrySeconds))
						apierr.WriteCode(w, http.StatusServiceUnavailable, "status_unavailable", i18n.Err("http-status.unavailable"))
						return
					}
				case standingComputerOffline:
					if extension {
						w.Header().Set("Retry-After", strconv.Itoa(todoTakeOfflineRetrySeconds))
						apierr.WriteCode(w, http.StatusServiceUnavailable, "machine_offline", i18n.Err("assistant-todos.machine_offline"))
						return
					}
				default:
					if extension || s.probeUnlistedSession(r.Context(), mid, sid, false) == sessionPresenceMissing {
						w.Header().Set("Retry-After", strconv.Itoa(todoTakeRetrySeconds))
						apierr.WriteCode(w, http.StatusConflict, "agent_not_listed", i18n.Err("assistant-todos.agent_not_listed"))
						return
					}
				}
			}
			if extension {
				if s.todoTakeRefused(r.Context(), mid, c) {
					apierr.Write(w, http.StatusNotFound, errors.New("agent not found"))
					return
				}
			}
			if err := s.linkTodoAgentMembership(r.Context(), todoID, mid, sid, title, cwd, agent, startErr, "manual", "", todoAgentLinkMode{handedOver: func(t todobook.Todo) bool {
				return !slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool { return a.Active() && a.MachineID == mid && a.SessionID == sid })
			}}); err != nil { // linked again, it is only refreshed
				todoErr(w, err)
				return
			}
			s.superviseLinkedTodo(r.Context(), todoID) // the user's own todo gets a supervisor (agent_tasks.go)
			apierr.WriteJSON(w, map[string]any{"ok": true})
		}))

	// DELETE /api/v1/todos/{id}/agents/{mid}/{sid}: unlink agent (soft unlink: dismissed_at + released_at #762)
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/agents/{mid}/{sid}", assistantwire.RouteTaskUnbindAgent, lifecycleapi.ServeUnbindAgent(
		todoWriter, s.todosReadable,
		func(todoID, mid, sid string) (bool, bool) {
			target, ok := s.book().Now(todoID)
			return ok, slices.ContainsFunc(target.Agents, func(a todobook.TodoAgent) bool { return a.MachineID == mid && a.SessionID == sid })
		},
		s.loadWork,
		func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string) {
			key := [2]string{mid, sid}
			var retired *db.SessionWork
			var hiddenCard string
			detach, err := s.book().UnlinkAgent(r.Context(), todoID, mid, sid, func(at time.Time) {
				retired, hiddenCard = s.retireDetachedRetry(key, at)
			})
			if err != nil {
				todoErr(w, err)
				return
			}

			if retired != nil {
				s.saveWork(*retired)
				if hiddenCard != "" {
					s.recordEnd(hiddenCard, "cancelled", nil)
				}
				s.bindRetiredTurn(key, detach.At, false)
			}
			s.linksChanged(r.Context())
			s.todosChanged(r.Context())
			if detach.SessionCwd != "" {
				s.drainWorkspaceQueue(r.Context(), mid, detach.SessionCwd)
			}
			apierr.WriteJSON(w, map[string]any{"ok": true})
		}))
}

// ---- writing them ----

// todo reads one to-do in full, loading the to-dos first: false when there is none.
func (s *Service) todo(ctx context.Context, id string) (todobook.Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false, err
	}
	return s.book().Detail(ctx, id)
}

// linkTodoSpace links a space to todoID and attaches all current online agents in that space.
func (s *Service) linkTodoSpace(ctx context.Context, todoID, mid, space string) (int, error) {
	attachment, err := s.book().AttachSpace(ctx, todoID, mid, space)
	if err != nil {
		return 0, err
	}

	// Link all online agents currently in this space. This is an explicit user action, so soft_binding's protection
	// for free external sessions applies only to background automatic linking, not here.
	linkedCount := 0
	list, _ := s.sessions(ctx, mid)
	for _, c := range list {
		if sessionSpaceKey(mid, c) != attachment.Key || c.Status == proto.StatusOffline {
			continue
		}
		if linked, err := s.linkTodoSpaceAgent(ctx, todoID, mid, attachment.Key, attachment.LinkedAt, c); err == nil && linked {
			linkedCount++
		}
	}
	if linkedCount > 0 {
		s.markRound(ctx, todoID, time.Time{})
	}

	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return linkedCount, nil
}

// applyTodoRow puts a todo's row as it now is in the store into memory and lets everything that follows from done
// happen as for the user's PATCH: its agents' links count again or no longer do (sessions lose or regain the todo,
// the nodes' persona_todo tokens follow), and the apps refetch. guard, when given, is checked under the lock first
// (false: nothing changes); false also when the todo is gone.
func (s *Service) applyTodoRow(ctx context.Context, id string, row db.TodoRow, guard todobook.RowCondition) (todobook.Todo, bool) {
	out, doneKeys, ok := s.setTodoRow(id, row, guard)
	if ok {
		s.todoRowSet(ctx, doneKeys)
	}
	return out, ok
}

// setTodoRow applies one committed row in the book; the returned effects run after the row lock is released.
// A writer holding the write boundary calls it before letting go, and todoRowSet after.
func (s *Service) setTodoRow(id string, row db.TodoRow, guard todobook.RowCondition) (todobook.Todo, [][2]string, bool) {
	return s.setReviewedTodoRow(id, row, nil, guard)
}

// setReviewedTodoRow is setTodoRow for a row that closes with ledger, its last review (nil: the ledger stays).
func (s *Service) setReviewedTodoRow(id string, row db.TodoRow, ledger *todobook.Supervision, guard todobook.RowCondition) (todobook.Todo, [][2]string, bool) {
	result, ok := s.book().PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(id), todobook.WithRowUpdateRequestRow(row),
		todobook.WithRowUpdateRequestLedger(ledger), todobook.WithRowUpdateRequestGuard(guard)))
	if !ok {
		return todobook.Todo{}, nil, false
	}
	out := formatOwnedTodo(result.Out())
	result.SetOut(out)
	s.runTodoRowEffects(result)
	return out, result.DoneKeys(), true
}

func (s *Service) runTodoRowEffects(result todobook.RowEffects) {
	id := result.Out().ID
	closing := larkhost.ThreadClosing(result.BecameDone(), result.Out().StartError, result.Out().DoneReason)
	if !result.Reopened() && !result.Cancelled() && !result.BecameTerminal() && closing == nil {
		return
	}
	if result.BecameDone() {
		s.tasks.replyWaits.CloseTodo(id, time.Now())
	}
	if result.BecameDone() || result.Cancelled() {
		s.autonomyEngine().RetireTodo(s.store(), id)
	}
	if result.BecameTerminal() {
		s.notifyInboxTaskTerminal(todoTerminalEvent(result.Out()))
	}
	if result.WasFailed() && (result.Reopened() || result.BecameTerminal() || result.Cancelled()) {
		s.resolveCard(taskFailedCardID(id))
	}
	if result.Reopened() {
		// its new round starts where its links are now
		s.tasks.judging.Go(s.runCtx(), "", func(ctx context.Context) { s.markRound(ctx, id, time.Time{}) })
		s.dropSourcePlan(id) // what was planned to be told may not be what it comes to now (todo_source.go)
		s.dropReopenedCheck(id)
		s.workEvent("", "", todoReopenedEvent, result.ReopenedEvent()) // a wrong "done" in the work stats (agents_work_wrong_done.go)
	}
	if closing != nil {
		s.postThreadEvent(nil, id, "", "", *closing) // after the lock: it looks the todo up again
		s.sourceReportSoon(id, sourceReportWait)
	}
}

// todoRowSet tells everyone what setTodoRow changed: the hub and the herdr marks, the apps, and the done agents'
// pending work withdrawn.
func (s *Service) todoRowSet(ctx context.Context, doneKeys [][2]string) {
	s.tasks.replyWaits.DrainClosedTodos(s.retractPendingAgentSendRepliesForTodo)
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	if len(doneKeys) > 0 {
		s.retireTodoWork(true, doneKeys...)
	}
}

// unlinkTodoSpace unlinks a space from todoID and physically deletes source=space agents linked via this space.
func (s *Service) unlinkTodoSpace(ctx context.Context, todoID, mid, space string) error {
	if err := s.book().DetachSpace(ctx, todoID, mid, space); err != nil {
		return err
	}
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return nil
}

// TodoSpaceRenamed: a workspace has another name (todos.space_renamed), given in Persona or at its computer:
// todo_spaces and the agents' via follow; when the new name is already linked to another todo, the old link is void
// (#873). The hub tells every rename it sees, and one made in Persona twice: without a link to it nothing changes.
func (s *Service) TodoSpaceRenamed(ctx context.Context, r TodoSpaceRenamed) {
	if r.Old == "" || r.New == "" || r.Old == r.New {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("rename space: todos not loaded: %v", err)
		return
	}
	voided, found := s.book().RenameSpace(ctx, r.MachineID, r.Old, r.New)
	if !found {
		return
	}
	if voided {
		s.logf("rename space: target space %s/%s already linked to another todo; voiding old link for %s", r.MachineID, r.New, r.Old)
		s.linksChanged(ctx)
	}
	s.todosChanged(ctx)
}

// linkTodoAgent links or reactivates an agent that goes on with todoID's work (a successor, a checkpoint fork). Handing a
// to-do over takes it out of Someday as well: todoAgentLinkMode.handedOver.
func (s *Service) linkTodoAgent(ctx context.Context, todoID, mid, sid, title, cwd, agent string, runs ...*db.TodoRun) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, "", "manual", "", false, runs...)
}

// linkTodoAgentOfDoneTask links the agent of a task that started while the user finished it, to that done todo: the
// task keeps the agent (and shows it) instead of the start reading as failed, and the close loop (tasks_close.go)
// retires it. Unlike linkTodoAgent, a finished todo is not refused.
// newLinkedTodo files a quiet to-do with no conversation, title and notes, and links agent session sid on machine to
// it (a launcher repair's): its id, "" when it could not be filed.
func (s *Service) newLinkedTodo(ctx context.Context, title, notes, machine, sid, cwd, agent string) (string, error) {
	todo, err := s.newTodo(ctx, title, notes, "", "", true)
	if err == nil {
		err = s.linkTodoAgentMembership(ctx, todo.ID, machine, sid, title, cwd, agent, "", "manual", "", todoAgentLinkMode{started: true})
	}
	return todo.ID, err
}

func (s *Service) linkTodoAgentOfDoneTask(ctx context.Context, todoID, mid, sid, title, cwd, agent string, runs ...*db.TodoRun) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, "", "manual", "", true, runs...)
}

// linkTodoAgentWithSource links an agent with a specific source ("manual", "space", "spawned") and via.
func (s *Service) linkTodoAgentWithSource(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, false)
}

// linkTodoAgentWithSourceAllowingDone links the agent, refusing a todo that is done (db.ErrTodoCompleted) unless
// allowDone: agents of done tasks stay linked (tasks_close.go retires them), new ones are not attached by hand.
func (s *Service) linkTodoAgentWithSourceAllowingDone(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, allowDone bool, runs ...*db.TodoRun) error {
	return s.linkTodoAgentMembership(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, todoAgentLinkMode{allowDone: allowDone}, runs...)
}

type todoAgentLinkMode struct {
	replacement        *taskapp.Replacement
	allowDone          bool
	recoverStartFailed bool
	recovered          *proto.Session // A recovered Agent must still be unlinked when the link commits.
	started            bool           // The session was started for this link: it has no turn before it (RoundBases.Linked).
	still              func() bool    // A decision made before the write lock must still hold under it (errTodoLinksChanged).
	planID             string
	beforeWrite        func() error
	storeLink          func(time.Time) ([]string, error)
	linkedAt           *time.Time               // Returns the committed link time for cleanup after an asynchronous start.
	handedOver         func(todobook.Todo) bool // Somebody hands it to this Agent, asked under the write lock while it is put off: it leaves Someday (#39661).
	fixedLinkedAt      time.Time                // Replay of a previously claimed collaboration seat uses its stored link identity.
}

var errTodoLinksChanged = errors.New("the to-do's Agents changed since this was decided")

func (s *Service) agentLinkRequest(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, mode todoAgentLinkMode) todobook.AgentLinkRequest {
	return todobook.NewAgentLinkRequest(todobook.WithAgentLinkRequestTodoID(todoID), todobook.WithAgentLinkRequestMachineID(mid), todobook.WithAgentLinkRequestSessionID(sid), todobook.WithAgentLinkRequestTitle(title), todobook.WithAgentLinkRequestCwd(cwd), todobook.WithAgentLinkRequestAgent(agent), todobook.WithAgentLinkRequestStartError(startError), todobook.WithAgentLinkRequestSource(source), todobook.WithAgentLinkRequestVia(via), todobook.WithAgentLinkRequestAllowDone(mode.allowDone), todobook.WithAgentLinkRequestRecoverStartFailed(mode.recoverStartFailed), todobook.WithAgentLinkRequestStarted(mode.started), todobook.WithAgentLinkRequestRecovered(mode.recovered), todobook.WithAgentLinkRequestReplacement(mode.replacement), todobook.WithAgentLinkRequestPlanID(mode.planID), todobook.WithAgentLinkRequestBeforeWrite(mode.beforeWrite), todobook.WithAgentLinkRequestStill(mode.still), todobook.WithAgentLinkRequestStoreLink(mode.storeLink), todobook.WithAgentLinkRequestHandedOver(mode.handedOver), todobook.WithAgentLinkRequestFixedLinkedAt(mode.fixedLinkedAt), todobook.WithAgentLinkRequestLinkedAt(mode.linkedAt), todobook.WithAgentLinkRequestFence(s.idleCloseFenceForSessions), todobook.WithAgentLinkRequestRounds(&s.tasks.rounds), todobook.WithAgentLinkRequestIntroduced(s.recordAgentIntroduced), todobook.WithAgentLinkRequestConversation(s.taskConversationOf), todobook.WithAgentLinkRequestKnownSessions(s.knownTodoSessionIDs), todobook.WithAgentLinkRequestPlanSettle(func(planID string, apply func() error) error {
		var err error
		s.tasks.planBook.SettleStart(planID, func() { err = apply() })
		return err
	}), todobook.WithAgentLinkRequestLinkRevisions(func(ctx context.Context, ids []string) map[string]int64 {
		return records.LinkRevisions(ctx, s.store(), ids)
	}))

}

func (s *Service) linkTodoAgentMembership(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, mode todoAgentLinkMode, runs ...*db.TodoRun) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	result, err := s.book().LinkAgent(ctx, s.agentLinkRequest(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, mode), runs...)
	if errors.Is(err, todobook.ErrLinksChanged) {
		err = errTodoLinksChanged
	}
	if err != nil {
		return err
	}
	if result.RecoveredFailed {
		s.resolveCard(taskFailedCardID(todoID))
	}
	// Linking an agent session to a task can change which to-do owns its cards/supervisor. Advance the ownership
	// generation so an in-flight card migration re-resolves instead of committing a stale route.
	s.fleet.cards.ChangeOwnership()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	// A plan-created pipeline waits for its Agent: this is where its current stage's prompt goes out.
	if startError == "" {
		s.dispatchRolePipelineForTodo(ctx, todoID)
	}
	s.noteTodoCustody(ctx, todoID, mid, sid, source)
	s.markRound(ctx, todoID, time.Time{})
	if !mode.allowDone && startError == "" {
		if todo, ok := s.book().Now(todoID); ok {
			s.reconcileOpenPlansForTodo(ctx, todo)
			s.scheduleOpenPlanSuspectedRefresh(todo.Origin)
		}
	}
	return mode.replacement.Finish(ctx, s.drainWorkspaceQueue)
}

// linkTodoSpaceAgent retires fanout when a newer move/unlink published while the session lookup was in flight. Check and
// write share the ownership write boundary.
func (s *Service) linkTodoSpaceAgent(ctx context.Context, todoID, mid, key string, linkedAt time.Time, c proto.Session) (bool, error) {
	req := s.agentLinkRequest(ctx, todoID, mid, c.SessionID, c.Title, c.Cwd, c.Agent, c.StartError, "space", key, todoAgentLinkMode{})
	return s.book().AttachSpaceAgent(ctx, todoID, mid, key, linkedAt, c, req)
}

// failTodo records a launch failure and retires the failed attempt’s work.
func (s *Service) failTodo(ctx context.Context, id, reason string, runs ...*db.TodoRun) error {
	_, err := s.failTodoIf(ctx, id, reason, nil, runs...)
	return err
}

// failTodoIf checks keep under the same write lock as completion and agent linking. Startup recovery must not
// turn a task the user just completed, or one whose agent was just linked, into a failed start.
func (s *Service) failTodoIf(ctx context.Context, id, reason string, keep func(todobook.Todo) bool, runs ...*db.TodoRun) (bool, error) {
	return s.failTodoWithPlan(ctx, "", id, reason, keep, false, nil, runs...)
}

type noRoundFailStore interface {
	FailTodoWithoutRound(ctx context.Context, id, startError string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error)
}

var _ noRoundFailStore = (*db.DB)(nil)

func (s *Service) failTodoWithPlan(ctx context.Context, planID, id, reason string, keep func(todobook.Todo) bool, noRound bool, storeFail func(time.Time) (*db.TodoRow, error), runs ...*db.TodoRun) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	st := s.todoDB()
	unlinkFirst := noRound && st != nil // the atomic no-round failure releases the Agents itself
	if storeFail == nil && st != nil {
		storeFail = func(at time.Time) (*db.TodoRow, error) { return st.FailTodo(ctx, id, reason, at, runs...) }
		if nrs, ok := st.(noRoundFailStore); ok && noRound {
			unlinkFirst = false
			storeFail = func(at time.Time) (*db.TodoRow, error) {
				return nrs.FailTodoWithoutRound(ctx, id, reason, at, runs...)
			}
		}
	}
	req := todobook.NewFailAttemptRequest(todobook.WithFailAttemptRequestID(id), todobook.WithFailAttemptRequestReason(reason), todobook.WithFailAttemptRequestPlanID(planID), todobook.WithFailAttemptRequestNoRound(noRound), todobook.WithFailAttemptRequestKeep(keep), todobook.WithFailAttemptRequestCurrent(s.book().Now), todobook.WithFailAttemptRequestStoreFail(storeFail), todobook.WithFailAttemptRequestPlanSettle(func(planID string, apply func() error) error {
		var err error
		s.tasks.planBook.SettleStart(planID, func() { err = apply() })
		return err
	}))

	if unlinkFirst {
		req.SetUnlinkAgent(func(ctx context.Context, todoID, mid, sid string) error {
			return st.UnlinkTodoAgent(ctx, todoID, mid, sid)
		})
	}
	result, err := s.book().FailAttempt(ctx, req)
	if err != nil || !result.Applied {
		return false, err
	}
	after := formatOwnedTodo(result.After)
	if result.BecameFailed && after.ItemType != db.ItemTypePersonal && !after.IsConcern() && !isAskTodo(id) {
		s.notifyInboxTaskTerminal(todoTerminalEvent(after))
	}
	if !result.PriorRound {
		closing := larkhost.ThreadClosing(result.WasOpen, reason, "")
		if closing != nil {
			s.postThreadEvent(ctx, id, "", "", *closing)
			s.sourceReportSoon(id, threadPostSettle)
		}
	}
	if len(result.FailKeys) > 0 {
		s.retireTodoWork(false, result.FailKeys...)
	}
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	if !result.PriorRound {
		s.syncRolePipelineLifecycle(ctx, after, rolepipeline.TaskReviewStartFailed, after.UpdatedAt)
		s.onTodoWorkspaceReleased(ctx, result.Before, false)
	}
	if result.BecameFailed {
		s.evaluateTodoAfterDependents(ctx, id)
		s.evaluateParentCloseoutForChild(ctx, id)
	}
	return true, nil
}

// autoDoneTodo marks an open todo done by the assistant, fencing completion against a later reopen.
func (s *Service) autoDoneTodo(ctx context.Context, id, reason string, work time.Time, runs ...*db.TodoRun) (bool, error) {
	return s.autoDoneTodoWithGuard(ctx, id, reason, work, nil, runs...)
}
func (s *Service) autoDoneTodoWithGuard(ctx context.Context, id, reason string, work time.Time, protectionGuard db.TodoProtectionGuard, runs ...*db.TodoRun) (bool, error) {
	if err := s.outboundCompletionError(ctx, id); err != nil {
		return false, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	if t, ok := s.book().Now(id); ok && t.IsConcern() {
		return false, nil
	}
	s.fleet.list.LoadSeen(ctx, activityHost{s})
	_ = s.loadTaskActivity(ctx)
	var staleChecked []todobook.TodoAgent
	var staleGone bool
	if pre, ok := s.book().Now(id); ok && pre.DoneAt == nil {
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
	}
	guard := func() error {
		if t, ok := s.book().Now(id); ok {
			now := s.taskActivityNow()
			if err := s.taskCloseSnapshotError(t, now); err != nil {
				return err
			}
			if blocked, why := lifecycleapi.EvaluateAutoClose(s.todoCloseBlockers(t, nil, now)); blocked {
				return &taskCloseHoldError{todo: t.ID, why: why}
			}
		}
		return nil
	}
	result, err := s.book().AutoDone(ctx, todobook.NewAutoDoneRequest(todobook.WithAutoDoneRequestID(id), todobook.WithAutoDoneRequestReason(reason), todobook.WithAutoDoneRequestWork(work), todobook.WithAutoDoneRequestRuns(runs), todobook.WithAutoDoneRequestCurrent(s.book().Now), todobook.WithAutoDoneRequestRefreshLogical(func() { s.logicalHistory().RefreshLogicalIndex() }), todobook.WithAutoDoneRequestCloseCheck(func(ctx context.Context, t todobook.Todo) error {
		return s.investigationCloseErrorWithProbe(ctx, t, staleChecked, staleGone)
	}), todobook.WithAutoDoneRequestCloseGuard(guard), todobook.WithAutoDoneRequestMemoryGuard(func(t todobook.Todo, row db.TodoRow) error {
		if err := s.taskCloseSnapshotError(t, s.taskActivityNow()); err != nil {
			return err
		}
		if t.UpdatedAt.After(row.UpdatedAt) || t.DoneAt != nil ||
			(t.ReopenedAt != nil && !t.ReopenedAt.Before(work)) {
			return todobook.ErrGuardRefused
		}
		return nil
	}), todobook.WithAutoDoneRequestProtectionGuard(protectionGuard)),
	)
	if err != nil {
		return false, err
	}
	if result.GuardError != nil {
		return false, result.GuardError
	}
	if !result.Applied {
		return false, nil
	}
	completed := formatOwnedTodo(result.Effects.Out())
	result.Effects.SetOut(completed)
	s.runTodoRowEffects(result.Effects)
	doneKeys := result.Effects.DoneKeys()
	before := result.Effects.Before()
	s.todoRowSet(ctx, doneKeys)
	s.syncRolePipelineLifecycle(ctx, completed, rolepipeline.TaskReviewCompleted, completed.UpdatedAt)
	if completed.DoneAt != nil {
		s.goRecordTaskOutcome(before, *completed.DoneAt) // what the task came to (todo_outcome.go, #2820)
		s.onTodoWorkspaceReleased(ctx, before, true)
		s.evaluateTodoAfterDependents(ctx, id)
		s.evaluateParentCloseoutForChild(ctx, id)
	}
	return true, nil
}

// reopenTodo reopens done todo id as the user's PATCH {done: false} does (reopened_at set: the stretch of work before
// does not close it again). Feedback also restarts an open personal-verification task and invalidates its old Pass.
func (s *Service) reopenTodo(ctx context.Context, id string) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	cur, ok, err := s.todo(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return db.ErrTodoNotFound
	}
	userCheck := cur.Supervision != nil && cur.Supervision.State == todobook.ReviewUserCheck
	if cur.DoneAt == nil && !userCheck {
		return nil
	}
	open := false
	edit := db.TodoEdit{Done: &open}
	if userCheck {
		anchors := []time.Time{cur.Supervision.UpdatedAt}
		if todobook.UserCheckAsked(cur) {
			anchors = append(anchors, cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1].At)
		}
		if ask, ok := s.accept.Ask(id); ok {
			anchors = append(anchors, ask.AskedAt)
		}
		restart := taskapp.RestartWorkTime(time.Now().UTC(), anchors...)
		edit.RestartWorkAt = &restart
	}
	_, err = s.editTodo(ctx, id, edit)
	return err
}

// reopenFailedTodo reopens a task whose agent did not start, for its start again (retryTask): its error cleared, the
// same todo; not ok when another start or assistant reopened the failure failureAt names first (the todo as it is then).
func (s *Service) reopenFailedTodo(ctx context.Context, id string, failureAt ...time.Time) (todobook.Todo, *db.TodoRun, bool, error) {
	_, ok, err := s.todo(ctx, id)
	if err != nil {
		return todobook.Todo{}, nil, false, err
	}
	if !ok {
		return todobook.Todo{}, nil, false, db.ErrTodoNotFound
	}
	effects, run, retried, err := s.book().RetryFailure(ctx, todobook.NewRetryFailureRequest(todobook.WithRetryFailureRequestID(id), todobook.WithRetryFailureRequestFailureAt(failureAt), todobook.WithRetryFailureRequestFence(s.idleCloseFenceForSessions), todobook.WithRetryFailureRequestCurrent(s.book().Now)))
	if err != nil {
		return todobook.Todo{}, nil, false, err
	}
	if !retried {
		current, _ := s.book().Now(id)
		return formatTodo(current), nil, false, nil
	}
	out := effects.Out()
	if out.ID != "" { // memory still has the to-do
		out = formatOwnedTodo(out)
		effects.SetOut(out)
		s.runTodoRowEffects(effects)
		s.todoRowSet(ctx, effects.DoneKeys())
		s.syncRolePipelineLifecycle(ctx, out, rolepipeline.TaskReviewReopened, out.UpdatedAt)
	}
	s.resetTodoReadyWake(ctx, id)
	s.resetParentCloseoutWake(ctx, id)
	s.clearDriftCheck(id)
	return out, run, true, nil
}

// ---- what the hub asks about them ----

// TodoHandoff: an agent is handed work for todo h.TodoID (assistant.todo_handoff, POST /api/v1/sessions or
// …/messages with todo_id): the todo as it is, whether the hand-off may go (no such todo: 404, a done one: 409, the
// words the hub answers with), and the text with the todo's and its actual continuation ancestors' decisions in
// effect before it (#1618) and, for a new agent, its project's background before those (#2820); a blank text stays as it is.
func (s *Service) TodoHandoff(ctx context.Context, h TodoHandoff) (TodoHandoffResult, error) {
	t, ok, err := s.todo(ctx, h.TodoID)
	if err != nil {
		return TodoHandoffResult{}, err
	}
	if !ok {
		return TodoHandoffResult{Text: h.Text, Status: http.StatusNotFound, Error: "todo not found"}, nil
	}
	text := h.Text
	if strings.TrimSpace(text) != "" {
		var context []string
		if h.New {
			lead := ""
			if t.Supervision != nil {
				lead = t.Supervision.Supervisor
			}
			if background := s.projectBackgroundForTodo(ctx, h.MachineID, h.Cwd, lead, t, text); background != "" {
				context = append(context, background)
			}
		}
		if decisions := s.todoHandoffDecisionsContext(ctx, h.TodoID); decisions != "" {
			context = append(context, decisions)
		}
		text = agentprompt.WithContext(h.Agent, text, strings.Join(context, "\n\n"))
	}
	res := TodoHandoffResult{Found: true, Title: t.Title, DoneAt: t.DoneAt, Text: text}
	if t.DoneAt == nil && len(t.Images) > 0 {
		images, err := s.todoImageContents(ctx, t)
		if err != nil {
			return TodoHandoffResult{}, err
		}
		res.Images = todoProtoImages(images)
	}
	if t.DoneAt != nil {
		res.Status, res.Error = http.StatusConflict, "todo is already completed"
	}
	return res, nil
}

// TodoLink: the agent handed work for a todo works for it from now on (assistant.todo_link); the todo's title.
// Without a title the link's comes from the prompt the agent was started with.
func (s *Service) TodoLink(ctx context.Context, p TodoLinkParams) (TodoLinkResult, error) {
	larkxComponent(s).OwnerLinked(p) // an app's start for it answered: under the id it names (larkxdm/visitor_starts.go)
	title := p.Title
	if title == "" {
		title = cleanPromptTitle(p.Prompt)
	}
	if err := s.linkTodoAgentMembership(ctx, p.TodoID, p.MachineID, p.SessionID, title, p.Cwd, p.Agent, "", "manual", "", todoAgentLinkMode{started: p.Started, handedOver: func(todobook.Todo) bool { return true }}); err != nil {
		return TodoLinkResult{}, err
	}
	s.superviseLinkedTodo(ctx, p.TodoID) // the user's own todo gets a supervisor (agent_tasks.go)
	res := TodoLinkResult{Title: title}
	if t, ok, err := s.todo(ctx, p.TodoID); err == nil && ok {
		res.Title = t.Title
	}
	return res, nil
}

type todoCancelHost struct{ s *Service }

func (h todoCancelHost) TodosReadable(ctx context.Context, w http.ResponseWriter) bool {
	return h.s.todosReadable(ctx, w)
}

func (h todoCancelHost) CancelAndReply(ctx context.Context, w http.ResponseWriter, r *http.Request, id, reason string, expectedVersion *int64) error {
	var obs *todoWriteObservation
	if !taskItemRequest(r) {
		obs = h.s.observeTodoWrite(ctx, id, "", true)
	}
	var out todobook.Todo
	var err error
	if decisionID := lifecycleapi.OwnerCancelDecision(ctx); decisionID != "" {
		out, err = recoverOwnerCancelTodo(ctx, h.s, id, reason, expectedVersion, decisionID, false, false)
	} else {
		out, err = h.s.cancelTodo(ctx, id, reason, expectedVersion)
	}
	if err != nil {
		if isOutsideStoreError(err) {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "store_unavailable", err)
			return nil
		}
		return err
	}
	if taskItemRequest(r) {
		apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: h.s.taskWritten(out)})
		return nil
	}
	h.s.decorateTodoCategory(ctx, &out)
	apierr.WriteJSON(w, h.s.todoWriteReply(ctx, id, obs, &out))
	return nil
}

// projectTodoHost is projecttodo.Host on s (assistant/todo/projecttodo).
type projectTodoHost struct{ s *Service }

func (h projectTodoHost) Store() any                       { return h.s.store() }
func (h projectTodoHost) ManagerID() string                { return h.s.id }
func (h projectTodoHost) TodosChanged(ctx context.Context) { h.s.todosChanged(ctx) }
func (h projectTodoHost) Logf(format string, args ...any)  { h.s.logf(format, args...) }
func (h projectTodoHost) Shown(ctx context.Context, ids []string) (map[string]bool, bool, error) {
	v, err := h.s.todoVerdictsRead(ctx, ids, nil, nil)
	shown, untold := projecttodo.Verdicts(v, todoShown, todoUntold)
	return shown, untold, err
}
func (h projectTodoHost) CompletionBlocked(ctx context.Context, id string) error {
	t, ok := h.s.book().Now(id)
	switch {
	case !ok:
		return db.ErrTodoNotFound
	case t.IsConcern() || t.Supervision != nil || len(t.Agents) > 0 || len(t.Spaces) > 0 || t.PlanID != "" || t.StartError != "":
		return errProjectTodoNotPlain // the mainline's close path has work here the integration does not do
	case h.s.accept.OutsideWaits(id):
		return errOutsideDecisionPending
	}
	if err := h.s.investigationCloseErrorWithProbe(ctx, t, nil, false); err != nil {
		return err
	}
	if blocked, why := lifecycleapi.EvaluateAutoClose(h.s.todoCloseBlockers(t, nil, h.s.taskActivityNow())); blocked {
		return &taskCloseHoldError{todo: id, why: why}
	}
	return h.s.taskCloseSnapshotError(t, h.s.taskActivityNow())
}

var errProjectTodoNotPlain = errors.New("project todo: only a plain to-do is completed by the integration")

// ProjectWriteEffects runs what every published row change does, and returns editTodoChecked's own after-write effects;
// they report a follow-up fulfilled only when it is observed done.
func (h projectTodoHost) ProjectWriteEffects(effects todobook.RowEffects) func(context.Context) map[string]string {
	before, out, doneKeys := effects.Before(), formatOwnedTodo(effects.Out()), effects.DoneKeys()
	effects.SetOut(out)
	h.s.runTodoRowEffects(effects)
	id := out.ID
	return func(ctx context.Context) map[string]string {
		marks := map[string]string{"todo_row_set": "fulfilled", "category_refresh": "fulfilled"}
		h.s.todoRowSet(ctx, doneKeys)
		if before.Title != out.Title || before.Project != out.Project {
			h.s.categoryAfterTodoWrite(ctx, id)
			marks["category_refresh"] = "manual" // it only logs a failure: never taken as done
		}
		if before.DoneAt == nil && out.DoneAt != nil {
			h.s.syncRolePipelineTaskReview(ctx, out, rolepipeline.TaskReviewClosed, "", time.Now().UTC())
			h.s.goRecordTaskOutcome(before, *out.DoneAt) // asynchronous: only started, left manual
			if h.s.hub != nil && h.s.hub.Tell(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(assistantwire.TodoAskCardID(id))}) == nil {
				marks["push_over"] = "fulfilled"
			}
			h.s.clearDriftCheck(id)
			h.s.tasks.turns.ClearPlaceholder(ctx, id, true)
			h.s.askTodoClosed(context.WithoutCancel(ctx), id, out.Title)
			h.s.onTodoWorkspaceReleased(ctx, before, out.StartError == "" && out.DoneBy != db.DoneByCancelled)
			h.s.evaluateTodoAfterDependents(ctx, id)
			h.s.evaluateParentCloseoutForChild(ctx, id)
		}
		return marks
	}
}

var (
	cleanPromptTitle = prompts.CleanPromptTitle
	questionLine     = prompts.QuestionLine
	spaceKey         = db.TodoSpaceKey
	sessionSpaceKey  = db.SessionSpaceKey
	todoErr          = func(w http.ResponseWriter, err error) {
		apierr.WriteNotFoundOrConflict(w, err, db.ErrTodoNotFound, db.ErrTodoCompleted)
	}
)

func copyTodoLocked(t *todobook.Todo) todobook.Todo { return todobook.CopyTodo(t) }

// projectBookRows snapshots selected rows after one unlocked history read and projects the detached copies.
func projectBookRows[R any](ctx context.Context, b *todobook.Book, ids map[string]bool, keep func(*todobook.Todo) bool, project func(todobook.Todo) R, tx ...records.TodoReader) ([]R, error) {
	rows, err := b.ReadSelected(ctx, ids, func(t todobook.Todo) bool {
		return keep == nil || keep(&t)
	}, tx...)
	if err != nil {
		return nil, err
	}
	out := make([]R, 0, len(rows))
	for _, row := range rows {
		out = append(out, project(row))
	}
	return out, nil
}

func markerOwner(store func() wakemarks.Store, logf func(string, ...any)) *wakemarks.Markers {
	m := wakemarks.New(store, logf)
	return &m
}

func (s *Service) book() *todobook.Book {
	if b := s.workBook.Load(); b != nil {
		return b
	}
	s.tasks.bookInit.Lock()
	defer s.tasks.bookInit.Unlock()
	if b := s.workBook.Load(); b != nil {
		return b
	}
	b := todobook.New(s.bookConfig())
	s.bindBookTokens(b, nil)
	s.workBook.Store(b)
	return b
}

// bookConfig is what the to-do book reads of the service: its store, clock, log and the marks kept beside it.
func (s *Service) bookConfig(opts ...func(*todobook.Config)) todobook.Config {
	return todobook.NewConfig(append([]func(*todobook.Config){
		todobook.WithConfigStore(func() any { st, _ := s.store().(todoStore); return st }),
		todobook.WithConfigNow(time.Now),
		todobook.WithConfigLogf(func(format string, args ...any) {
			if s.logf != nil {
				s.logf(format, args...)
			}
		}),
		todobook.WithConfigMarkers(markerOwner(func() wakemarks.Store { return s.store() }, s.logf)),
		todobook.WithConfigOnSupervisionRefreshed(func(ctx context.Context, _ string) { s.todosChanged(ctx) }),
		todobook.WithConfigParts(func() any { return s.store() }),
		todobook.WithConfigDeleted(func(t todobook.Todo) { s.tevents.Gone(&t) }),
		todobook.WithConfigWorkStarted(func(id string) time.Time { return taskWorkAt(s, id) }),
		todobook.WithConfigCancelRework(func(id string) { s.accept.CancelRework(id) }),
	}, opts...)...)
}
