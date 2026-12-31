package hub

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// The clipboard's routes (#3064) are for full credentials: the watch's answer-only token never reaches the manager
// with them, and no extension scope opens them. The localized clipboard reason projection is tested in hub/machinecards.
func TestClipboardRoutesNeedFullCredentials(t *testing.T) {
	watch := principal{Role: roleAnswer}
	for _, rq := range [][2]string{
		{http.MethodGet, "/api/v1/machines/mac/clipboard"},
		{http.MethodPut, "/api/v1/machines/mac/clipboard"},
		{http.MethodGet, "/api/v1/machines/mac/clipboard/settings"},
		{http.MethodPut, "/api/v1/machines/mac/clipboard/settings"},
	} {
		if httpauth.Allowed(watch.Role, rq[0], rq[1]) {
			t.Errorf("an answer-only device may %s %s", rq[0], rq[1])
		}
		if !httpauth.Allowed(roleFull, rq[0], rq[1]) {
			t.Errorf("a full device may not %s %s", rq[0], rq[1])
		}
	}
	for _, p := range []string{"GET /api/v1/machines/{mid}/clipboard", "PUT /api/v1/machines/{mid}/clipboard",
		"GET /api/v1/machines/{mid}/clipboard/settings", "PUT /api/v1/machines/{mid}/clipboard/settings"} {
		if s, ok := extwire.RouteScopes[p]; ok {
			t.Errorf("%s is open to extensions with %s", p, s)
		}
	}
}
