package taskapp

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/db"
)

func pieceBlockersRead(todo string) string { return "piece-blockers:" + todo }

// ReadPieceBlockers reads the saved prerequisites of these to-dos in one statement into ctx's round of reads, where
// PieceBlockers finds them. A read that fails puts nothing there: each to-do's is then read, and fails, on its own.
func ReadPieceBlockers(ctx context.Context, st interface {
	ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error)
}, todos []string) {
	if len(todos) == 0 {
		return
	}
	rows, err := st.ListTodoReadinessBlockers(ctx, todos)
	if err != nil {
		return
	}
	of := make(map[string][]db.TodoBlockerRow, len(todos))
	for _, row := range rows {
		of[row.TodoID] = append(of[row.TodoID], row)
	}
	for _, id := range todos {
		roundread.Keep(ctx, pieceBlockersRead(id), of[id])
	}
}

// PieceBlockers are the saved prerequisites of a to-do, in any state, oldest first.
func PieceBlockers(ctx context.Context, st interface {
	ListTodoBlockersByTodo(ctx context.Context, todoID string) ([]db.TodoBlockerRow, error)
}, todo string) ([]db.TodoBlockerRow, error) {
	return roundread.Do(ctx, pieceBlockersRead(todo), func() ([]db.TodoBlockerRow, error) { return st.ListTodoBlockersByTodo(ctx, todo) })
}
