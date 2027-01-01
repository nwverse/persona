package repositorystore

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// SaveTodoDecision is the database's InsertTodoDecision and returns the row as recorded (db.SaveTodoDecision).
func (s *Store) SaveTodoDecision(ctx context.Context, r db.TodoDecisionRow) (db.TodoDecisionRow, bool, error) {
	return db.SaveTodoDecision(ctx, s.DB, r)
}
