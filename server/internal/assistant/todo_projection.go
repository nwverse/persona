package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/queuedplans"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// The To-dos view (#10226) is worked out by todo/readmodel from the pure rules of todo/projection. This file wires it
// in: what one read is answered with (todoReadRequest), and the facts only the assistant knows (todoReadHost).

// todoReads reads the to-dos for the apps. A reader keeps nothing between reads, so each read makes its own.
func (s *Service) todoReads() *readmodel.Reader {
	states, _ := s.store().(records.TodoStateReader)
	lifecycle, _ := s.store().(overviewdigest.LifecycleReader)
	return readmodel.New(s.book(), &s.viewBook, &s.revision, &s.tbriefs, &s.orphans, states, lifecycle, s.todoBlockerDB(), todoReadHost{s})
}

// todoReadAudience is who a read answers: their language, and whether an extension reads.
func (s *Service) todoReadAudience(ctx context.Context) readmodel.Request {
	_, extension := ctx.Value(extensionReaderKey{}).(extensionGrant)
	return readmodel.Request{Lang: s.lang(ctx), Extension: extension}
}

// todoReadRequest is what one read under cfg is answered with. A kept list is read again when the personal checklist
// is switched on or off.
func (s *Service) todoReadRequest(ctx context.Context, cfg Settings) readmodel.Request {
	req := s.todoReadAudience(ctx)
	req.Prefs, req.Zone, req.DeliveryGate, req.Manager = todoRevisionPrefsOf(cfg), cfg.Zone.Location(), cfg.Delivery.Gate(), s.taskManagerID()
	checklist := func(ctx context.Context) bool { return s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) }
	req.Checklist = checklist(ctx) // without a checklist Tasks also lists personal items
	observeTodoListInput(ctx, req.Checklist, checklist)
	req.WithoutRuns = ctx.Value(workspaceHistoryKey{}) == true
	return req
}

// todoReadHost is what the read model asks the assistant (readmodel.Host).
type todoReadHost struct{ s *Service }

func (h todoReadHost) EnsureLoaded(ctx context.Context) error { return h.s.ensureTodosLoaded(ctx) }

func (h todoReadHost) FormatOwned(t todobook.Todo) todobook.Todo { return formatOwnedTodo(t) }

func (h todoReadHost) Asks(ctx context.Context, zone *time.Location, ids map[string]bool) map[string]readmodel.TodoAsk {
	return h.s.todoAsksInZone(ctx, zone, ids)
}

func (h todoReadHost) DecisionReviews(ctx context.Context, rows []readmodel.ListedTodo) error {
	return h.s.listDecisionReviews(ctx, rows)
}

func (h todoReadHost) Briefs(ctx context.Context, rows []readmodel.ListedTodo, history map[string]todobook.Todo, ids map[string]bool) (err error) {
	links := h.s.briefLinksWith(history) // every lineage below is read from these, not from all the links each time
	if links.batch, err = h.s.tbriefs.Batch(ctx, h.s, links.Of(), ids); err != nil {
		return err
	}
	for i := range rows {
		rows[i].Todo = h.s.withBriefFrom(rows[i].Todo, links)
	}
	return nil
}

func (h todoReadHost) ResultReport(ctx context.Context, t todobook.Todo) *assistantwire.TaskResultReport {
	return h.s.taskResultReport(ctx, t)
}

func (h todoReadHost) IsLeader(ctx context.Context, id string) bool {
	return h.s.supervisionRoleOf(ctx, id).IsLeader()
}

func (h todoReadHost) Plans(ctx context.Context, ids []string) (map[string]*readmodel.Plan, error) {
	plans, err := h.s.planReads().byID(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*readmodel.Plan, len(plans))
	for id, p := range plans {
		if p == nil {
			continue
		}
		items := make([]readmodel.PlanItem, len(p.Tasks))
		for i := range p.Tasks {
			items[i] = planItemOf(&p.Tasks[i])
		}
		out[id] = readmodel.NewPlan(p.State == planStarted, items)
	}
	return out, nil
}

func planItemOf(t *PlanTask) readmodel.PlanItem {
	item := readmodel.NewPlanItem(t.TodoID, t.RequestGate, t.After).StartedByOwner(t.OwnerStarted).DueByEstimate(t.DueSource == dueAuto)
	if q := t.Queue; q != nil {
		item = item.Waiting(q.Reason, q.QueuedAt, q.Claimed, t.reconnectQueued())
	}
	return item
}

// Queued shares display-only queued-plan reads within one round; dispatch and CAS keep fresh reads.
func (h todoReadHost) Queued(ctx context.Context, todo todobook.Todo, bounded bool, ids []string, key string) (*readmodel.PlanItem, error) {
	s := h.s
	if bounded {
		_, batch := s.store().(interface {
			TaskPlansQueuedForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
		})
		if todo.PlanID != "" || !batch {
			task, err := roundread.Do(ctx, "todo-plan:"+todo.ID, func() (PlanTask, error) { return s.readinessPlan(ctx, todo) })
			item := planItemOf(&task)
			return &item, err
		}
	}
	tasks, err := roundread.Do(ctx, cmp.Or(key, queuedplans.ReadKey(bounded, ids)), func() (map[string]*PlanTask, error) {
		if bounded {
			return s.queuedTodoTasksForIDs(ctx, ids)
		}
		return s.queuedTodoTasks(ctx)
	})
	if task := tasks[todo.ID]; task != nil {
		item := planItemOf(task)
		return &item, err
	}
	return nil, err
}

