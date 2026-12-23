package taskapp

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// SavedBlockers are the saved prerequisites of these to-dos in any state, oldest first, read in one statement. A to-do
// with none has an entry too; after a failed read, and without a store, there are no entries at all.
func SavedBlockers(ctx context.Context, st interface {
	ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error)
}, todos []string) map[string][]db.TodoBlockerRow {
	if st == nil || len(todos) == 0 {
		return nil
	}
	rows, err := st.ListTodoReadinessBlockers(ctx, todos)
	if err != nil {
		return nil
	}
	of := make(map[string][]db.TodoBlockerRow, len(todos))
	for _, id := range todos {
		of[id] = nil
	}
	for _, row := range rows {
		of[row.TodoID] = append(of[row.TodoID], row)
	}
	return of
}

// LegacyPrerequisites are the to-dos that rows say to wait for in the older way (after), but for the cancelled ones.
func LegacyPrerequisites(rows []db.TodoBlockerRow) []string {
	var ids []string
	for _, edge := range rows {
		if edge.LegacyAfter && edge.State != db.TodoBlockerStateCancelled {
			ids = append(ids, edge.TargetRef)
		}
	}
	return ids
}
