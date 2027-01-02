// Package memorydream is the assistant's memory dreaming (docs/assistant/assistant.md "Memory dreaming"): a background
// loop that every five minutes settles the runs a restart or a lost reply left open and runs two passes, the
// preferences pass, which turns the owner's new words in the idle main conversation into a memory change applied on
// their computer, and the style pass, which turns the owner's edits of approved sends into style proposals and
// regression cases; the runs' journal, the proposals' and the style's stores; and the review routes (the runs' status
// and undo, the proposals' list, approval and rejection), with the visibility of every source they show. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package memorydream

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// dreamLeaderTarget is one active direction-leader conversation that may feed the leader dream pass.
type dreamLeaderTarget struct {
	machine string
	session string
	online  bool
}

// Host is what memory dreaming asks of the root Service: platform.Base, platform.Routes, and the narrow root queries
// implemented by kernel/assembly/workflows.go. Direct subpackage collaborators are wired via WithCollaborators and
// WithOriginCollaborators.
type Host interface {
	platform.Base
	platform.Routes

	Binding(ctx context.Context) Binding
	ConversationAvailable(ctx context.Context, machine, id string) (available error, shadowed bool)
	HistorySession(ctx context.Context, machine string, sid string) (row proto.Session, assistant, ok bool)
	KBWriteFacts(ctx context.Context, text string, session string) (deniesWrite, redacts, timedOut, waiting bool, space string)
	OriginSpace(ctx context.Context, session string, direction func(session string) string) (selfSpace, cwd, dirMachine string)
}

// Option configures direct subpackage collaborators on Component at construction time.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators onto Component without routing them through Host.
// Every getter may be nil or return nil (e.g., in literal Service tests); call sites fail closed.
func WithCollaborators(
	knowledgeOf func() *knowledge.Component,
	modelsOf func() *models.Component,
	ownerStyleOf func() *ownerstyle.Component,
	logicalOf func() *logicalhistory.Component,
	inboxAccessOf func() *access.Access,
	meetingHooksOf func() meetingbook.Hooks,
	holdDeletes func() func(),
) Option {
	return func(c *Component) {
		c.knowledgeOf, c.modelsOf, c.ownerStyleOf = knowledgeOf, modelsOf, ownerStyleOf
		c.logicalOf, c.inboxAccessOf, c.meetingHooksOf, c.holdDeletesFn = logicalOf, inboxAccessOf, meetingHooksOf, holdDeletes
	}
}

// WithOriginCollaborators wires the independent Core books and read-only lookups used by the origin and source
// visibility gates directly onto Component without routing them through Host. Every argument may be nil (or a getter
// may return nil); call sites fail closed.
func WithOriginCollaborators(
	originsOf func() *origins.Book,
	meetingSessionOf func() *meetingsessionapp.Service,
	infoTagWaiting *infotagwait.Book,
	notedSpacesCache *map[string]string,
	notedSpacesMu *sync.Mutex,
	deletedSpace func(ctx context.Context, machine, session string) (space string, found bool, err error),
	ensureTodosLoaded func(ctx context.Context) error,
	todoBookOf func() *todobook.Book,
	inboxConfigFresh func(ctx context.Context) (assistantwire.InboxConfig, error),
	inboxConfigQuery func(ctx context.Context) (assistantwire.InboxConfig, error),
) Option {
	return func(c *Component) {
		c.originsOf = originsOf
		c.meetingSessionOf = meetingSessionOf
		c.infoTagWaiting = infoTagWaiting
		c.notedSpacesCache = notedSpacesCache
		c.notedSpacesMu = notedSpacesMu
		c.deletedSpaceFn = deletedSpace
		c.ensureTodosLoadedFn = ensureTodosLoaded
		c.todoBookOf = todoBookOf
		c.inboxConfigFreshFn = inboxConfigFresh
		c.inboxConfigQueryFn = inboxConfigQuery
	}
}

// Component is the memory dreaming. Persistent state lives in the store, while activeRuns and activeUndos track
// in-process operations so periodic recovery does not abort a live approval or double-execute an in-flight undo.
type Component struct {
	host        Host
	background  *Background
	inFlightMu  sync.Mutex
	activeRuns  map[assistantwire.MemoryDreamOperationID]int
	activeUndos map[assistantwire.MemoryDreamOperationID]int

	knowledgeOf    func() *knowledge.Component
	modelsOf       func() *models.Component
	ownerStyleOf   func() *ownerstyle.Component
	logicalOf      func() *logicalhistory.Component
	inboxAccessOf  func() *access.Access
	meetingHooksOf func() meetingbook.Hooks
	holdDeletesFn  func() func()

	originsOf           func() *origins.Book
	meetingSessionOf    func() *meetingsessionapp.Service
	infoTagWaiting      *infotagwait.Book
	notedSpacesCache    *map[string]string
	notedSpacesMu       *sync.Mutex
	deletedSpaceFn      func(context.Context, string, string) (string, bool, error)
	ensureTodosLoadedFn func(context.Context) error
	todoBookOf          func() *todobook.Book
	inboxConfigFreshFn  func(context.Context) (assistantwire.InboxConfig, error)
	inboxConfigQueryFn  func(context.Context) (assistantwire.InboxConfig, error)

	// Package-internal test hooks; nil in production.
	rowSpaceHook     func(context.Context, proto.Session) (string, bool)
	hasBotInboxHook  func(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool) bool
	justMeHook       func(string, string) bool
	originRecordHook func(context.Context, string, *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool)
	originPolicyHook func(context.Context, string) (bool, string, bool, error)
}

// New is the memory dreaming on h. It starts no goroutine: review routes, history and provenance stay available
// without Background, which the composition root starts only for idle generation.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	c.background = newBackground(c)
	return c
}

func (c *Component) trackInFlight(m *map[assistantwire.MemoryDreamOperationID]int, id assistantwire.MemoryDreamOperationID) func() {
	if id == "" {
		return func() {}
	}
	c.inFlightMu.Lock()
	if *m == nil {
		*m = map[assistantwire.MemoryDreamOperationID]int{}
	}
	(*m)[id]++
	c.inFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.inFlightMu.Lock()
			if n := (*m)[id]; n <= 1 {
				delete(*m, id)
			} else {
				(*m)[id] = n - 1
			}
			c.inFlightMu.Unlock()
		})
	}
}

func (c *Component) isInFlight(m *map[assistantwire.MemoryDreamOperationID]int, id assistantwire.MemoryDreamOperationID) bool {
	if id == "" {
		return false
	}
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return (*m)[id] > 0
}

func (c *Component) trackInFlightRun(id assistantwire.MemoryDreamOperationID) func() {
	return c.trackInFlight(&c.activeRuns, id)
}

func (c *Component) isInFlightRun(id assistantwire.MemoryDreamOperationID) bool {
	return c.isInFlight(&c.activeRuns, id)
}

func (c *Component) trackInFlightUndo(id assistantwire.MemoryDreamOperationID) func() {
	return c.trackInFlight(&c.activeUndos, id)
}

func (c *Component) isInFlightUndo(id assistantwire.MemoryDreamOperationID) bool {
	return c.isInFlight(&c.activeUndos, id)
}
