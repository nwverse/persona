package sessionexec

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodeRouteUnavailable is returned when a manager-leased route is no longer live/loaded on this node (#12604).
const CodeRouteUnavailable = "route_unavailable"

func RouteUnavailable(route proto.SessionRouteRef) error {
	return Refusal(CodeRouteUnavailable, fmt.Sprintf("leased route %s:%s is unavailable", route.Kind, route.ID), nil)
}

type admissionKey struct{}

func AdmissionFrom(ctx context.Context) Admission {
	a, _ := ctx.Value(admissionKey{}).(Admission)
	return a
}

func TerminalRouteID(paneID string) proto.SessionRouteID {
	ref := host.ParsePane(paneID)
	return proto.SessionRouteID(ref.Kind + ":" + ref.ID)
}

func WithAdmission(ctx context.Context, a Admission) context.Context {
	return context.WithValue(ctx, admissionKey{}, a)
}

// InputTurn waits for a pending start and launcher switch outside the write reservation.
func (d *Directory) InputTurn(ctx context.Context, id string, starts, switches Startup) (func(), error) {
	return d.Begin(ctx, id, AdmissionFrom(ctx), func() error {
		if err := starts.Wait(ctx, id); err != nil {
			return err
		}
		return switches.Wait(ctx, id)
	})
}

type Startup interface {
	Wait(context.Context, string) error
}
