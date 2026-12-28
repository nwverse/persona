package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestContractHeaderAdmissionAndConflict(t *testing.T) {
	for _, name := range contractHeaders {
		t.Run(name, func(t *testing.T) {
			old := compat.HeaderName(name)
			for _, tc := range []struct {
				current, legacy string
				status          int
			}{
				{"same", "", http.StatusNoContent},
				{"same", "same", http.StatusNoContent},
				{"", "old", http.StatusNoContent},
				{"new", "old", http.StatusBadRequest},
			} {
				calls := 0
				h := compatibilityRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.Header.Get(name) != tc.current || r.Header.Get(old) != "" {
						t.Fatalf("unexpected forwarded headers %v", r.Header)
					}
					w.WriteHeader(http.StatusNoContent)
				}))
				r := httptest.NewRequest("POST", "/api/v1/sessions", nil)
				if tc.current != "" {
					r.Header.Set(name, tc.current)
				}
				if tc.legacy != "" {
					r.Header.Set(old, tc.legacy)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != tc.status || (tc.status == http.StatusNoContent && calls != 1) || (tc.status == http.StatusBadRequest && calls != 0) {
					t.Fatalf("%+v: status %d, calls %d", tc, w.Code, calls)
				}
				if tc.status == http.StatusBadRequest {
					w = httptest.NewRecorder()
					(&Hub{}).servePeerHTTP(w, r)
					if w.Code != http.StatusBadRequest {
						t.Fatalf("peer accepted conflicting %s: %d", name, w.Code)
					}
				}
			}
		})
	}
}

func TestPeerRejectsLegacyTTL(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/v1/example", nil)
	r.Header.Set(compat.HeaderName(hdrPeerTTL), "1")
	w := httptest.NewRecorder()
	(&Hub{}).servePeerHTTP(w, r)
	if w.Code != http.StatusLoopDetected {
		t.Fatalf("legacy TTL accepted: %d", w.Code)
	}
}

func TestPushStartUsesPersistedDeviceCapability(t *testing.T) {
	p := startPayload(FleetState{NeedsYou: 1}, time.Unix(1, 0), false)
	old := compatibleStartPayload(Device{}, p)
	if old["aps"].(map[string]any)["attributes-type"] != "JarvisActivityAttributes" {
		t.Fatal(old)
	}
	if p["aps"].(map[string]any)["attributes-type"] != "PersonaActivityAttributes" {
		t.Fatal("shared payload mutated")
	}
	current := compatibleStartPayload(Device{Features: []string{compat.Feature}}, p)
	if current["aps"].(map[string]any)["attributes-type"] != "PersonaActivityAttributes" {
		t.Fatal(current)
	}
	if got := cleanFeatures([]string{compat.Feature, "unknown"}); len(got) != 1 || got[0] != compat.Feature {
		t.Fatal(got)
	}
}
