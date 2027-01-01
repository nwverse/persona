package assistant

import (
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func (b *todoBook) supersededAgents() []todobook.AgentLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.DoneSupersededAgents(b.todos, b.activeBySession)
}

func (b *todoBook) supersededLinkCurrent(link todobook.AgentLink) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.SupersededLinkCurrent(b.todos, b.activeBySession, link)
}

func supersededAgent(a todobook.AgentLink) doneTaskAgent {
	return doneTaskAgent{todo: a.TodoID(), machine: a.MachineID(), session: a.SessionID(), doneAt: a.DoneAt(), superseded: true}
}
