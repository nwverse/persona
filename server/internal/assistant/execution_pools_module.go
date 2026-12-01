package assistant

import (
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// executionPoolsModule is the opt-in module (modapi.OptInModules, internal/modules/execution-pools) that turns the
// pools on (#18707). While it is not loaded the pool routes answer 404, the pool methods and a task's pool are
// refused, no pool caps admission and the hello leaves out the pool capabilities; the saved pools stay stored.
const executionPoolsModule = "execution-pools"

// errPoolsOff is a pool asked for while the module is off.
var errPoolsOff = i18n.ErrEnglish("assistant-execution.err_pools_off")

// poolsOn says whether the execution pools module is loaded.
func (s *Service) poolsOn() bool { return s.modules.Loaded(executionPoolsModule) }

// poolCapabilities are the hello capabilities only a manager with pools on announces.
var poolCapabilities = []string{assistantwire.CapabilityExecutionPools, assistantwire.CapabilityExecutionPoolReserve}

// withPools leaves the pool capabilities out of caps unless the module is loaded (no service yet: off).
func withPools(caps []string, svc *Service) []string {
	if svc != nil && svc.poolsOn() {
		return caps
	}
	return slices.DeleteFunc(caps, func(c string) bool { return slices.Contains(poolCapabilities, c) })
}

// poolRoute serves one pool route while the module is loaded, and 404 while it is not.
func (s *Service) poolRoute(pattern string, fn http.HandlerFunc) {
	s.handle(pattern, func(w http.ResponseWriter, r *http.Request) {
		if !s.poolsOn() {
			apierr.Write(w, http.StatusNotFound, errPoolsOff)
			return
		}
		fn(w, r)
	})
}
