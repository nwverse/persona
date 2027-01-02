package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// zoneHub answers credential checks from synthetic device records and counts what the manager reports.
type zoneHub struct {
	*batchTestHub
	mu        sync.Mutex
	standing  map[string]bool // credential ID to still signed in; an ID that is missing has no record
	lookupErr error
	during    func() // runs while a credential is being verified, before its verdict
	reports   int
}

func (h *zoneHub) CredentialRevoked(_ context.Context, id string) (bool, error) {
	h.mu.Lock()
	during := h.during
	h.mu.Unlock()
	if during != nil {
		during()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.standing[id] && h.lookupErr == nil, h.lookupErr
}

func (h *zoneHub) Snapshot(ctx context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.count()
	return h.batchTestHub.Snapshot(ctx, snap)
}

func (h *zoneHub) Broadcast(ctx context.Context, b assistant.Broadcast) {
	h.count()
	h.batchTestHub.Broadcast(ctx, b)
}

func (h *zoneHub) count() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reports++
}

func (h *zoneHub) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

type zoneRig struct {
	hub   *zoneHub
	store *platformtest.MemStore
	svc   *assistant.Service
}

func newZoneRig(t *testing.T, profile string) *zoneRig {
	t.Helper()
	g := &zoneRig{store: &platformtest.MemStore{}, hub: &zoneHub{
		batchTestHub: newBatchTestHub("en", false),
		standing:     map[string]bool{"dev-owner": true, "dev-read": true},
	}}
	if err := g.store.PutSetting(t.Context(), settings.ProfileKey, json.RawMessage(profile)); err != nil {
		t.Fatal(err)
	}
	g.svc = assistant.New(assistant.Options{
		Hub: g.hub, Store: func() assistant.Store { return g.store }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t),
	})
	return g
}

// sender is one kind of caller as the hub relays it.
type sender map[string]string

var zoneOwner = sender{assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "1", assistantwire.DeviceIDHeader: "dev-owner"}

func (by sender) with(key, value string) sender {
	next := sender{}
	for k, v := range by {
		next[k] = v
	}
	if next[key] = value; value == "" {
		delete(next, key)
	}
	return next
}

func (g *zoneRig) send(t *testing.T, by sender, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(assistantwire.ManagerHeader, "assistant")
	for k, v := range by {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.svc.ServeHTTP(w, r)
	return w
}

// saved is the stored profile and how often it was written.
func (g *zoneRig) saved(t *testing.T) (profile string, writes int64) {
	t.Helper()
	var raw json.RawMessage
	revs, err := g.store.SettingsWithRevisions(t.Context(), map[string]any{settings.ProfileKey: &raw})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), revs[settings.ProfileKey]
}

func (g *zoneRig) choice(t *testing.T) string {
	t.Helper()
	raw, _ := g.saved(t)
	var zone struct {
		Timezone string `json:"timezone"`
		Picked   *bool  `json:"timezone_picked"`
	}
	if err := json.Unmarshal([]byte(raw), &zone); err != nil {
		t.Fatal(err)
	}
	switch {
	case zone.Picked == nil:
		return zone.Timezone + " reported"
	case *zone.Picked:
		return zone.Timezone + " picked"
	}
	return zone.Timezone + " followed"
}

// auditedZoneChange records an autonomous edit of the zone that can be rolled back, and answers its rollback route.
func (g *zoneRig) auditedZoneChange(t *testing.T, before, after string) string {
	t.Helper()
	spec, was, is, err := autonomy.NewSettingsRollbackSpec([]byte(before), []byte(after), nil, nil)
	if err != nil || spec == nil {
		t.Fatalf("rollback spec %v, %v", spec, err)
	}
	caller := autonomy.EvaluateCaller(autonomy.NewCallerContext(permissions.OrchestrationAutonomous, "server", "main").WithRoles(true, false, false, false))
	entry, err := autonomy.NewEngine().Record(t.Context(), g.store, autonomy.NewAuditInput(caller,
		assistantwire.AutonomousActionPersonaSettings, "persona_settings", settings.TimezoneKey, "set").WithBeforeAfter(was, is).WithRollback(spec))
	if err != nil {
		t.Fatal(err)
	}
	return "/api/v1/assistant/autonomy/audit/" + string(entry.ID) + "/rollback"
}

const pickedProfile = `{"machine_id":"server","pinned_directions_migrated":true,"timezone":"Asia/Tokyo","timezone_picked":true}`

