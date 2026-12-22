package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var agentKnowledgeToolNames = []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}

// NotesEnabled reports whether dispatched Agents get the owner's working rules; unset is off.
func (v Settings) NotesEnabled() bool { return settings.BoolOn(v.AgentNotesDispatch) }

// NotesBudget is the full-text budget for those rules; unset or out of range is 8 KiB.
func (v Settings) NotesBudget() int {
	return settings.AgentNotesDispatchBudget(v.AgentNotesDispatchBytes)
}

func isPrivateKnowledgeTool(name string) bool {
	return knowledge.IsFolderTool(name) || slices.Contains(agentKnowledgeToolNames, name)
}

func (s *Service) agentKnowledgeAllowed(ctx context.Context, machine, session string) bool {
	task, linked := s.taskOf(ctx, s.canonical(machine), session)
	_, guest, err := s.guestOf(ctx, machine, session)
	return entrysources.WorkerKnowledgeAllowed(machine, session, s.knowledge.On(ctx), s.agentKnowledgeDestination(ctx, machine), s.agentCallerSpace(ctx, machine, session), linked, linked && s.todoPolicyBlocked(ctx, machine, task), err == nil && !guest)
}

func (s *Service) agentKnowledgeDestination(ctx context.Context, machine string) bool {
	return machine != "" && s.knowledge.On(ctx) && !s.machinePending(ctx, machine) &&
		!slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) agentNotesForHandoff(ctx context.Context, t PlanTask, machine string) entrysources.RecallAgentNotes {
	if s.knowledge == nil || !s.settings(ctx).NotesEnabled() || !s.agentKnowledgeDestination(ctx, machine) || s.visitorTodo(ctx, t.TodoID) != "" {
		return entrysources.RecallAgentNotes{}
	}
	todo, _ := s.todoNow(t.TodoID)
	if t.TodoID != "" && (todo.Origin == "" || todo.DoneAt != nil || s.todoPolicyBlocked(ctx, machine, todo)) {
		return entrysources.RecallAgentNotes{}
	}
	m, _ := s.device(ctx, machine)
	if m.ID == "" {
		m = Device{ID: machine}
	}
	if t.Project == "" {
		t.Project = todo.Project
	}
	return s.knowledge.AgentNotesForDispatch(ctx, m, t.Cwd, t.Project, t.AgentNotes, s.settings(ctx).NotesBudget(), repoLookup)
}
