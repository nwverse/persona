package inboxlink

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Host supplies the assistant facts and side effects that stay with the root Service. The bridge owns the item side of
// a task link and the order of its steps; the host performs only another owner's operations.
type Host interface {
	ForwardEnabled(ctx context.Context) bool
	// Signal queues the event for the supervisor of its task.
	Signal(signal supervisequeue.Signal)
	CreateFromInbox(ctx context.Context, source, inboxID, title, notes, message string, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise) (todobook.Todo, bool, error)
	EditSource(ctx context.Context, todoID, source string) error
	RemoveTodo(ctx context.Context, todoID string, mode RemoveMode) error
	FileItems(ctx context.Context, action string, targets []ledger.BulkTarget, now time.Time, todoOf map[string]string) FileResult
	Logf(format string, args ...any)
}

// FileResult is the filing result in detached values.
type FileResult struct {
	changed   []record.InboxItem
	unchanged []string
	skipped   []FileSkip
	failed    []string
}

// FileSkip says why an item was not filed.
type FileSkip struct {
	id     string
	reason string
}

// NewFileResult builds a detached filing result for the root adapter.
func NewFileResult(changed []record.InboxItem, unchanged, failed []string, skipped []FileSkip) FileResult {
	return FileResult{changed: changed, unchanged: unchanged, failed: failed, skipped: skipped}
}

// NewFileSkip builds a skipped target.
func NewFileSkip(id, reason string) FileSkip { return FileSkip{id: id, reason: reason} }

func (r FileResult) Changed() []record.InboxItem { return r.changed }
func (r FileResult) Unchanged() []string         { return r.unchanged }
func (r FileResult) Failed() []string            { return r.failed }
func (r FileResult) Skipped() []FileSkip         { return r.skipped }
func (s FileSkip) ID() string                    { return s.id }
func (s FileSkip) Reason() string                { return s.reason }

// Bridge runs the deterministic steps between Inbox items and the tasks they belong to.
type Bridge struct {
	book   *todobook.Book
	store  platform.Store
	links  *Linker
	events InboxEventRemover
	host   Host
}

// New binds the bridge to the task book, inbox linker, event records and root host.
func New(book *todobook.Book, store platform.Store, links *Linker, events InboxEventRemover, host Host) *Bridge {
	return &Bridge{book: book, store: store, links: links, events: events, host: host}
}
