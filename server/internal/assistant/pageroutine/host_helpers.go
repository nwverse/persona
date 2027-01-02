package pageroutine

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errGuestPolicyUnavailable   = errors.New("page routine guest policy is unavailable")
	errSessionOriginUnavailable = errors.New("page routine session origin is unavailable")
	errPagesUnavailable         = errors.New("page routine pages collaborator is unavailable")
	errScheduleUnavailable      = errors.New("page routine schedule collaborator is unavailable")
	errRuntimeUnavailable       = errors.New("page routine runtime collaborator is unavailable")
)

// WithMachineIdentity wires physical-machine canonicalization and equivalence predicates.
// Unwired or nil callbacks fall back to identity for canonicalization and non-empty string equality for equivalence.
func WithMachineIdentity(
	canonical func(machine string) string,
	same func(a, b string) bool,
) Option {
	return func(c *Component) {
		c.canonicalMachineFn = canonical
		c.sameMachineFn = same
	}
}

// WithCallerPolicy wires the caller-class checks that gate dashboard page writes: meeting guests, outward readers,
// and the background supervisor. Unwired or nil callbacks fail closed: GuestOf returns an error, OutwardReader
// conservatively returns true, and BackgroundSupervisor returns false.
func WithCallerPolicy(
	guestOf func(ctx context.Context, machine, session string) ([]string, bool, error),
	backgroundSupervisor func(ctx context.Context, session string) bool,
	outwardReader func(ctx context.Context, machine, session string) bool,
) Option {
	return func(c *Component) {
		c.guestOfFn = guestOf
		c.backgroundSupervisorFn = backgroundSupervisor
		c.outwardReaderFn = outwardReader
	}
}

// WithSessionOrigin wires the recorded session-origin reader. An unwired or nil callback fails closed with a non-nil
// error so unknown identity never falls through to another authorization path.
func WithSessionOrigin(
	fn func(ctx context.Context, machine, session string) (origin, originMachine, ref string, found bool, err error),
) Option {
	return func(c *Component) {
		c.sessionOriginFn = fn
	}
}

// WithComponents wires the sibling schedule, in-flight runtime, and pages collaborators lazily.
// Unwired getters, nil getters, or getters returning nil / typed-nil values fail closed without panicking.
func WithComponents(
	sched func() *schedule.Component,
	runtime func() Runtime,
	pages func() Pages,
) Option {
	return func(c *Component) {
		c.scheduleFn = sched
		c.runtimeFn = runtime
		c.pagesFn = pages
	}
}

func (c *Component) logf(format string, args ...any) {
	if c != nil && !isNilInterfaceValue(c.host) {
		c.host.Logf(format, args...)
	}
}

func (c *Component) lookupSession(ctx context.Context, machine, session string) (proto.Session, bool) {
	if c == nil || isNilInterfaceValue(c.host) {
		return proto.Session{}, false
	}
	return c.host.Session(ctx, machine, session)
}

func (c *Component) canonicalMachine(machine string) string {
	if c != nil && c.canonicalMachineFn != nil {
		return c.canonicalMachineFn(machine)
	}
	return machine
}

func (c *Component) sameMachine(a, b string) bool {
	if c != nil && c.sameMachineFn != nil {
		return c.sameMachineFn(a, b)
	}
	return a != "" && a == b
}

func (c *Component) guestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if c == nil || c.guestOfFn == nil {
		return nil, false, errGuestPolicyUnavailable
	}
	return c.guestOfFn(ctx, machine, session)
}

func (c *Component) backgroundSupervisor(ctx context.Context, session string) bool {
	if c == nil || c.backgroundSupervisorFn == nil {
		return false
	}
	return c.backgroundSupervisorFn(ctx, session)
}

func (c *Component) outwardReader(ctx context.Context, machine, session string) bool {
	if c == nil || c.outwardReaderFn == nil {
		return true
	}
	return c.outwardReaderFn(ctx, machine, session)
}

func (c *Component) sessionOrigin(ctx context.Context, machine, session string) (origin, originMachine, ref string, found bool, err error) {
	if c == nil || c.sessionOriginFn == nil {
		return "", "", "", false, errSessionOriginUnavailable
	}
	return c.sessionOriginFn(ctx, machine, session)
}

func (c *Component) schedule() *schedule.Component {
	if c == nil || c.scheduleFn == nil {
		return nil
	}
	return c.scheduleFn()
}

func (c *Component) runtime() Runtime {
	if c == nil || c.runtimeFn == nil {
		return nil
	}
	rt := c.runtimeFn()
	if isNilInterfaceValue(rt) {
		return nil
	}
	return rt
}

func (c *Component) starts() *sessionauth.PageRoutineStartBook {
	rt := c.runtime()
	if rt == nil {
		return nil
	}
	return rt.Starts()
}

func (c *Component) startingCount(machine string) int {
	rt := c.runtime()
	if rt == nil {
		return 0
	}
	return rt.StartingCount(machine)
}

func (c *Component) accessChanged(ctx context.Context) {
	if rt := c.runtime(); rt != nil {
		rt.AccessChanged(ctx)
	}
}

func (c *Component) discoveryChanged() {
	if rt := c.runtime(); rt != nil {
		rt.DiscoveryChanged()
	}
}

func (c *Component) pages() Pages {
	if c == nil || c.pagesFn == nil {
		return nil
	}
	p := c.pagesFn()
	if isNilInterfaceValue(p) {
		return nil
	}
	return p
}
