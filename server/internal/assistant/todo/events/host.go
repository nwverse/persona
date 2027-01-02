package events

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Publisher sends typed extension to-do events to the hub. Production's BusHub implements it; nil or an embedder
// without it leaves the outbox off.
type Publisher interface {
	TodoEvent(event string, params any) error
}

// Host is the root assistant's view of the outbox. It never returns the Service, a ports bag, or the book: the
// outbox receives the real book, its settings store, and direct collaborators in New.
type Host interface {
	platform.Base
	EnsureLoaded(context.Context) error
	Visibility(context.Context, []string, map[string]todobook.Todo) (hidden, untold map[string]bool)
	LeaderVisibility(context.Context, assistantwire.LeaderReportEvent) (hidden, untold bool)
	Redact(any) any
}

// Settings is the durable key/value store the held events persist under. A nil store keeps the in-memory behavior.
type Settings interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

// Option configures direct collaborators on an Outbox.
type Option func(*Outbox)

// WithPublisher configures the dynamic lookup for the hub event publisher. When omitted, nil, or returning nil,
// extension event delivery stays disabled and Publish is a safe no-op.
func WithPublisher(fn func() Publisher) Option {
	return func(o *Outbox) {
		o.publisherFn = fn
	}
}

// WithAfter configures the timer scheduler used for settle and retry waits. When omitted or nil, time.AfterFunc is
// used.
func WithAfter(fn func(time.Duration, func())) Option {
	return func(o *Outbox) {
		o.after = fn
	}
}

// New builds the event outbox. The book is the loaded to-do book; store may be nil when the manager has no database.
func New(book *todobook.Book, store Settings, host Host, opts ...Option) *Outbox {
	o := &Outbox{book: book, store: store, host: host}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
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
