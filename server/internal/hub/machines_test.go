package hub

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
)

// Publish the order and ID together while a connected manager can read the fleet.
func registerMachine(h *Hub, m *Machine) {
	h.reg().AddRosterMachine(m.cfg.ID, m)
}

func TestMachineDiagnosticRoutesRequireFullCredentials(t *testing.T) {
	data, err := os.ReadFile("testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	concrete := strings.NewReplacer("{mid}", "m1", "{pid}", "4321", "{cli}", "claude")
	for _, route := range []string{
		"GET /api/v1/machines/{mid}/agent-clis/install", "GET /api/v1/machines/{mid}/network",
		"GET /api/v1/machines/{mid}/ports", "GET /api/v1/machines/{mid}/processes",
		"GET /api/v1/machines/{mid}/services", "GET /api/v1/machines/{mid}/services/logs",
		"GET /api/v1/machines/{mid}/storage", "GET /api/v1/machines/{mid}/storage/hotspots",
		"GET /api/v1/machines/{mid}/toolchain", "POST /api/v1/machines/{mid}/agent-clis/{cli}/install",
		"POST /api/v1/machines/{mid}/processes/{pid}/kill",
		"POST /api/v1/machines/{mid}/services/action",
		"POST /api/v1/machines/{mid}/storage/cleanup",
	} {
		if scope, ok := extwire.RouteScopes[route]; ok {
			t.Errorf("%s must not grant extension scope %q", route, scope)
		}
		method, path, _ := strings.Cut(route, " ")
		for _, p := range []principal{{ID: "dev_watch", Role: roleAnswer}, {ID: "dev_link", Role: roleLink}} {
			if httpauth.Allowed(p.Role, method, concrete.Replace(path)) {
				t.Errorf("%s may access %s", p.Role, route)
			}
		}
		if !strings.Contains(string(data), "-                    "+route+"\n") {
			t.Errorf("route_scopes.txt missing full-credentials-only entry for %s", route)
		}
	}
}

// Load fixtures through the same restore operations as startup. The stored
// roster can predate the configuration, including a machine that just left.
type registryFixture map[string]map[string]string

func (f registryFixture) OwnerStore() assignment.Store {
	store := &ownersStore{kept: map[string]json.RawMessage{}}
	for key, records := range f {
		store.kept[key], _ = json.Marshal(records)
	}
	return store
}

func (f registryFixture) OwnerRoster() (assignment.Roster, bool) { return f, true }
func (registryFixture) Configured(string) bool                   { return true }
func (registryFixture) Has(context.Context, string) (bool, bool) { return true, true }

func (h *Hub) restoreOwner(id, owner string) {
	m := map[string]string{}
	for _, mid := range h.reg().AssignedIDs() {
		m[mid] = h.reg().ReservedOwner(mid)
	}
	if owner == "" {
		delete(m, id)
	} else {
		m[id] = owner
	}
	if err := h.reg().LoadOwners(context.Background(), registryFixture{"managers.machines": m}); err != nil {
		panic(err)
	}
}

func (h *Hub) restoreKeepers(kept map[string]string) {
	if err := h.reg().LoadKept(context.Background(), registryFixture{machinesKeptKey: kept}); err != nil {
		panic(err)
	}
}

func withHubRoster(h *Hub, byID map[string]*Machine, machines []*Machine) *Hub {
	h.reg().ReplaceRoster(machines, byID)
	return h
}
