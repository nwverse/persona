package sessionexec

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// RouteKey identifies the manager's lease on an input context.
type RouteKey struct{}

func WithSessionRoute(ctx context.Context, route proto.SessionRouteRef) context.Context {
	return context.WithValue(ctx, RouteKey{}, route)
}

func RouteFrom(ctx context.Context) (proto.SessionRouteRef, bool) {
	route, ok := ctx.Value(RouteKey{}).(proto.SessionRouteRef)
	return route, ok && route.Valid()
}

// AppServerRoutes resolves a runtime alias against the server named by a lease.
type AppServerRoutes interface {
	SessionIDForRoute(string, proto.SessionRouteRef) string
}

// ApplyRoute binds an operation to the leased route and its public session ID.
// Terminal aliases have already been resolved by the pane owner.
func ApplyRoute(ctx context.Context, id string, route proto.SessionRouteRef, servers AppServerRoutes) (context.Context, string) {
	if route.Kind == proto.SessionRouteAppServer {
		id = servers.SessionIDForRoute(id, route)
	}
	return WithSessionRoute(ctx, route), id
}