func (h todoReadHost) RequestBlockers(ctx context.Context, piece, root string, after []string, saved taskapp.SavedPrerequisites) []string {
	return h.s.requestBlockersOf(ctx, PlanTask{TodoID: piece, RequestGate: root, After: after}, saved)
}

func (h todoReadHost) Accepted(ctx context.Context, dep todobook.Todo, root string) bool {
	if root == "" {
		return todoPrerequisiteAccepted(dep)
	}
	return h.s.requestPrerequisiteAccepted(ctx, dep, root)
}

func (h todoReadHost) FallbackAfter(ctx context.Context, todo todobook.Todo, root string, after []string) ([]string, error) {
	waits, err := h.s.evaluateTodoAfter(ctx, todo, PlanTask{RequestGate: root, After: after})
	return waits.after, err
}

func (h todoReadHost) Repositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	return h.s.openTodoRepositories(ctx, ids)
}

func (h todoReadHost) RuntimeFacts(ctx context.Context, rows []readmodel.ListedTodo) []readmodel.RuntimeFact {
	s, out := h.s, make([]readmodel.RuntimeFact, len(rows))
	starting := todolist.ObserveInFlight(ctx, rows, func(r readmodel.ListedTodo) (string, bool) { return r.ID, r.DoneAt == nil && !r.Cancelled() }, s.taskStartInFlight)
	for i := range rows {
		t, f := &rows[i], &out[i]
		f.Agents, f.StartInFlight = s.taskRunLinks(ctx, t.Agents), starting[t.ID]
		f.OutsideDecisionPending = s.outsideDecisionPending(ctx, t.Todo)
		if t.DoneAt != nil && t.StartError == "" || !todobook.HasParkInteractionLink(t.Supervision) {
			continue
		}
		if e := t.Supervision.Parked.Evidence; e.NextActor == "owner" {
			if ix, ok := s.pendingIx(e.InteractionID); ok && !ix.Delegating && !s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
				ix.Private = ix.Private || identity.InSpace(ix.Cwd)
				f.ParkedCard = &ix
			}
		}
	}
	return out
}

// outsideDecisionPending says whether something outside waits for the owner's answer on listed, which keeps it open.
func (s *Service) outsideDecisionPending(ctx context.Context, listed todobook.Todo) bool {
	if listed.Historical != nil && listed.ClosedForGood() {
		return false
	}
	live, ok := s.book().Now(listed.ID)
	if !ok {
		live = listed
	}
	return !live.ClosedForGood() && !lifecycleapi.HasOwnerOutsideWithdraw(ctx) && s.accept.OutsideWaits(live.ID)
}

func (h todoReadHost) Pipelines(ctx context.Context, rows []readmodel.ListedTodo, facts []projection.Facts, runs readmodel.RunInputs, superseded map[string][2]string, now time.Time) error {
	return h.s.projectRolePipelines(ctx, rows, facts, runs, superseded, now)
}

func (h todoReadHost) Shown(ctx context.Context, ids []string) map[string]bool {
	verdicts := h.s.todoVerdicts(ctx, ids, nil, nil)
	shown := make(map[string]bool, len(verdicts))
	for id, verdict := range verdicts {
		shown[id] = verdict == todoShown
	}
	return shown
}

