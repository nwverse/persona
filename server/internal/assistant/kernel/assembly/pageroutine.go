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
	runtime := pageRoutineRuntime{ports: p}
	return pageroutine.New(
		pageRoutineHost{Base: base, SessionLookup: sessions},
		pageroutine.WithMachineIdentity(p.CanonicalMachine, p.SameMachine),
		pageroutine.WithCallerPolicy(p.GuestOf, p.BackgroundSupervisor, p.OutwardReader),
		pageroutine.WithSessionOrigin(p.SessionOrigin),
		pageroutine.WithComponents(p.Schedule, func() pageroutine.Runtime { return runtime }, p.Pages),
	)
}

func requirePageRoutinePorts(base platform.Base, sessions platform.SessionLookup, p PageRoutinePorts) {
	requirePorts("NewPageRoutine",
		portCheck{"Base", base != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"CanonicalMachine", p.CanonicalMachine != nil},
		portCheck{"GuestOf", p.GuestOf != nil},
		portCheck{"BackgroundSupervisor", p.BackgroundSupervisor != nil},
		portCheck{"OutwardReader", p.OutwardReader != nil},
		portCheck{"Starts", p.Starts != nil},
		portCheck{"StartingCount", p.StartingCount != nil},
		portCheck{"AccessChanged", p.AccessChanged != nil},
		portCheck{"DiscoveryChanged", p.DiscoveryChanged != nil},
		portCheck{"SameMachine", p.SameMachine != nil},
		portCheck{"Schedule", p.Schedule != nil},
		portCheck{"SessionOrigin", p.SessionOrigin != nil},
		portCheck{"Pages", p.Pages != nil},
	)
}

type pageRoutineHost struct {
	platform.Base
	platform.SessionLookup
}

var _ pageroutine.Host = pageRoutineHost{}

type pageRoutineRuntime struct{ ports pageRoutinePorts }

var _ pageroutine.Runtime = pageRoutineRuntime{}

func (r pageRoutineRuntime) Starts() *sessionauth.PageRoutineStartBook { return r.ports.Starts() }
func (r pageRoutineRuntime) StartingCount(machine string) int          { return r.ports.StartingCount(machine) }
func (r pageRoutineRuntime) AccessChanged(ctx context.Context)         { r.ports.AccessChanged(ctx) }
func (r pageRoutineRuntime) DiscoveryChanged()                         { r.ports.DiscoveryChanged() }
