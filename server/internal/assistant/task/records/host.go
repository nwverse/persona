// Package records is the Core Task's record tools: the MCP tools through which a conversation reads and changes a
// task's records, its gates (task_gates), its links (task_links), its decisions (task_decisions) and its external run
// (task_external_run), with their argument checks, the owner's confirmation before a change, and their replies
// (docs/assistant/todos.md). It moved out of the root package as one component (docs/server/architecture.md "The
// assistant root package"; step 1 of the plan on #19908): it reaches the to-do book, the gates and decision persistence
// through its Host, and its independent collaborators (links and outbound confirmation) via construction options.
//
//persona:layer application
package records

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// OutboundConfirmer asks the owner on the phone before a tool write leaves a privacy boundary (*outboundonce.Gate).
type OutboundConfirmer interface {
	Confirm(ctx context.Context, machine, self, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error)
}

// LinkService reads and writes a task's links (satisfied by taskapp.Links).
type LinkService interface {
	List(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error)
	Save(ctx context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error)
	Delete(ctx context.Context, taskID, linkID string) error
}

// Option configures direct collaborators on Component at construction time.
type Option func(*Component)

// WithLinks wires the task link collaborator directly (taskapp.Links). Omitting it or passing nil fails closed on
// task_links reads and writes without panicking.
func WithLinks(links LinkService) Option {
	return func(c *Component) { c.links = links }
}

// WithOutboundGate wires the outbound confirmation gate directly (Service.outboundGate returning *outboundonce.Gate).
// Omitting it, passing nil, or returning nil fails closed on every write tool without panicking.
func WithOutboundGate(gate func() OutboundConfirmer) Option {
	return func(c *Component) { c.outbound = gate }
}

// Host is what the record tools take from the rest of the assistant: the platform's base, and the narrow task, gate,
// decision-save, and external-run operations the root's records_wire.go implements (docs/server/architecture.md "The
// assistant root package").
type Host interface {
	platform.Base

	// ToolTask is the task a tool's arguments name (Service.taskToolTodo): its id, its title, and whether it is closed
	// (done or cancelled); db.ErrTodoNotFound when there is none.
	ToolTask(ctx context.Context, id assistantwire.TaskID) (taskID, title string, closed bool, err error)

	// TaskGates are task id's gates as the task's details list them (Service.readTaskGates).
	TaskGates(ctx context.Context, id string) ([]assistantwire.TaskGateRecord, error)
	// AddTaskGate adds a gate to task id (Service.addTaskGate) and answers it as TaskGates lists it.
	AddTaskGate(ctx context.Context, id string, in assistantwire.TaskGateInput) (assistantwire.TaskGateRecord, error)
	// FinishTaskGate ends task id's gate blocker: removes it, or marks it satisfied by hand when satisfied
	// (Service.finishTodoBlocker).
	FinishTaskGate(ctx context.Context, id, blocker string, satisfied bool) error

	// SaveTaskDecision keeps row in the store and tells the apps (Service.saveTodoDecision); false when it was kept
	// already, and errNoDecisionStore when the store is gone by then.
	SaveTaskDecision(ctx context.Context, row db.TodoDecisionRow) (bool, error)

	// PutTaskExternalRun links or updates (mode) task id's external run (Service.putTodoExternalRun), and answers the
	// task as written and whether it changed.
	PutTaskExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, mode string) (assistantwire.TaskWritten, bool, error)
	// ClearTaskExternalRun unlinks task id's external run (Service.clearTodoExternalRun), and answers the task as
	// written and whether it changed.
	ClearTaskExternalRun(ctx context.Context, id string) (assistantwire.TaskWritten, bool, error)
}

// Component is the record tools on a Host. It holds no state of its own: the records are the to-do book's and the
// store's, read and written through the Host and its direct collaborators at each call.
type Component struct {
	host     Host
	links    LinkService
	outbound func() OutboundConfirmer
}

// New is the record tools on h with optional direct collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
