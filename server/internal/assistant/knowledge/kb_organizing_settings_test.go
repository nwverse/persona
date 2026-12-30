package knowledge

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The settings document: off until saved, the user's alone, validated, compare-and-swap on the switch.
func TestKBOrganizingSettingsRoutes(t *testing.T) {
	f := newFakeHub()
	st := newKBStore()
	s := kbServiceOn(t, f, st, t.TempDir(), nil)
	call := func(method, body, role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/kb/organizing/settings", strings.NewReader(body))
		if role != "" {
			r.Header.Set(assistantwire.RoleHeader, role)
		}
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		return w
	}
	doc := func(w *httptest.ResponseRecorder) kbOrganizingDoc {
		t.Helper()
		if w.Code != 200 {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body)
		}
		var d kbOrganizingDoc
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := doc(call("GET", "", "full")); d.Enabled || d.Limits == nil || d.Limits.DailyTopics != 20 || d.Limits.DailyCalls != 16 {
		t.Fatalf("nothing saved: %+v", d)
	}
	if s.kb.organizing.Bind(s.host).Settings().Enabled() {
		t.Fatal("organizing is on with nothing saved")
	}
	if d := doc(call("PUT", `{"enabled":true,"expected_enabled":false}`, "full")); !d.Enabled {
		t.Fatalf("PUT: %+v", d)
	}
	if !s.kb.organizing.Bind(s.host).Settings().Enabled() {
		t.Fatal("the lane does not see the switch at once")
	}
	var stored json.RawMessage
	if ok, err := st.Setting(context.Background(), OrganizingKey, &stored); !ok || err != nil || !strings.Contains(string(stored), `"enabled":true`) {
		t.Fatalf("stored %s %v %v", stored, ok, err)
	}
	if w := call("PUT", `{"enabled":false,"expected_enabled":false}`, "full"); w.Code != 409 {
		t.Fatalf("a stale compare-and-swap: HTTP %d", w.Code)
	}
	if !s.kb.organizing.Bind(s.host).Settings().Enabled() {
		t.Fatal("a refused PUT changed the switch")
	}
	if d := doc(call("PUT", `{"enabled":true,"limits":{"daily_topics":5}}`, "")); d.Limits.DailyTopics != 5 || d.Limits.DailyCalls != 16 {
		t.Fatalf("limits: %+v", d)
	}
	if d := doc(call("PUT", `{"enabled":true}`, "full")); d.Limits.DailyTopics != 5 { // not sent: as they were
		t.Fatalf("limits not sent were changed: %+v", d)
	}
	for name, body := range map[string]string{
		"no switch":       `{}`,
		"unknown field":   `{"enabled":true,"daily":true}`, // the design's first name for the switch, never a field
		"too many topics": `{"enabled":true,"limits":{"daily_topics":61}}`,
		"negative calls":  `{"enabled":true,"limits":{"daily_calls":-1}}`,
		"not json":        `{"enabled":`,
	} {
		if w := call("PUT", body, "full"); w.Code != 400 {
			t.Errorf("%s: HTTP %d", name, w.Code)
		}
	}
	// Not an extension's, not a read-only device's: neither to read nor to write.
	for _, role := range []string{roleExtension, "readonly", "guest"} {
		if w := call("GET", "", role); w.Code != 403 {
			t.Errorf("GET as %s: HTTP %d", role, w.Code)
		}
		if w := call("PUT", `{"enabled":false}`, role); w.Code != 403 {
			t.Errorf("PUT as %s: HTTP %d", role, w.Code)
		}
	}
	if !s.kb.organizing.Bind(s.host).Settings().Enabled() {
		t.Fatal("a refused caller changed the switch")
	}
	// A database that cannot be read reads as off, even after it was on.
	s.kb.organizing = kbOrganizingState{}
	st.setDown(true)
	if s.kb.organizing.Bind(s.host).Settings().Enabled() {
		t.Fatal("organizing is on while its settings cannot be read")
	}
}

// The routes are the user's, relayed by the hub like the selection's; they come from the knowledge domain's own file
// (assistantwire/kb_rpc.go), not the central literal in bus.go, which takes no new name.
func TestKBOrganizingRoutesAreRegistered(t *testing.T) {
	for _, pattern := range []string{"GET /api/v1/kb/organizing/settings", "PUT /api/v1/kb/organizing/settings"} {
		if !slices.Contains(assistantwire.Routes, pattern) {
			t.Errorf("%s is not among the relayed routes", pattern)
		}
	}
}

