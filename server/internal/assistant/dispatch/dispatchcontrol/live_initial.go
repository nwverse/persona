package dispatchcontrol

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// InitialPermit authorizes only an unfenced initial route proposal. Project and
// attempt checks are already part of StartSnapshot; the lease ties the gate to it.
func InitialPermit(_ context.Context, q Snapshot) Gate {
	return Gate{Authorized: !q.Locked && q.Kind != "unknown" && q.Kind != "", Budget: true, Lease: q.Attempt}
}

// InitialRouteChoice is the exact profile candidate an initial route proposal names.
type InitialRouteChoice struct {
	Role, Route, Launcher, Model, Effort string
}

type InitialProfileFunc func(context.Context) (*assistantwire.ModelProfile, error)
type InitialRouteSink func(InitialRouteChoice)

// InitialRouteCommit resolves a validated proposal against the active profile and
// hands the exact candidate to the root start path.
func InitialRouteCommit(profile InitialProfileFunc, sink InitialRouteSink) func(context.Context, Snapshot, Proposal) error {
	return func(ctx context.Context, q Snapshot, p Proposal) error {
		prof, err := profile(ctx)
		if err != nil {
			return err
		}
		choice, err := ResolveInitialRoute(q, p, prof)
		if err != nil {
			return err
		}
		sink(choice)
		return nil
	}
}

// ResolveInitialRoute maps a validated alias back to the exact profile candidate
// that Initial projected. It never synthesizes a missing candidate.
func ResolveInitialRoute(q Snapshot, p Proposal, profile *assistantwire.ModelProfile) (InitialRouteChoice, error) {
	if profile == nil || p.Action != "route" || p.Route == "" || q.Locked {
		return InitialRouteChoice{}, ErrRejected
	}
	role := Role(q.Kind, "", profile.Tiers)
	if role == "" {
		return InitialRouteChoice{}, ErrRejected
	}
	index := slices.Index(q.Routes, p.Route)
	if index < 0 {
		return InitialRouteChoice{}, ErrRejected
	}
	list := profile.Tiers[role].List()
	if index >= len(list) {
		return InitialRouteChoice{}, ErrRejected
	}
	c := list[index]
	if c.Launcher == "" || c.Model == "" {
		return InitialRouteChoice{}, ErrRejected
	}
	return InitialRouteChoice{Role: role, Route: p.Route, Launcher: c.Launcher, Model: c.Model, Effort: c.Effort}, nil
}
