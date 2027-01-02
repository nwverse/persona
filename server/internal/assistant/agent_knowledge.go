package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var agentKnowledgeToolNames = []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}

// NotesEnabled reports whether dispatched Agents get the owner's working rules; unset is off.
func (v Settings) NotesEnabled() bool { return settings.BoolOn(v.AgentNotesDispatch) }

// Discovery and direct calls both require an open task link.
func (s *Service) agentKnowledgeAllowed(ctx context.Context, machine, session string) bool {
	_, linked := s.taskOf(ctx, s.canonical(machine), session)
	return linked && machine != "" && session != "" && s.knowledge.On(ctx)
}

func (s *Service) agentKnowledgeDestination(ctx context.Context, machine string) bool {
	// Current hubs have one fleet. Older peers can still name legacy work destinations.
	return machine != "" && s.knowledge.On(ctx) && !s.machinePending(ctx, machine) &&
		!slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) withAgentNotes(ctx context.Context, m Device, cwd, todoID string, named []string, prompt string) string {
	todo, _ := s.book().Now(todoID)
	if !s.agentKnowledgeDestination(ctx, m.ID) || !knowledge.AllowOwnerContext(false, s.visitorTodo(ctx, todoID), []string{todo.Origin}, func(c string) (bool, bool) { return s.notOwnerSession(ctx, "", c) }) {
		return prompt
	}
	return s.knowledge.AppendAgentNotes(ctx, m, cwd, todo.Project, named, settings.AgentNotesDispatchBudget(s.settings(ctx).AgentNotesDispatchBytes), repoLookup, prompt)
}

func (s *Service) planTaskForTodo(ctx context.Context, t todobook.Todo, confirmed *PlanTask) *PlanTask {
	plans, _ := s.planAssignmentCandidates(ctx, t.ID)
	return agentdelivery.ResolvePlanTask(confirmed, plans, func(p *TaskPlan) (PlanTask, time.Time, time.Time, bool) {
		if p != nil && planIsStarted(p) {
			if j := slices.IndexFunc(p.Tasks, func(pt PlanTask) bool { return pt.TodoID == t.ID }); j >= 0 {
				return p.Tasks[j], p.UpdatedAt, p.CreatedAt, true
			}
		}
		return PlanTask{}, time.Time{}, time.Time{}, false
	}, func() (PlanTask, bool) {
		if p, i, err := s.findPlanAssignment(ctx, t, nil); err == nil && p != nil && i >= 0 && i < len(p.Tasks) {
			return p.Tasks[i], true
		}
		return PlanTask{}, false
	})
}
func (s *Service) todoAllowsOwnerContext(ctx context.Context, todo todobook.Todo, planTask *PlanTask, extraConvs ...string) bool {
	convs := append([]string{todo.Origin, todobook.SupervisorOf(todo)}, extraConvs...)
	_, guest := s.taskOriginAndGuestFor(ctx, planTask, convs...)
	if planTask != nil {
		convs = append(convs, planTask.Origin, planTask.Supervisor)
	}
	return knowledge.AllowOwnerContext(guest, s.visitorTodo(ctx, todo.ID), convs, func(c string) (bool, bool) { return s.notOwnerSession(ctx, "", c) })
}
func (s *Service) withTodoAgentNotes(ctx context.Context, m Device, cwd, todoID string, planTask *PlanTask, reopen *todobook.Todo, prompt string) string {
	todo, ok := s.book().Now(todoID)
	if !s.settings(ctx).NotesEnabled() || !ok || todo.Origin == "" || (todo.DoneAt != nil && (reopen == nil || reopen.ID != todo.ID || !todobook.HubClosedTask(reopen) || !todobook.HubClosedTask(&todo) || !sameInstant(*todo.DoneAt, *reopen.DoneAt))) || !s.todoAllowsOwnerContext(ctx, todo, planTask) {
		return prompt
	}
	return s.withAgentNotes(ctx, m, cwd, todo.ID, agentdelivery.CopyOrZero(planTask).AgentNotes, prompt)
}
func (s *Service) taskHandoffBackground(ctx context.Context, machine, cwd string, t *PlanTask, slim, carryContext, includeDecisions bool) (string, []string, assembled, func()) {
	var repoPaths []string
	if t.usesPreparedWorkspace() {
		for _, r := range t.WorkspaceResolved.Repositories {
			repoPaths = append(repoPaths, r.AbsolutePath)
		}
		repoPaths = knowledge.ExtraRepoPaths(cwd, repoPaths)
	}
	if !carryContext {
		return "", repoPaths, assembled{}, nil
	}
	dir, carried := s.taskDirectionOf(ctx, t), assembled{}
	bg, hasMem := knowledge.BuildTaskBackground(repoPaths, t.ProjectMemoryMode, t.SkipProjectMemory, slim, true, includeDecisions,
		func(sIdx bool) string {
			return s.projectHandoffContextForTodoMode(ctx, machine, cwd, dir, s.todoForPlanContext(t), sIdx)
		},
		func(p string, sIdx bool) string {
			return s.projectHandoffContextForTodoMode(ctx, machine, p, dir, todobook.Todo{}, sIdx)
		},
		func() string { return s.todoHandoffDecisionsContext(ctx, t.TodoID) },
		func() string { carried = s.handOffMemory(ctx, *t, machine); return carried.dispatch.Slot() },
	)
	if !hasMem {
		return bg, repoPaths, carried, nil
	}
	noteCtx, sup, todoID := context.WithoutCancel(ctx), t.Supervisor, t.TodoID
	return bg, repoPaths, carried, func() { s.noteHandOffMemory(noteCtx, sup, todoID, carried) }
}

