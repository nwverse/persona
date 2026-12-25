package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
)

// PageRoutinePorts are the origin, start and invalidation questions the dashboard page routines ask. The exported
// alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type PageRoutinePorts = pageRoutinePorts

type pageRoutinePorts struct {
	CanonicalMachine     func(machine string) string
	GuestOf              func(ctx context.Context, machine string, session string) ([]string, bool, error)
	BackgroundSupervisor func(ctx context.Context, session string) bool
	OutwardReader        func(ctx context.Context, machine string, session string) bool
	Starts               func() *sessionauth.PageRoutineStartBook
	StartingCount        func(machine string) int
	AccessChanged        func(ctx context.Context)
	DiscoveryChanged     func()
	SameMachine          func(a string, b string) bool
	Schedule             func() *schedule.Component
	SessionOrigin        func(ctx context.Context, machine string, session string) (origin, originMachine, ref string, found bool, err error)
	Pages                func() pageroutine.Pages
}

// NewPageRoutine constructs the dashboard page routines on the root's narrow ports. Required ports are verified at
// construction time so none can be silently dropped.
func NewPageRoutine(base platform.Base, sessions platform.SessionLookup, p PageRoutinePorts) *pageroutine.Component {
	requirePageRoutinePorts(base, sessions, p)
	return pageroutine.New(pageRoutineHost{Base: base, SessionLookup: sessions, pageRoutinePorts: p})
}

func requirePageRoutinePorts(base platform.Base, sessions platform.SessionLookup, p PageRoutinePorts) {
	checks := []struct {
		name string
		ok   bool
	}{
		{"Base", base != nil},
		{"SessionLookup", sessions != nil},
		{"CanonicalMachine", p.CanonicalMachine != nil},
		{"GuestOf", p.GuestOf != nil},
		{"BackgroundSupervisor", p.BackgroundSupervisor != nil},
		{"OutwardReader", p.OutwardReader != nil},
		{"Starts", p.Starts != nil},
		{"StartingCount", p.StartingCount != nil},
		{"AccessChanged", p.AccessChanged != nil},
		{"DiscoveryChanged", p.DiscoveryChanged != nil},
		{"SameMachine", p.SameMachine != nil},
		{"Schedule", p.Schedule != nil},
		{"SessionOrigin", p.SessionOrigin != nil},
		{"Pages", p.Pages != nil},
	}
	for _, check := range checks {
		if !check.ok {
			panic("assembly.NewPageRoutine: missing required port " + check.name)
		}
	}
}

type pageRoutineHost struct {
	platform.Base
	platform.SessionLookup
	pageRoutinePorts
}

var _ pageroutine.Host = pageRoutineHost{}

func (h pageRoutineHost) CanonicalMachine(machine string) string {
	return h.pageRoutinePorts.CanonicalMachine(machine)
}

func (h pageRoutineHost) GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error) {
	return h.pageRoutinePorts.GuestOf(ctx, machine, session)
}

func (h pageRoutineHost) BackgroundSupervisor(ctx context.Context, session string) bool {
	return h.pageRoutinePorts.BackgroundSupervisor(ctx, session)
}

func (h pageRoutineHost) OutwardReader(ctx context.Context, machine string, session string) bool {
	return h.pageRoutinePorts.OutwardReader(ctx, machine, session)
}

func (h pageRoutineHost) PageRoutineRuntime() pageroutine.Runtime {
	return pageRoutineRuntime{ports: h.pageRoutinePorts}
}

type pageRoutineRuntime struct{ ports pageRoutinePorts }

var _ pageroutine.Runtime = pageRoutineRuntime{}

func (r pageRoutineRuntime) Starts() *sessionauth.PageRoutineStartBook { return r.ports.Starts() }
func (r pageRoutineRuntime) StartingCount(machine string) int          { return r.ports.StartingCount(machine) }
func (r pageRoutineRuntime) AccessChanged(ctx context.Context)         { r.ports.AccessChanged(ctx) }
func (r pageRoutineRuntime) DiscoveryChanged()                         { r.ports.DiscoveryChanged() }

func (h pageRoutineHost) SameMachine(a string, b string) bool {
	return h.pageRoutinePorts.SameMachine(a, b)
}

func (h pageRoutineHost) Schedule() *schedule.Component { return h.pageRoutinePorts.Schedule() }

func (h pageRoutineHost) SessionOrigin(ctx context.Context, machine string, session string) (origin, originMachine, ref string, found bool, err error) {
	return h.pageRoutinePorts.SessionOrigin(ctx, machine, session)
}

func (h pageRoutineHost) Pages() pageroutine.Pages {
	pages := h.pageRoutinePorts.Pages()
	if pages == nil {
		panic("assembly.pageRoutineHost: nil Pages collaborator")
	}
	return pages
}
