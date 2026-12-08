package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestManagersReportModuleFeaturesPerAssistant(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	const primary, other, legacy = assistantwire.AssistantID, "m-other", "m-legacy"
	for _, id := range []string{primary, other, legacy} {
		busToken(t, h, id, id)
	}
	helloManager(t, h, primary, "modules", "module.personal-todos", "module.task-workspace", "module.voice", "example_feature")
	b := helloManager(t, h, other, "modules", "module.voice")
	old := helloManager(t, h, legacy, "module.voice") // a flag without the marker does not populate the roster
	reportFrom(t, h, old, volcReport(true))

	checkRoster := func(otherOnline bool, otherFeatures string) {
		t.Helper()
		var roster struct {
			Managers []struct {
				ID             string          `json:"id"`
				Online         bool            `json:"online"`
				ModuleFeatures json.RawMessage `json:"module_features"`
			} `json:"managers"`
		}
		if code := managersDo(t, h, srv, http.MethodGet, "/api/v1/managers", nil, &roster); code != http.StatusOK {
			t.Fatalf("roster HTTP %d", code)
		}
		want := map[string]string{
			primary: `["modules","module.personal-todos","module.task-workspace","module.voice"]`,
			other:   otherFeatures,
			legacy:  "",
		}
		for _, m := range roster.Managers {
			features, known := want[m.ID]
			wantOnline := m.ID != other || otherOnline
			if !known || m.Online != wantOnline || string(m.ModuleFeatures) != features {
				t.Errorf("manager %s: online = %t, module_features = %q, want online = %t, module_features = %q", m.ID, m.Online, string(m.ModuleFeatures), wantOnline, features)
			}
			delete(want, m.ID)
		}
		if len(want) != 0 {
			t.Errorf("missing managers: %v", want)
		}
	}
	checkRoster(true, `["modules","module.voice"]`)

	app := &client{out: make(chan []byte, 32), urlFeatures: map[string]bool{"managers": true}}
	addTestClient(h, app)
	updateReport := func(r extwire.Report, wantRefresh bool) {
		t.Helper()
		reportFrom(t, h, b, r)
		refreshed := false
		for len(app.out) > 0 {
			if string(<-app.out) == `{"type":"managers"}` {
				refreshed = true
			}
		}
		if refreshed != wantRefresh {
			t.Errorf("report %v: roster refreshed = %t, want %t", r.Modules, refreshed, wantRefresh)
		}
	}
	on := extwire.Report{Modules: []extwire.ModuleProvider{
		{ID: "volc", On: true}, {ID: "voice", On: false}, {ID: "task-workspace", On: true},
	}}
	updateReport(on, true)
	checkRoster(true, `["modules","module.volc"]`)
	wantFeatures(t, "default hello after another manager reports", h.hello().Features,
		[]string{"modules", "module.personal-todos", "module.task-workspace", "module.voice", "example_feature"}, []string{"module.volc"})
	updateReport(on, false)

	managerGone(h, other)
	checkRoster(false, "")
	b = helloManager(t, h, other, "modules", "module.voice")
	checkRoster(true, `["modules","module.volc"]`) // the last report is kept until the assistant reports again
	updateReport(extwire.Report{Modules: []extwire.ModuleProvider{{ID: "volc"}, {ID: "voice"}}}, true)
	checkRoster(true, `["modules"]`)

	if code := managersDo(t, h, srv, http.MethodPatch, "/api/v1/managers/"+legacy, map[string]bool{"default": true}, nil); code != http.StatusOK {
		t.Fatalf("setting the default manager: HTTP %d", code)
	}
	wantFeatures(t, "hello with a default manager that predates the marker", h.hello().Features,
		[]string{"module.voice"}, []string{"modules", "module.volc", "module.personal-todos", "module.task-workspace"})
}
