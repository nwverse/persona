package workspace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var errDefaultTodosUnavailable = errors.New("todos service unavailable")

// Host is what the read views take from the rest of the assistant: the platform's base and its routes, and what they
// ask of the to-do book and the asks, each the root Service's member it names, narrowed to the values the views read
// (docs/server/architecture.md "The assistant root package"). The root's taskworkspace_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// EnsureTodosLoaded loads the to-do book if it is not yet (Service.ensureTodosLoaded).
	EnsureTodosLoaded(ctx context.Context) error
	// LoadTodoInventory loads the to-do book's inventory if it is not yet, and says whether this call loaded it
	// (Service.loadTodoInventory).
	LoadTodoInventory(ctx context.Context) (bool, error)
	// TodosHidden are the to-dos among ids an extension may not see, by id (Service.todosHidden).
	TodosHidden(ctx context.Context, ids []string, read map[[2]string]proto.Session) map[string]bool
	// TaskNow is to-do id as the to-do book has it now. Full reads hydrate its complete history and owner-only Story metadata.
	TaskNow(ctx context.Context, id string, full bool) (TraceTask, bool, error)
	// AskWaiting preserves the existing next-action read. Full controls answerable details; known is false on store
	// failure or withholding; the last value says the waiting ask is a cannot conclusion, kept when details are withheld.
	AskWaiting(ctx context.Context, task TraceTask, full bool) (bool, time.Time, *assistantwire.TodoStoryPendingDecision, bool, bool)
	// Neighbors are to-do task's current one-hop relations, sorted by id. A task the Host did not hand out is read
	// from the to-do book by its id; one the book does not have has none.
	Neighbors(task TraceTask) []TraceTask
}

// Option configures optional read collaborators and defaults for Component.
type Option func(*Component)

// WithClock sets the to-do views' clock (revision.View.Now). When omitted or nil, time.Now().UTC() is used.
func WithClock(now func() time.Time) Option {
	return func(c *Component) { c.clock = now }
}

// WithUnavailableErr sets the error answered on 503 when the to-do book cannot be loaded. When omitted or nil,
// a default unavailable error is used.
func WithUnavailableErr(err error) Option {
	return func(c *Component) { c.unavailableErr = err }
}

// WithQueueReader sets the read-only lookup for where a to-do waits in the started plans' admission queues.
func WithQueueReader(fn func(ctx context.Context, id string) []journey.QueueItem) Option {
	return func(c *Component) { c.queueOf = fn }
}

// WithRunSessions sets the read-only lookup for machine sessions observed by a journey's runs.
func WithRunSessions(fn func(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error)) Option {
	return func(c *Component) { c.runSessions = fn }
}

// WithMergeTrainTasks sets the read-only provider for open, uncancelled to-dos with an observed PR.
func WithMergeTrainTasks(fn func() []MergeTrainTask) Option {
	return func(c *Component) { c.mergeTrainTasks = fn }
}

// Component is the Task Workspace's read views on a Host. It holds no state of its own: the to-dos, plans and asks are
// read through the Host and configured read collaborators at each call.
type Component struct {
	host            Host
	clock           func() time.Time
	unavailableErr  error
	queueOf         func(ctx context.Context, id string) []journey.QueueItem
	runSessions     func(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error)
	mergeTrainTasks func() []MergeTrainTask
}

// New is the read views on h.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) now() time.Time {
	if c != nil && c.clock != nil {
		return c.clock()
	}
	return time.Now().UTC()
}

func (c *Component) unavailable() error {
	if c != nil && c.unavailableErr != nil {
		return c.unavailableErr
	}
	return errDefaultTodosUnavailable
}

func (c *Component) store() platform.Store {
	if c == nil || c.host == nil {
		return nil
	}
	return c.host.Store()
}

func (c *Component) logf(format string, args ...any) {
	if c == nil || c.host == nil {
		return
	}
	c.host.Logf(format, args...)
}