func (h todoReadHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// populatePlanPrerequisites gives each task of cp what it waits for. cp's tasks are copied before the first change
// unless *copied says they are its own already.
func (s *Service) populatePlanPrerequisites(ctx context.Context, cp *TaskPlan, copied *bool) {
	if cp == nil || len(cp.Tasks) == 0 {
		return
	}
	tasks, ids, gates := make([]todobook.PrerequisiteTask, len(cp.Tasks)), make([]string, len(cp.Tasks)), make([]string, len(cp.Tasks))
	for i := range cp.Tasks {
		task := &cp.Tasks[i]
		ids[i], gates[i] = task.TodoID, task.RequestGate
		tasks[i] = todobook.NewPrerequisiteTask(task.TodoID, task.ReuseTodo, task.Title, task.ReservedTodoID).WithAfter(task.After)
		if q := task.Queue; q != nil && (q.Key == blockerWaitQueueKey || q.Key == requestGateKey) {
			tasks[i] = tasks[i].WithQueue(q.Blockers, q.Key == requestGateKey)
		}
	}
	for i, waits := range s.todoReads().PlanPrerequisites(ctx, tasks, ids, gates, s.todoReadAudience(ctx)) {
		if len(waits) > 0 {
			if !*copied {
				cp.Tasks, *copied = slices.Clone(cp.Tasks), true
			}
			cp.Tasks[i].Prerequisites = waits
		}
	}
}

// RunInputs reads only the requested runs, each computer asked once.
func (h todoReadHost) RunInputs(ctx context.Context, want map[string]map[string]bool) readmodel.RunInputs {
	s, inputs := h.s, readmodel.RunInputs{Sessions: map[[2]string]proto.Session{}, Failed: map[string]bool{}}
	var remote map[string][]proto.Session
	if !s.fleetOn() {
		remote = s.todoListResponses.sessions.Lists(ctx, want, s.sessionsMuted)
	}
	for machine, ids := range want {
		if ctx.Err() != nil {
			rejectTodoListCache(ctx)
			return readmodel.RunInputs{}
		}
		list, ok := remote[machine]
		if remote == nil {
			var err error
			list, err = s.todoRunSessions(ctx, machine, ids)
			ok = err == nil
		} else if ok {
			list = s.deletionRows(ctx, machine, list, false)
		}
		if !ok {
			rejectTodoListCache(ctx)
			inputs.Failed[machine] = true
			continue
		}
		for _, session := range list {
			session.MachineID = machine
			inputs.Sessions[[2]string{machine, session.SessionID}] = session
		}
	}
	inputs.Cards = s.todoRunCards(want)
	if ctx.Err() != nil {
		rejectTodoListCache(ctx)
		return readmodel.RunInputs{}
	}
	return inputs
}

// todoRunCards are the pending cards of the sessions in want (by computer, the session ids), by computer and
// session, oldest first. A card of a space's conversation is marked Private on this copy, as the hub's push treats it
// (hub/push_payload.go askQuestion), so the view lets neither be answered from a row or a lock screen.
func (s *Service) todoRunCards(want map[string]map[string]bool) map[[2]string][]proto.Interaction {
	if len(want) == 0 {
		return nil
	}
	cards := s.pendingOf(want)
	for _, l := range cards {
		for i := range l {
			l[i].Private = l[i].Private || identity.InSpace(l[i].Cwd)
			l[i] = s.outgoing(l[i])
		}
		slices.SortFunc(l, func(a, b proto.Interaction) int {
			if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	return cards
}

func (s *Service) taskVisibility() fleetinventory.TaskVisibility {
	return fleetinventory.NewTaskVisibility(s.agentDirs, s.agentArchives.Published(), s.archives().Lookup)
}

func (s *Service) taskRunLinks(ctx context.Context, links []todobook.TodoAgent) []todobook.TodoAgent {
	return fleetinventory.VisibleTitles(ctx, s.taskVisibility(), links, func(a *todobook.TodoAgent) (string, string, *string) {
		return a.MachineID, a.SessionID, &a.Title
	})
}

// todoRunSessions reads only the requested runs, including archive-only ones.
func (s *Service) todoRunSessions(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
	if err := ctx.Err(); err != nil {
		rejectTodoListCache(ctx)
		return nil, err
	}
	if !s.fleetOn() || machine == DeviceAll {
		list, err := s.sessions(ctx, machine)
		return s.taskVisibility().Select(machine, want, list, err)
	}
	m, ok := s.fleetMachineByID(machine, false)
	if !ok {
		return nil, ErrNoDevice
	}
	mark := s.archives().Mark()
	rows, _ := s.nodeSessionsWhere(m.ID, func(c *proto.Session) bool { return want[c.SessionID] })
	list, err := s.archives().Listed(ctx, m.ID, s.decorateInventory(m.ID, rows, false), mark)
	list, err = s.taskVisibility().Complete(ctx, m.ID, want, list, err, s.logf)
	if err != nil {
		return nil, err
	}
	return s.deletionRows(ctx, machine, list, false), nil
}

// todoPlaces are the list's places, each project's titled by the knowledge base (todoProjectTitles).
func (s *Service) todoPlaces(ctx context.Context, p readmodel.TodoProjection) assistantwire.TodoPlaces {
	return projection.Places(p.Facts, p.Views, s.todoProjectTitles(ctx, p.Facts))
}

// todoProjectTitles are the titles of the live projects the to-dos are in, by slug, as ownProject finds them; a
// project it does not find, or a knowledge base that cannot be read, leaves the place titled by its slug.
func (s *Service) todoProjectTitles(ctx context.Context, facts []projection.Facts) map[string]string {
	projects := projection.ProjectSlugs(facts)
	titles := s.todoProjectTitleMap(ctx, projects)
	if len(projects) != 0 {
		observeTodoListInput(ctx, titles, func(ctx context.Context) map[string]string { return s.todoProjectTitleMap(ctx, projects) })
	}
	return titles
}

func (s *Service) todoProjectTitleMap(ctx context.Context, projects map[string]bool) map[string]string {
	if len(projects) == 0 {
		return nil
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	lookup := e.ProjectLookup()
	for project := range projects {
		if p := lookup.Find(project); p != nil && p.Live() && p.Status != "ignored" && p.Name != "" {
			out[project] = p.Name
		}
	}
	return out
}