// The weekly pass's fields: a document an earlier version saved (only enabled and the daily limits) reads on as it
// is, and its weekly pass follows the switch; weekly is true, false or null (follows), and what a PUT leaves out stays;
// expected_weekly tells null from false; the computer, launcher and model are taken as given (the server fills in
// none) and a model that is not one is refused; the weekly limits are filled in, and refused out of range.
func TestKBOrganizingSettingsWeekly(t *testing.T) {
	f := newFakeHub()
	st := newKBStore()
	s := kbServiceOn(t, f, st, t.TempDir(), nil)
	st.SetRaw(OrganizingKey, []byte(`{"enabled":true,"limits":{"daily_topics":5}}`)) // as the daily change saved it
	put := func(body string) (int, kbOrganizingDoc) {
		r := httptest.NewRequest("PUT", "/api/v1/kb/organizing/settings", strings.NewReader(body))
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		var d kbOrganizingDoc
		_ = json.Unmarshal(w.Body.Bytes(), &d)
		return w.Code, d
	}
	current := s.kb.organizing.Bind(s.host).Settings
	doc := current()
	if !doc.Enabled() || !doc.WeeklyOn() || doc.DailyTopics() != 5 {
		t.Fatalf("an earlier document: %+v", doc)
	}
	if l := doc.WeeklyLimits(true); l.Topics != 20 || l.SerialTopics != 10 || l.Agents != 12 || l.Ops != 200 || l.Merges != 10 || l.TopicBytes != 48<<10 || l.MainBytes != 40<<10 || l.Minutes != 40 {
		t.Fatalf("first round's limits: %+v", l)
	}
	if l := doc.WeeklyLimits(false); l.Ops != 60 || l.TopicBytes != 9<<10 || l.MainBytes != 30<<10 {
		t.Fatalf("a later round's limits: %+v", l)
	}
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, httptest.NewRequest("GET", "/api/v1/kb/organizing/settings", nil))
	var earlier kbOrganizingDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &earlier); err != nil || rec.Code != 200 || earlier.Weekly != nil || earlier.Machine != "" {
		t.Fatalf("legacy settings: %d %s", rec.Code, rec.Body)
	}
	code, d := put(`{"enabled":true,"weekly":false,"machine":"studio","launcher":"claude","model":"a-model"}`)
	if code != 200 || d.Weekly == nil || *d.Weekly || current().WeeklyOn() || d.Machine != "studio" || d.Launcher != "claude" || d.Model != "a-model" || d.Limits.DailyTopics != 5 || d.Limits.WeeklyOps != 60 {
		t.Fatalf("PUT: %d %+v", code, d)
	}
	if code, d = put(`{"enabled":true}`); code != 200 || d.Weekly == nil || d.Machine != "studio" || d.Model != "a-model" { // not sent: as they were
		t.Fatalf("a PUT of the switch alone: %d %+v", code, d)
	}
	if code, _ = put(`{"enabled":true,"weekly":true,"expected_weekly":null}`); code != 409 { // it is false, not unset
		t.Fatalf("expected_weekly null against false: HTTP %d", code)
	}
	if code, d = put(`{"enabled":true,"weekly":null,"expected_weekly":false}`); code != 200 || d.Weekly != nil || !current().WeeklyOn() {
		t.Fatalf("weekly back to following the switch: %d %+v", code, d)
	}
	if code, _ = put(`{"enabled":true,"weekly":true,"expected_weekly":false}`); code != 409 { // unset, not false
		t.Fatalf("expected_weekly false against unset: HTTP %d", code)
	}
	if code, d = put(`{"enabled":false,"expected_weekly":null}`); code != 200 || current().WeeklyOn() {
		t.Fatalf("the switch off: %d %+v", code, d)
	}
	if code, d = put(`{"enabled":true,"machine":"","launcher":""}`); code != 200 || d.Machine != "" || d.Launcher != "" {
		t.Fatalf("the computer cleared: %d %+v", code, d)
	}
	for name, body := range map[string]string{
		"weekly not a switch":  `{"enabled":true,"weekly":"yes"}`,
		"a model that is none": `{"enabled":true,"model":"two words"}`,
		"a launcher in spaces": `{"enabled":true,"launcher":" claude"}`,
		"too many minutes":     `{"enabled":true,"limits":{"weekly_minutes":121}}`,
		"no agents":            `{"enabled":true,"limits":{"weekly_agents":-1}}`,
		"a computer too long":  `{"enabled":true,"machine":"` + strings.Repeat("m", 257) + `"}`,
	} {
		if code, _ := put(body); code != 400 {
			t.Errorf("%s: HTTP %d", name, code)
		}
	}
	if code, d = put(`{"enabled":true,"limits":{"weekly_first_ops":150,"weekly_minutes":30}}`); code != 200 || current().WeeklyLimits(true).Ops != 150 || current().WeeklyLimits(false).Minutes != 30 {
		t.Fatalf("weekly limits: %d %+v", code, d.Limits)
	}
	var stored map[string]any
	raw, _ := st.Raw(OrganizingKey)
	if err := json.Unmarshal(raw, &stored); err != nil || stored["weekly"] != nil || stored["machine"] != nil {
		t.Fatalf("the stored document leaves out what is unset: %s", raw)
	}
}

// Wire shapes for the settings endpoint, independent of its in-memory cache.
type kbOrganizingDoc struct {
	Enabled bool `json:"enabled"`
	// Weekly is the weekly pass's own switch: nil follows Enabled; with Enabled off it is off whatever it says.
	Weekly   *bool               `json:"weekly"`
	Machine  string              `json:"machine"`
	Launcher string              `json:"launcher"` // its Claude terminal launcher
	Model    string              `json:"model"`    // the weekly session's model; "" is the launcher's
	Limits   *kbOrganizingLimits `json:"limits"`
}

type kbOrganizingLimits struct {
	DailyTopics        int `json:"daily_topics"`
	DailyCalls         int `json:"daily_calls"`
	WeeklyTopics       int `json:"weekly_topics"`
	WeeklySerialTopics int `json:"weekly_serial_topics"`
	WeeklyAgents       int `json:"weekly_agents"`
	WeeklyFirstOps     int `json:"weekly_first_ops"`
	WeeklyOps          int `json:"weekly_ops"`
	WeeklyMerges       int `json:"weekly_merges"`
	WeeklyFirstTopicKB int `json:"weekly_first_topic_kb"`
	WeeklyTopicKB      int `json:"weekly_topic_kb"`
	WeeklyFirstMainKB  int `json:"weekly_first_main_kb"`
	WeeklyMainKB       int `json:"weekly_main_kb"`
	WeeklyMinutes      int `json:"weekly_minutes"`
}
