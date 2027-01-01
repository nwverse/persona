package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

const admissionSettingsKey = "assistant.admission"

func putDirectionCap(t *testing.T, store *repositorystore.Store, keys map[string]int) {
	t.Helper()
	g.Put(t, store, admissionSettingsKey, map[string]any{"direction_cap_by_direction": keys})
}

// directionLimit reads the organization node's resolved direction cap (nil value means unlimited/unresolved).
func directionLimit(t *testing.T, svc *assistant.Service, conversation string) *int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/organization/snapshot", nil)
	req.Header.Set(w.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("organization snapshot: %d %s", rec.Code, rec.Body.String())
	}
	var snapshot struct {
		Nodes []struct {
			ID          string `json:"id"`
			Concurrency *struct {
				Limit struct {
					Value *int `json:"value"`
				} `json:"limit"`
			} `json:"concurrency"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	nodeID := "direction:" + conversation
	for _, n := range snapshot.Nodes {
		if n.ID == nodeID {
			if n.Concurrency == nil {
				return nil
			}
			return n.Concurrency.Limit.Value
		}
	}
	t.Fatalf("node %s missing from organization snapshot", nodeID)
	return nil
}

func admissionService(t *testing.T, store *repositorystore.Store) *assistant.Service {
	t.Helper()
	hn := &handoffNode{Node: g.Inventory("mac")}
	return assistant.New(assistant.Options{
		Store:   func() assistant.Store { return store },
		Hub:     hn,
		Devices: &handoffDevices{node: hn},
	})
}

// Class 1: the cap stored under the conversation id is the same fixed id before a handoff, and reads leave it unchanged.
func TestDirectionCapStableBeforeTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	putDirectionCap(t, store, map[string]int{"x": 3})
	svc := admissionService(t, store)
	ensureSeat(t, observer, "x")

	before := g.Read[map[string]any](t, store, admissionSettingsKey)
	if limit := directionLimit(t, svc, "x"); limit == nil || *limit != 3 {
		t.Fatalf("x cap = %v, want 3", limit)
	}
	after := g.Read[map[string]any](t, store, admissionSettingsKey)
	if !jsonEqual(before, after) {
		t.Fatalf("reading the cap rewrote the setting:\n%v\n%v", before, after)
	}
}

// Class 2: after x hands to y, the cap stored under fixed x still resolves for y.
func TestDirectionCapSurvivesTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	putDirectionCap(t, store, map[string]int{"x": 3})
	svc := admissionService(t, store)
	ensureSeat(t, observer, "x")
	handOverExisting(t, observer, "x", "y", "x")
	seedSessionProfile(t, store, "y")
	svc = admissionService(t, store)

	if limit := directionLimit(t, svc, "y"); limit == nil || *limit != 3 {
		t.Fatalf("y cap after takeover = %v, want 3", limit)
	}
}

// Class 3: x leading a new direction must not inherit the cap that belongs to the direction y now leads.
func TestDirectionCapSameNameDifferentDirection(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	putDirectionCap(t, store, map[string]int{"x": 3})
	svc := admissionService(t, store)
	ensureSeat(t, observer, "x")
	handOverExisting(t, observer, "x", "y", "x", "x")
	seedSessionProfile(t, store, "y", "x")
	// Names stay distinct: name matching is retained for hand-written caps and must not cross directions.
	g.Put(t, store, settings.DirectionsKey, map[string]any{
		"y": map[string]any{"name": "Old", "by": "user", "machine_id": "mac", "at": time.Now().UTC()},
		"x": map[string]any{"name": "New", "by": "user", "machine_id": "mac", "at": time.Now().UTC()},
	})
	svc = admissionService(t, store)

	if limit := directionLimit(t, svc, "y"); limit == nil || *limit != 3 {
		t.Fatalf("y cap = %v, want 3", limit)
	}
	// x now leads the new direction (a different fixed id); the old x entry does not apply.
	if limit := directionLimit(t, svc, "x"); limit != nil && *limit == 3 {
		t.Fatalf("x's new direction inherited the old cap: %v", limit)
	}
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}
