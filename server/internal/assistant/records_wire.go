package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The task record tools' side of the root package (internal/assistant/task/records): the component and its Host, and
// the root's names for the tools that task_tools.go, which #19908's lane owns, and the root's tests call.

// taskRecordsOf is the Service's record tools (internal/assistant/task/records). They hold no state, so each use makes
// them on the Service, a Service a test builds as a literal too, and the move adds no field; it is no Service method,
// so the move adds none either.
func taskRecordsOf(s *Service) *records.Component {
	return records.New(
		recordsHost{s, s},
		records.WithLinks(taskapp.NewLinks(s)),
		records.WithOutboundGate(func() records.OutboundConfirmer { return s.outboundGate() }),
	)
}

func (s *Service) toolTaskGates(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return taskRecordsOf(s).GatesTool(ctx, machine, self, args)
}

func (s *Service) toolTaskLinks(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return taskRecordsOf(s).LinksTool(ctx, machine, self, args)
}

func (s *Service) toolTaskDecisions(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return taskRecordsOf(s).DecisionsTool(ctx, machine, self, args)
}

func (s *Service) toolTaskExternalRun(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return taskRecordsOf(s).ExternalRunTool(ctx, machine, self, args)
}

// recordsHost is the record tools' Host: the Service it forwards to, held in a field (platform_host.go says why).
type recordsHost struct {
	platform.Base
	s *Service
}

var _ records.Host = recordsHost{}

func (h recordsHost) ToolTask(ctx context.Context, id assistantwire.TaskID) (taskID, title string, closed bool, err error) {
	task, err := h.s.taskToolTodo(ctx, id)
	return task.ID, task.Title, task.DoneAt != nil || task.Cancelled(), err
}

func (h recordsHost) TaskGates(ctx context.Context, id string) ([]assistantwire.TaskGateRecord, error) {
	return h.s.readTaskGates(ctx, id)
}

func (h recordsHost) AddTaskGate(ctx context.Context, id string, in assistantwire.TaskGateInput) (assistantwire.TaskGateRecord, error) {
	row, err := h.s.addTaskGate(ctx, id, in)
	if err != nil {
		return assistantwire.TaskGateRecord{}, err
	}
	if row == nil {
		return assistantwire.TaskGateRecord{}, errTodosUnavailable
	}
	return gates.Record(*row), nil
}

func (h recordsHost) FinishTaskGate(ctx context.Context, id, blocker string, satisfied bool) error {
	return h.s.finishTodoBlocker(ctx, id, blocker, satisfied)
}

func (h recordsHost) SaveTaskDecision(ctx context.Context, row db.TodoDecisionRow) (bool, error) {
	st := h.s.todoDB()
	if st == nil {
		return false, errNoDecisionStore
	}
	return h.s.saveTodoDecision(ctx, st, row)
}

func (h recordsHost) PutTaskExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, mode string) (assistantwire.TaskWritten, bool, error) {
	task, changed, err := h.s.putTodoExternalRun(ctx, id, run, mode)
	return h.s.taskWritten(task), changed, err
}

func (h recordsHost) ClearTaskExternalRun(ctx context.Context, id string) (assistantwire.TaskWritten, bool, error) {
	task, changed, err := h.s.clearTodoExternalRun(ctx, id)
	return h.s.taskWritten(task), changed, err
}
