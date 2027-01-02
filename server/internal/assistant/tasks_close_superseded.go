package assistant

import (
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func supersededAgent(a todobook.AgentLink) doneTaskAgent {
	return doneTaskAgent{todo: a.TodoID(), machine: a.MachineID(), session: a.SessionID(), doneAt: a.DoneAt(), superseded: true}
}
