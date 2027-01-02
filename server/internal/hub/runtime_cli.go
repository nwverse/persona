package hub

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// runtimeCLIRoutes binds live sockets and the pending reply table to the debug route.
func (h *Hub) runtimeCLIRoutes(api *http.ServeMux) {
	httpauth.RegisterRuntimeCLIRoutes(api, httpauth.RuntimeCLIDeps{
		Role:  requestRole,
		Actor: func(r *http.Request) string { return principalOf(r.Context()).ID },
		NewID: func() string { return randomHex(8) },
		Begin: h.phoneReplies.Begin,
		Logf:  h.logf,
		Phones: func(visit func(bool, bool, time.Time, func(any))) {
			h.mu.Lock()
			defer h.mu.Unlock()
			for c := range h.clients {
				visit(c.runtimeCLI, c.sim, c.since, c.sendJSON)
			}
		},
	})
}
