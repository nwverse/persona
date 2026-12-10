package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The root's side of the task record tools (task_tool_records.go: task_gates, task_links, task_decisions and
// task_external_run): what they ask of the to-do book, the gates, the decisions store and the outbound confirmation,
// narrowed to the values they read.

// toolTask is the task a record tool's arguments name (taskToolTodo): its id, its title, and whether it is closed
// (done or cancelled).
func (s *Service) toolTask(ctx context.Context, id assistantwire.TaskID) (taskID, title string, closed bool, err error) {
	task, err := s.taskToolTodo(ctx, id)
	return task.ID, task.Title, task.DoneAt != nil || task.Cancelled(), err
}

// confirmToolWrite asks the owner to allow a record tool's change of the task titled title (confirmOutbound); when it
// is not allowed, refusal is what the conversation is told (todoNotAllowed).
func (s *Service) confirmToolWrite(ctx context.Context, machine, self, tool, title string, args json.RawMessage) (refusal string, ok bool, err error) {
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, tool, string(args), title, args); err != nil || !ok {
		refusal, err := todoNotAllowed(outcome, err)
		return refusal, false, err
	}
	return "", true, nil
}

// outwardCall says whether ctx is that of a tool call from a conversation that writes to other people
// (isOutwardReader).
func (s *Service) outwardCall(ctx context.Context) bool { return isOutwardReader(ctx) }

// addTaskGateRecord adds a gate to task id and answers it as the task's gates list it.
func (s *Service) addTaskGateRecord(ctx context.Context, id string, in assistantwire.TaskGateInput) (assistantwire.TaskGateRecord, error) {
	row, err := s.addTaskGate(ctx, id, in)
	if err != nil {
		return assistantwire.TaskGateRecord{}, err
	}
	if row == nil {
		return assistantwire.TaskGateRecord{}, errTodosUnavailable
	}
	return taskGateRecord(*row), nil
}

// decisionStoreMissing is errNoDecisionStore when the hub's database does not keep the tasks' decisions, else nil.
func (s *Service) decisionStoreMissing() error {
	if s.todoDB() == nil {
		return errNoDecisionStore
	}
	return nil
}

// taskDecisions are task id's decisions in the store; the settled ones too when all.
func (s *Service) taskDecisions(ctx context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
	return s.todoDB().ListTodoDecisions(ctx, id, all)
}

// newTaskDecision is the outcome a conversation records on task id, as the store keeps it.
func (s *Service) newTaskDecision(id, question, choice, reason, machine, self string) db.TodoDecisionRow {
	return db.TodoDecisionRow{
		ID: "dec_" + randomHex(8), TodoID: id, Question: decisionText(question), Choice: decisionText(choice),
		Reason: decisionText(reason), Source: db.DecisionOutcome, SourceMachine: machine, SourceSession: self, CreatedAt: decisionNow(),
	}
}

// saveTaskDecision keeps row in the store (saveTodoDecision); false when it was kept already.
func (s *Service) saveTaskDecision(ctx context.Context, row db.TodoDecisionRow) (bool, error) {
	return s.saveTodoDecision(ctx, s.todoDB(), row)
}

// clearTaskExternalRun unlinks task id's external run, and answers the task as written.
func (s *Service) clearTaskExternalRun(ctx context.Context, id string) (assistantwire.TaskWritten, bool, error) {
	task, changed, err := s.clearTodoExternalRun(ctx, id)
	return s.taskWritten(task), changed, err
}

// putTaskExternalRun links or updates (mode) task id's external run, and answers the task as written.
func (s *Service) putTaskExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, mode string) (assistantwire.TaskWritten, bool, error) {
	task, changed, err := s.putTodoExternalRun(ctx, id, run, mode)
	return s.taskWritten(task), changed, err
}
