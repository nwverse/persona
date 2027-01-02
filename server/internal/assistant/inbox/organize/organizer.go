package organize

import (
	"context"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Host connects the inbox to live settings, the extension manager, task
// permissions and model calls. The organizer owns the request flow and its caches.
type Host interface {
	Store() platform.Store
	Logf(string, ...any)
	LinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error)
	TaskSummaries(context.Context, map[string]bool, map[string]bool) (inboxview.TaskBatch, error)
	Up(http.ResponseWriter, *http.Request) bool
	Ready(context.Context) error
	FreshConfig(context.Context) (assistantwire.InboxConfig, error)
	ScopeSource() modapi.InboxScopeSource
	Collect(context.Context, assistantwire.InboxCollectRequest) error
	Listing(bool) ledger.Listing
	Triage() assist.TriageStatus
	AllowParent(context.Context, http.ResponseWriter, string) bool
	HiddenParent(context.Context, string) bool
	ReconcileStarts(context.Context)
	Resume(context.Context)
	SyncHandoff(context.Context)
	Quarantine(context.Context, *assistantwire.InboxVisibilityConfig)
	MayRead(context.Context, string) (bool, error)
	Hello(context.Context) assistantwire.Hello
	Ask(context.Context, string, string, string, any) error
	Disabled(context.Context, string) bool
	Launch(func())
	Archived(context.Context, string)
	Providers(*assistantwire.InboxVisibilityConfig) map[string]bool
	PrivateItem(context.Context, string, *assistantwire.InboxVisibilityConfig) bool
	PrivateSession(context.Context, string, string) bool
}

// Organizer reads snapshots and applies user actions through the same ledger.
type Organizer struct {
	book        *ledger.Book
	host        Host
	gate        inboxcontext.VisGate
	unavailable error
	scopes      scopeCache
	foldering   sync.Mutex
}

// New binds one organizer to the same ledger and visibility gate for its lifetime.
func New(book *ledger.Book, host Host, gate inboxcontext.VisGate, unavailable error) *Organizer {
	return &Organizer{book: book, host: host, gate: gate, unavailable: unavailable}
}

func (s *Organizer) rows() ledger.Rows {
	st, _ := s.host.Store().(ledger.Rows)
	return st
}

// RegisterActions binds the user's rules and filing operations to the inbox.
func (s *Organizer) RegisterActions(handle func(string, http.HandlerFunc), retryLimit int, errBulkTooMany error) {
	s.registerMutes(handle)
	s.registerPolicies(handle)
	s.registerFolders(handle)
	s.registerParents(handle)
	s.registerBulk(handle, retryLimit)
	s.registerMerges(handle, errBulkTooMany)
}
