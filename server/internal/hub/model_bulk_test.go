package hub

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestModelBulkRoutesAreFullCredentialsOnly(t *testing.T) {
	data, err := os.ReadFile("testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	routes := [][2]string{
		{http.MethodGet, "/api/v1/model-config/overrides"},
		{http.MethodPost, "/api/v1/model-config/switch-all"},
		{http.MethodPost, "/api/v1/model-config/reset-overrides"},
	}
	for _, rt := range routes {
		if scope, ok := extwire.RouteScopes[rt[0]+" "+rt[1]]; ok {
			t.Errorf("%s %s must not be open to extensions (got scope %q)", rt[0], rt[1], scope)
		}
		for _, p := range []principal{{ID: "dev_watch", Role: roleAnswer}, {ID: "dev_link", Role: roleLink}} {
			if allowed(p, rt[0], rt[1]) {
				t.Errorf("%s may %s %s", p.Role, rt[0], rt[1])
			}
		}
		line := "-                    " + rt[0] + " " + rt[1] + "\n"
		if !strings.Contains(string(data), line) {
			t.Errorf("route_scopes.txt missing full-credentials-only line %q", strings.TrimSpace(line))
		}
	}
}
