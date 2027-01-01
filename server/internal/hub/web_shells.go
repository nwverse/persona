package hub

import (
	"maps"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

func (h *Hub) webHandler(dir string) http.Handler {
	return httpauth.WebWithShells(webApp(dir, h.indexSignInIdentity), gzipWanted, h.webShells().FindWebShell)
}

func (h *Hub) webShells() httpauth.WebShells {
	return httpauth.WebShells{
		Dir: h.cfg.dir, Default: h.defaultOwner, Report: h.extReportOf, Call: h.extCallTo,
		Managers: func() []string {
			h.ext.reportsMu.Lock()
			defer h.ext.reportsMu.Unlock()
			return slices.Collect(maps.Keys(h.ext.reports))
		},
		Logf: func(format string, args ...any) {
			if h.logger != nil {
				h.logf(format, args...)
			}
		},
	}
}
