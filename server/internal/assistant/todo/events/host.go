package events

import (
	"context"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is the root assistant's view of the outbox. It never returns the Service, a ports bag, or the book: the
// outbox receives the real book and its settings store in New.
type Host interface {
	RunContext() context.Context
	Logf(string, ...any)
	After(time.Duration, func())
	Enabled() bool
	Publish(string, any) error
	EnsureLoaded(context.Context) error
	Visibility(context.Context, []string, map[string]todobook.Todo) (hidden, untold map[string]bool)
	LeaderVisibility(context.Context, assistantwire.LeaderReportEvent) (hidden, untold bool)
	Redact(any) any
	TellDeleted(context.Context, []string) error
}

// Settings is the durable key/value store the held events persist under. A nil store keeps the in-memory behavior.
type Settings interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

// New builds the event outbox. The book is the loaded to-do book; store may be nil when the manager has no database.
func New(book *todobook.Book, store Settings, host Host) *Outbox {
	return &Outbox{book: book, store: store, host: host}
}

func holdGone[T any](held, gone map[string]T, id string, partOf func(*T) *string) map[string]T {
	if held == nil {
		held = map[string]T{}
	}
	todo := gone[id]
	if _, too := gone[*partOf(&todo)]; !too {
		*partOf(&todo) = ""
	}
	held[id] = todo
	return held
}
