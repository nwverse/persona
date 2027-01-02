// Package pageroutine is a dashboard page's bound routine (#13020, docs/assistant/dashboards.md "The routine"): the
// routine follows its page (removing the page turns the routine off, restoring the page turns it on again, deleting it
// for good deletes the routine, and an orphan's routine goes at start-up), the data grant a routine's run gets for its
// own page, the run's header and the checks that skip a run, and the routine's rule in the owner's words for a watch
// draft's preview. The routines are the schedule's tasks and the pages are the views'; this package holds the rules
// between them. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host and explicit construction-time collaborators,
// and the root reaches it only through its exported names.
//
//persona:layer application
package pageroutine

import (
	"context"
	"reflect"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
)

// Pages is the narrow dashboard-page storage, authorization, and invalidation surface consumed by page routines.
// *views.Component satisfies it directly without exposing cards, inline views, HTTP routes, or timeline state.
type Pages interface {
	PagesManager() bool
	PageStore() (views.PageStore, bool)
	DashboardsOn(ctx context.Context) bool
	PageCallerOf(ctx context.Context, machine, session string, listing bool) (views.PageCaller, error)
	WritablePage(ctx context.Context, st views.PageStore, c views.PageCaller, id string) (*db.AssistantPageRow, error)
	FillKeys(ctx context.Context, st views.PageStore, id string) error
	RedrawPageOffer(ctx context.Context, p *db.AssistantPageRow, v *wire.View)
	PageChanged(ui string, c views.PageChange)
	PageRoutineUnbound(pageID, routineID string, epoch int64)
}

// Runtime is the narrow in-flight authorization port used by page routines. It exposes no general Service methods.
type Runtime interface {
	Starts() *sessionauth.PageRoutineStartBook
	StartingCount(machine string) int
	AccessChanged(ctx context.Context)
	DiscoveryChanged()
}

// Host is the shared platform surface page routines take from the rest of the assistant. All component collaborators,
// identity predicates, origin lookups, and caller-policy checks are wired explicitly through Option values at
// construction time.
type Host interface {
	platform.Base
	platform.SessionLookup
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

var (
	_ Pages              = (*views.Component)(nil)
	_ views.PageRoutines = (*Component)(nil)
)

// Component is the page routines on a Host. It holds no state of its own: the routines are the schedule's, the pages
// and their grants the views' store.
type Component struct {
	host Host

	canonicalMachineFn     func(machine string) string
	sameMachineFn          func(a, b string) bool
	guestOfFn              func(ctx context.Context, machine, session string) ([]string, bool, error)
	backgroundSupervisorFn func(ctx context.Context, session string) bool
	outwardReaderFn        func(ctx context.Context, machine, session string) bool
	sessionOriginFn        func(ctx context.Context, machine, session string) (origin, originMachine, ref string, found bool, err error)
	scheduleFn             func() *schedule.Component
	runtimeFn              func() Runtime
	pagesFn                func() Pages
}

// New is the page routines on h with construction-time collaborator options.
func New(h Host, opts ...Option) *Component {
	if isNilInterfaceValue(h) {
		panic("pageroutine.New: nil Host")
	}
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func isNilInterfaceValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
