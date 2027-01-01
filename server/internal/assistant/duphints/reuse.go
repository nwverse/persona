package duphints

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// ReuseHint is an active agent on an open to-do that may be a reuse target. The root gathers session liveness; this
// package owns the wording shared by task_plan and todo_create.
type ReuseHint struct {
	todoID, todoTitle, machineID, sessionID string
}

// NewReuseHint names one live works-on-it association.
func NewReuseHint(todoID, todoTitle, machineID, sessionID string) ReuseHint {
	return ReuseHint{todoID: todoID, todoTitle: todoTitle, machineID: machineID, sessionID: sessionID}
}

// TodoID is the open to-do the agent works on.
func (h ReuseHint) TodoID() string { return h.todoID }

// TodoTitle is the to-do title used in the hint.
func (h ReuseHint) TodoTitle() string { return h.todoTitle }

// Machine is the computer hosting the agent session.
func (h ReuseHint) Machine() string { return h.machineID }

// Session is the agent session id.
func (h ReuseHint) Session() string { return h.sessionID }

// ReuseKind is the calling answer's wording, not a tool name used as a string discriminator.
type ReuseKind struct{ kind uint8 }

var (
	reusePlan   = ReuseKind{1}
	reuseCreate = ReuseKind{2}
)

// ReusePlan selects the task_plan continuation wording.
func ReusePlan() ReuseKind { return reusePlan }

// ReuseCreate selects the todo_create follow-up wording.
func ReuseCreate() ReuseKind { return reuseCreate }

// ReuseText renders hints as a non-blocking paragraph for a tool answer, with the exact ids the next call needs. ""
// when there is none.
func ReuseText(kind ReuseKind, hints []ReuseHint) string {
	if len(hints) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nAn Agent is already active on related work in this directory. Before starting a new one, check whether the owner's request can go to it (the id is exact, copy it):\n")
	for _, h := range hints {
		fmt.Fprintf(&b, "- to-do %s (%q): agent_send machine=%s session_id=%s", h.todoID, textfmt.Clip(textfmt.OneLine(h.todoTitle), 40), h.machineID, textfmt.Short(h.sessionID))
		switch kind {
		case reusePlan:
			b.WriteString("; once that to-do is closed and its Agent released, task_plan with its todo_id and continues reuses the to-do")
		case reuseCreate:
			b.WriteString("; use task_plan with todo_id to put an Agent on the new to-do, or agent_send for work that belongs on the existing one")
		}
		b.WriteString("\n")
	}
	b.WriteString("Parallel work is still allowed: start the new task anyway and say in why it cannot reuse that Agent. When the Agent has stopped and the follow-up belongs on its still-open to-do, resume that same session with agent_send resume=true and the to-do's todo_id; a task_plan continues run starts a successor Agent on the to-do instead.")
	return b.String()
}
