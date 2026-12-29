package hub

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// machineToolchainRoutes mounts the on-demand read-only development toolchain and environment
// profile route in httpauth at the same point in registerAPIRoutes as before. The root keeps
// machine resolution and the node RPC; the full-device gate, refresh parsing and response
// orchestration live in httpauth.

func (h *Hub) machineToolchainRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineToolchainRoutes(api, h.machineOpsDeps())
}

// machineToolchain is the white-box seam machine_toolchain_test.go calls through withMachine.
func (h *Hub) machineToolchain(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineToolchain(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})(w, r)
}

// machineAgentCLIInstall is the white-box seam machine_toolchain_test.go calls through withMachine.
func (h *Hub) machineAgentCLIInstall(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineAgentCLIInstall(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
	})(w, r)
}

// machineAgentCLIStatus is the white-box seam machine_toolchain_test.go calls through withMachine.
func (h *Hub) machineAgentCLIStatus(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineAgentCLIStatus(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
	})(w, r)
}

// invalidateAssistantReadiness asks the owning assistant manager to drop cached readiness
// probes for mid after an allowlisted agent CLI installation succeeds. Best-effort: older
// managers or an offline manager simply rely on the existing readiness retry window.
func (h *Hub) invalidateAssistantReadiness(ctx context.Context, mid string) {
	owner := h.machineOwner(mid)
	if owner == "" {
		owner = assistantwire.AssistantID
	}
	if _, err := callAssistant(ctx, h.asstOf(owner), assistantwire.ReadinessInvalidateMethod, assistantwire.ReadinessInvalidateParams{MachineID: assistantwire.ReadinessMachineID(mid)}); err != nil {
		h.logf("agent-cli: readiness invalidate for %s (%s): %v", mid, owner, err)
	}
}
