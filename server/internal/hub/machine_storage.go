package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/routeowner/lists"
)

// Machine storage monitoring, on-demand bounded hotspot analysis, and confirmation-gated
// selective cleanup (#12349). The three app routes below are registered in hub/httpauth behind
// MachineOpsDeps. The git-storage reclaim forward (forwardMachineGitStorage) stays in the root
// because assistant_link.go mounts it on the manager relay patterns; both entry points share
// httpauth.RequireStorageFullRole. All routes require full device credentials (never watch answer-only
// tokens or extension tokens).

func (h *Hub) machineStorageRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineStorageRoutes(api, h.machineOpsDeps())
}

func (h *Hub) forwardMachineGitStorage() http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, _ *Machine) {
		r, confirm := httpauth.StorageRelay(w, r, requestRole(r), lists.WithBody)
		if r == nil {
			return
		}
		if confirm {
			if id, ok := h.owner(w, r, h.byMachine); ok {
				h.forwardSend(w, r, id)
			}
			return
		}
		h.forwardOwned(w, r, h.byMachine)
	})
}