// Every route that can write the zone or its selection mode refuses a caller without the owner's standing device
// before anything of the same request is saved, recorded or announced.
func TestTimezoneWritesNeedTheOwnersStandingDevice(t *testing.T) {
	callers := []struct {
		name   string
		by     sender
		status int
	}{
		{"readonly device", sender{assistantwire.RoleHeader: "readonly", assistantwire.DeviceIDHeader: "dev-read"}, http.StatusForbidden},
		{"answer device", sender{assistantwire.RoleHeader: "answer", assistantwire.DeviceIDHeader: "dev-read"}, http.StatusForbidden},
		{"hub token", sender{assistantwire.RoleHeader: "full"}, http.StatusForbidden},
		{"extension", zoneOwner.with(assistantwire.ExtensionHeader, "ext-1"), http.StatusForbidden},
		{"proxy assertion without a record", zoneOwner.with(assistantwire.DeviceIDHeader, "proxy:trusted"), http.StatusForbidden},
		{"device signed out", zoneOwner.with(assistantwire.DeviceIDHeader, "dev-signed-out"), http.StatusForbidden},
	}
	edits := []struct{ name, method, path, body string }{
		{"report", http.MethodPut, "/api/v1/assistant", `{"timezone":"UTC"}`},
		{"pick", http.MethodPut, "/api/v1/assistant", `{"timezone":"UTC","timezone_picked":true}`},
		{"partial edit of the mode", http.MethodPatch, "/api/v1/assistant", `{"timezone_picked":false}`},
		{"member of a mixed edit", http.MethodPatch, "/api/v1/assistant", `{"notes":"changed","main_tasks_quiet":false,"timezone":"UTC"}`},
		{"beside the group list", http.MethodPut, "/api/v1/assistant", `{"conversation_groups":[{"tag":"trips","color":"blue"}],"timezone_picked":false}`},
		{"template after another item", http.MethodPost, "/api/v1/templates/settings",
			`{"settings":[{"key":"assistant.main_tasks_quiet","value":false},{"key":"assistant.timezone","value":"UTC"}]}`},
		{"template dry run", http.MethodPost, "/api/v1/templates/settings", `{"dry_run":true,"settings":[{"key":"assistant.timezone","value":"UTC"}]}`},
		{"audit rollback", http.MethodPost, "", ""},
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			for _, edit := range edits {
				g := newZoneRig(t, pickedProfile)
				path := edit.path
				if path == "" {
					path = g.auditedZoneChange(t, `{"timezone":"UTC"}`, `{"timezone":"Asia/Tokyo","timezone_picked":true}`)
				}
				stored := g.store.RawPrefix("")
				w := g.send(t, caller.by, edit.method, path, edit.body)
				if w.Code != caller.status {
					t.Errorf("%s: %d %s, want %d", edit.name, w.Code, w.Body, caller.status)
				}
				// A role that may write nothing at all is refused by the route before the zone is looked at.
				if caller.by[assistantwire.RoleHeader] == "full" && !strings.Contains(w.Body.String(), settings.CodeTimezoneOwnerDevice) {
					t.Errorf("%s: refusal names no %s: %s", edit.name, settings.CodeTimezoneOwnerDevice, w.Body)
				}
				for key, raw := range g.store.RawPrefix("") {
					if string(stored[key]) != string(raw) {
						t.Errorf("%s: a refused edit changed %s from %s to %s", edit.name, key, stored[key], raw)
					}
				}
			}
		})
	}
}

// The owner still picks a zone and goes back to following the device, on every route.
func TestTimezoneOwnerPicksAndFollowsAgain(t *testing.T) {
	g := newZoneRig(t, `{"machine_id":"server","pinned_directions_migrated":true}`)
	for _, step := range []struct{ name, method, path, body, want string }{
		{"a device reports", http.MethodPut, "/api/v1/assistant", `{"timezone":"America/New_York"}`, "America/New_York reported"},
		{"pinning the reported zone", http.MethodPut, "/api/v1/assistant", `{"timezone":"America/New_York","timezone_picked":true}`, "America/New_York picked"},
		{"a later report", http.MethodPut, "/api/v1/assistant", `{"timezone":"UTC"}`, "America/New_York picked"},
		{"following again", http.MethodPatch, "/api/v1/assistant", `{"timezone":"UTC","timezone_picked":false}`, "UTC followed"},
		{"the next report", http.MethodPut, "/api/v1/assistant", `{"timezone":"Europe/Paris"}`, "Europe/Paris followed"},
		{"a template", http.MethodPost, "/api/v1/templates/settings", `{"settings":[{"key":"assistant.timezone","value":"Asia/Tokyo"}]}`, "Asia/Tokyo picked"},
	} {
		if w := g.send(t, zoneOwner, step.method, step.path, step.body); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.name, w.Code, w.Body)
		}
		if got := g.choice(t); got != step.want {
			t.Fatalf("%s: saved %s, want %s", step.name, got, step.want)
		}
	}
	rollback := g.auditedZoneChange(t, `{"timezone":"UTC","timezone_picked":false}`, `{"timezone":"Asia/Tokyo","timezone_picked":true}`)
	if w := g.send(t, zoneOwner.with(assistantwire.DeviceIDHeader, "proxy:trusted"), http.MethodPost, rollback, ""); w.Code != http.StatusForbidden {
		t.Fatalf("rollback without a record: %d %s", w.Code, w.Body)
	}
	if w := g.send(t, zoneOwner, http.MethodPost, rollback, ""); w.Code != http.StatusOK { // the refusal did not use it up
		t.Fatalf("the owner's rollback: %d %s", w.Code, w.Body)
	}
	if got := g.choice(t); got != "UTC followed" {
		t.Fatalf("rollback saved %s", got)
	}
}

