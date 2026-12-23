package taskapp

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// todoRunStore is a to-do store that keeps each to-do's execution rounds. A store without them has none to read or
// queue: ReadTodoRun and QueueTodoRun answer nil for it.
type todoRunStore interface {
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
	QueueTodoRun(context.Context, string, bool, *db.TodoRun) (db.TodoRun, error)
}

// ReadTodoRun is the to-do's current run.
func ReadTodoRun(ctx context.Context, store any, id string) (*db.TodoRun, error) {
	st, ok := store.(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.ReadTodoRun(ctx, id)
	return &run, err
}

// QueueTodoRun queues the to-do's run, or picks up the one already queued: the run the start belongs to.
func QueueTodoRun(ctx context.Context, store any, id string, restart bool, expected *db.TodoRun) (*db.TodoRun, error) {
	st, ok := store.(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.QueueTodoRun(ctx, id, restart, expected)
	if err != nil {
		return nil, err
	}
	return &run, nil
}
