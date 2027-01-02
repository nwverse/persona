package recovery

import (
	"context"
	"net/http"
	"slices"
	"strings"
)

// Route is one extension-specific storage recovery surface mounted under
// /api/v1/admin/extensions/{id}/storage/<Segment>. The composition root provides the exact
// extension ID, URL segment and a factory that adapts the manager's store to this package's
// Store; the manager owns admin authorization and the runtime stop wrapper.
type Route struct {
	extensionID string
	segment     string
	newStore    func(coreStore any) (Store, bool)
}

// NewRoute builds a recovery route descriptor for the composition root.
func NewRoute(extensionID, segment string, newStore func(coreStore any) (Store, bool)) Route {
	return Route{extensionID: extensionID, segment: segment, newStore: newStore}
}

var routes []Route

// Provide registers one extension recovery route from the composition root (server/internal/modules/all).
// Registration is process-wide and happens during init, before the manager mounts routes. Invalid
// descriptors and duplicate extension/segment pairs are programming defects and panic.
func Provide(route Route) {
	if route.extensionID == "" || route.segment == "" || strings.ContainsAny(route.segment, "/ \t") || route.newStore == nil {
		panic("recovery: invalid route registration")
	}
	for _, existing := range routes {
		if existing.extensionID == route.extensionID && existing.segment == route.segment {
			panic("recovery: route provided twice for " + route.extensionID + "/" + route.segment)
		}
	}
	routes = append(routes, route)
}

// Routes returns the registered recovery routes in registration order.
func Routes() []Route {
	return slices.Clone(routes)
}

// Runtime stops the extension process around a durable recovery mutation.
type Runtime func(ctx context.Context, extensionID string, run func() error) error

// Authorize wraps a recovery handler with the manager's admin installation lookup and
// authorization. The wrapper stays in the extmgr root because it owns the admin mux and principals.
type Authorize func(http.HandlerFunc) http.HandlerFunc

// Mount registers every provided route's GET and restore POST on mux.
func Mount(mux *http.ServeMux, authorize Authorize, coreStore any, registry Registry, run Runtime) {
	for _, route := range Routes() {
		var store Store
		if route.newStore != nil {
			if adapted, ok := route.newStore(coreStore); ok {
				store = adapted
			}
		}
		var runForRoute func(context.Context, func() error) error
		if run != nil {
			runForRoute = func(ctx context.Context, restore func() error) error {
				return run(ctx, route.extensionID, restore)
			}
		}
		handler := NewHandler(route.extensionID, store, registry, runForRoute)
		mux.HandleFunc("GET /api/v1/admin/extensions/{id}/storage/"+route.segment,
			authorize(handler.Get))
		mux.HandleFunc("POST /api/v1/admin/extensions/{id}/storage/"+route.segment+"/restore",
			authorize(handler.Restore))
	}
}