// A credential replaced while it is verified loses the edit; a check that fails refuses for now and the same edit
// lands once the check answers again.
func TestTimezoneCredentialChangesDuringVerification(t *testing.T) {
	g := newZoneRig(t, pickedProfile)
	before, writes := g.saved(t)
	refused := func(name string, status int) {
		t.Helper()
		for _, edit := range []struct{ method, path, body string }{
			{http.MethodPut, "/api/v1/assistant", `{"timezone":"UTC","timezone_picked":false}`},
			{http.MethodPost, "/api/v1/templates/settings", `{"settings":[{"key":"assistant.timezone","value":"UTC"}]}`},
			{http.MethodPost, g.auditedZoneChange(t, `{"timezone":"UTC"}`, `{"timezone":"Asia/Tokyo","timezone_picked":true}`), ""},
		} {
			if w := g.send(t, zoneOwner, edit.method, edit.path, edit.body); w.Code != status {
				t.Errorf("%s, %s %s: %d %s, want %d", name, edit.method, edit.path, w.Code, w.Body, status)
			}
		}
		if after, n := g.saved(t); after != before || n != writes {
			t.Errorf("%s: %d writes left %s", name, n-writes, after)
		}
	}
	g.hub.set(func() { g.hub.during = func() { g.hub.set(func() { delete(g.hub.standing, "dev-owner") }) } })
	refused("replaced", http.StatusForbidden)
	g.hub.set(func() {
		g.hub.during, g.hub.standing["dev-owner"] = nil, true
		g.hub.lookupErr = errors.New("device records unavailable")
	})
	refused("lookup failed", http.StatusServiceUnavailable)
	g.hub.set(func() { g.hub.lookupErr = nil })
	if w := g.send(t, zoneOwner, http.MethodPut, "/api/v1/assistant", `{"timezone":"UTC","timezone_picked":false}`); w.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if got := g.choice(t); got != "UTC followed" {
		t.Fatalf("retry saved %s", got)
	}
}

// Repeated reports save and announce once however many arrive together; only a difference in the zone or in how it is
// chosen counts.
func TestUnchangedTimezoneEditsSaveAndAnnounceNothing(t *testing.T) {
	g := newZoneRig(t, `{"machine_id":"server","pinned_directions_migrated":true}`)
	put := func(body string) {
		if w := g.send(t, zoneOwner, http.MethodPut, "/api/v1/assistant", body); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	announced := func() (n int) { g.hub.set(func() { n = g.hub.reports }); return n }

	_, writes := g.saved(t)
	var together sync.WaitGroup
	for range 16 {
		together.Go(func() { put(`{"timezone":"Asia/Tokyo"}`) })
	}
	together.Wait()
	if _, n := g.saved(t); n != writes+1 {
		t.Fatalf("16 identical reports wrote the profile %d times, want once", n-writes)
	}
	if announced() == 0 {
		t.Fatal("a changed zone was not announced")
	}

	for _, step := range []struct {
		body   string
		writes int64
		want   string
	}{
		{`{"timezone":"Asia/Tokyo"}`, 0, "Asia/Tokyo reported"},
		{`{"timezone":"Asia/Tokyo","timezone_picked":true}`, 1, "Asia/Tokyo picked"}, // pinned though the name stays
		{`{"timezone":"Asia/Tokyo","timezone_picked":true}`, 0, "Asia/Tokyo picked"},
		{`{"timezone":"UTC"}`, 0, "Asia/Tokyo picked"}, // a report does not touch a picked zone
		{`{"timezone_picked":false}`, 1, "Asia/Tokyo followed"},
		{`{"timezone":"Asia/Tokyo","timezone_picked":false}`, 0, "Asia/Tokyo followed"},
	} {
		_, writes, reports := g.zoneState(t)
		put(step.body)
		_, n, heard := g.zoneState(t)
		if n-writes != step.writes || step.writes == 0 && heard != reports {
			t.Errorf("%s: %d writes and %d announcements, want %d writes", step.body, n-writes, heard-reports, step.writes)
		}
		if got := g.choice(t); got != step.want {
			t.Errorf("%s: saved %s, want %s", step.body, got, step.want)
		}
	}
}

func (g *zoneRig) zoneState(t *testing.T) (profile string, writes int64, reports int) {
	t.Helper()
	profile, writes = g.saved(t)
	g.hub.set(func() { reports = g.hub.reports })
	return profile, writes, reports
}
