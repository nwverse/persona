package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// machineResourcesHost is what the route needs from the assistant, as wire values only.
type machineResourcesHost interface {
	// MachineResources reads every listed computer's resource summary and the placement recommendations, without
	// space sessions when excludeSpaces is set. complete says the device list was complete; excluded counts the
	// computers it names that belong to another manager.
	MachineResources(ctx context.Context, excludeSpaces bool) ([]assistantwire.MachineResourceSummary, []assistantwire.MachinePlacementRecommendation, bool, int, error)
}

// machineResourcesRoutesOn serves GET /api/v1/assistant/machine-resources under machines.read.
// It shares the snapshot builder with machines_list while omitting connection errors, session details,
// launcher error text, and (for extension and scoped tokens) every space session from working_agents.
func machineResourcesRoutesOn(handle func(string, http.HandlerFunc), host machineResourcesHost) {
	handle("GET /api/v1/assistant/machine-resources", func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get(RoleHeader)
		excludeSpaces := role == roleExtension || role == roleScoped
		machines, recommendations, complete, excluded, err := host.MachineResources(r.Context(), excludeSpaces)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{
			"machines":        machines,
			"recommendations": recommendations,
			"complete":        complete,
			"excluded_count":  excluded,
		})
	})
}