func (s *Service) workerMemoryEnabled(ctx context.Context) bool {
	reader, ok := any(s.ext).(interface{ PrimaryMemoryConfigured() bool })
	return ok && settings.BoolOn(s.settings(ctx).AgentMemorySearch) && reader.PrimaryMemoryConfigured()
}

func (s *Service) agentMemorySearch(machine, session string) knowledge.MemorySearch {
	return kbtools.NewWithSync(kbToolsHost{s}, s.ext, kbtools.WithSessionPlaces(s.memorySessionPlaces), kbtools.WithWorkerOwnerMain(func(ctx context.Context) bool { return settings.BoolOn(s.settings(ctx).AgentMemoryOwnerMain) }, func(ctx context.Context, id string) bool { return isFormerMain(s.settings(ctx), id) }), kbtools.WithWorkerCrossProjectSearch(func(ctx context.Context) bool { return settings.BoolOn(s.settings(ctx).AgentMemoryCrossProject) })).WorkerSearch(func(ctx context.Context) (string, string) {
		cfg := s.settings(ctx)
		if !settings.BoolOn(cfg.AgentMemorySearch) || !s.agentKnowledgeDestination(ctx, machine) || !s.canReadPersonalMemory(ctx, machine, session) {
			return "", ""
		}
		t, linked := s.taskOf(ctx, s.canonical(machine), session)
		worker, known := s.origins().Of(ctx, session)
		if !linked || !known || worker.Visitor() ||
			t.DoneAt != nil || t.CancelledAt != nil || t.AgentAborted(s.canonical(machine), session) || t.InboxItem != "" {
			return "", ""
		}
		origin, known := s.origins().Of(ctx, t.Origin)
		owner := !origin.Noted() && t.Origin == cfg.Main || origin.Noted() && !origin.Visitor() && slices.Contains([]string{conversationhistory.OriginUser, conversationhistory.OriginChannel}, origin.Kind())
		if !known || !owner || s.visitorTodo(ctx, t.ID) != "" || s.outwardReader(ctx, machine, t.Origin) {
			return "", ""
		}
		space, known := s.callerSpaceKnown(ctx, machine, session, true)
		source := s.conversationSpaces(ctx, []string{t.Origin})[t.Origin]
		if !known || space != "" || !source.known || source.space != "" {
			return "", ""
		}
		return t.ID, t.Project
	}, s.logf)
}
