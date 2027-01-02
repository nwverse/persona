package httpauth

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProfilePersonRelay(t *testing.T) {
	owner := Principal{ID: "device", Role: RoleFull, Kind: "web", RegisteredDevice: true}
	for _, pattern := range []string{"PUT /api/v1/assistant", assistantwire.RoutePatchAssistantSettings,
		assistantwire.RouteTemplateSettings, assistantwire.RouteAutonomousAuditRollback} {
		r := httptest.NewRequest("POST", "/outer", nil)
		r.Pattern = pattern
		if !owner.AllowPersonRelay(r, false) || owner.AllowPersonRelay(r, true) {
			t.Fatalf("wrong device or signed request verdict for %s", pattern)
		}
		for _, restricted := range []Principal{
			{}, {Role: RoleFull}, {Role: RoleFull, ID: "pair", PairHash: "pair"},
			{Role: RoleFull, ID: "proxy", Kind: "trusted_proxy"},
			{Role: RoleFull, ID: "temporary", RegisteredDevice: true, ExpiresAt: time.Unix(1, 0)},
			{Role: RoleFull, ID: "limited", RegisteredDevice: true, Scopes: []string{"read"}},
			{Role: RoleFull, ID: "preview", RegisteredDevice: true, Kind: "preview"},
			{Role: RoleFull, ID: "view", RegisteredDevice: true, Kind: ViewLinkKind},
			{Role: RoleFull, ID: "extension", RegisteredDevice: true, Extension: "example"},
		} {
			if restricted.AllowPersonRelay(r, false) {
				t.Fatalf("accepted %q on %s", restricted.ID, pattern)
			}
		}
		for _, role := range []string{RoleAnswer, RoleScoped, RoleReadOnly, RoleLink, RolePeer, RoleExtension, "unknown"} {
			device := owner
			device.Role = role
			if device.AllowPersonRelay(r, false) {
				t.Fatalf("accepted %s on %s", role, pattern)
			}
		}
	}
}

func TestProfilePersonRelayWithoutCanonicalPattern(t *testing.T) {
	owner := Principal{ID: "device", Role: RoleFull, Kind: "web", RegisteredDevice: true}
	temporary := owner
	temporary.ExpiresAt = time.Unix(1, 0)
	for _, tc := range []struct{ method, path string }{
		{"PUT", "/api/v1/assistant"}, {"PATCH", "/api/v1/assistant?manager=example"},
		{"POST", "/api/v1/templates/settings"}, {"POST", "/api/v1/assistant/autonomy/audit/example/rollback"},
	} {
		for _, pattern := range []string{"", "/api/", "POST /outer"} {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Pattern = pattern
			if temporary.AllowPersonRelay(r, false) || owner.AllowPersonRelay(r, true) || !owner.AllowPersonRelay(r, false) {
				t.Fatalf("incorrect verdict for %s %s with pattern %q", tc.method, tc.path, pattern)
			}
		}
	}
	if !temporary.AllowPersonRelay(httptest.NewRequest("GET", "/api/v1/assistant", nil), false) {
		t.Fatal("an unrelated read must retain its original relay policy")
	}
}
