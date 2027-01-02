package readmodel

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what a read asks the assistant for: facts of its plans, its runs, its asks and its pipelines. Each answer is
// a value; none is a service, a store or a callback.
type Host interface {
	// EnsureLoaded loads the to-dos the first time they are read.
	EnsureLoaded(context.Context) error
	// FormatOwned is a to-do as its owner's apps list it.
	FormatOwned(todobook.Todo) todobook.Todo
	// Asks are the open asks by to-do, of the to-dos ids (nil: all), their times told in zone.
	Asks(ctx context.Context, zone *time.Location, ids map[string]bool) map[string]TodoAsk
	// DecisionReviews fills in each row's decision review and deferral.
	DecisionReviews(context.Context, []ListedTodo) error
	// Briefs gives each row its brief and lineage, all briefs read in one batch. history holds the cold rows.
	Briefs(ctx context.Context, rows []ListedTodo, history map[string]todobook.Todo, ids map[string]bool) error
	// ResultReport is the report a finished turn waits to hand over, nil when none does.
	ResultReport(context.Context, todobook.Todo) *assistantwire.TaskResultReport
	// IsLeader says whether conversation id is a direction's leader.
	IsLeader(ctx context.Context, id string) bool
	// Plans are the plans named by ids, read in one batch; a plan that does not exist is nil.
	Plans(ctx context.Context, ids []string) (map[string]*Plan, error)
	// Queued is the plan task a to-do's start waits in, nil when none does. ids and key are the round's batch.
	Queued(ctx context.Context, todo todobook.Todo, bounded bool, ids []string, key string) (*PlanItem, error)
	// RequestBlockers are the prerequisites piece waits for under request root's review policy.
	RequestBlockers(ctx context.Context, piece, root string, after []string, saved taskapp.SavedPrerequisites) []string
	// Accepted says whether dep counts as accepted: under request root's policy, or by its own review when root is "".
	Accepted(ctx context.Context, dep todobook.Todo, root string) bool
	// FallbackAfter are the prerequisites that hold a to-do back where no blocker edges are stored: its own and its
	// plan task's after, judged under request root when there is one.
	FallbackAfter(ctx context.Context, todo todobook.Todo, root string, after []string) ([]string, error)
	// Repositories are the repositories bound to the to-dos ids.
	Repositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
	// RunInputs reads the sessions wanted, by computer, and their pending cards.
	RunInputs(ctx context.Context, want map[string]map[string]bool) RunInputs
	// RuntimeFacts are what the running assistant knows of each row, in the rows' order.
	RuntimeFacts(context.Context, []ListedTodo) []RuntimeFact
	// Pipelines gives each row its role pipeline's summary.
	Pipelines(ctx context.Context, rows []ListedTodo, facts []projection.Facts, runs RunInputs, superseded map[string][2]string, now time.Time) error
	// Shown are those of the to-dos ids that the extension reading may be told of.
	Shown(ctx context.Context, ids []string) map[string]bool
	Logf(format string, args ...any)
}

// blockerReader reads the stored edges between to-dos. Nil where the store keeps none.
type blockerReader interface {
	ListTodoReadinessBlockers(context.Context, []string) ([]db.TodoBlockerRow, error)
}

// Reader reads the to-dos for the apps. It is made for a read and keeps nothing between reads.
type Reader struct {
	book      *todobook.Book
	views     *revision.View
	writes    *revision.Book
	briefs    *briefs.Book
	orphans   *orphans.Book
	states    records.TodoStateReader
	lifecycle overviewdigest.LifecycleReader
	blockers  blockerReader
	host      Host
}

// New makes a reader over the assistant's books. states, lifecycle and blockers are nil where the store lacks them.
func New(book *todobook.Book, views *revision.View, writes *revision.Book, briefs *briefs.Book, orphans *orphans.Book,
	states records.TodoStateReader, lifecycle overviewdigest.LifecycleReader, blockers blockerReader, host Host) *Reader {
	return &Reader{book: book, views: views, writes: writes, briefs: briefs, orphans: orphans,
		states: states, lifecycle: lifecycle, blockers: blockers, host: host}
}

// Request is what one read is answered with: the settings that shape it and who reads. Its caller takes the settings
// once, so the rows, the board and the validator of one answer agree.
type Request = request

type request struct {
	Prefs        Prefs
	Zone         *time.Location
	DeliveryGate string
	Manager      assistantwire.TaskManagerID
	Lang         i18n.Lang
	Checklist    bool // the personal checklist is loaded, so Tasks leaves personal items to it
	Extension    bool // an extension reads: names it is not shown are redacted
	WithoutRuns  bool // closed history: no run's session is read
}
