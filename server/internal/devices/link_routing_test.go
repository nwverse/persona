package devices

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func newLinkRoutingMux(t *testing.T) (*Devices, *settingsStore, http.Handler) {
	t.Helper()
	d := newTestDevices(t)
	st := &settingsStore{vals: map[string][]byte{}}
	d.opts.Store = st
	mux := http.NewServeMux()
	d.linkRoutingRoutes(mux)
	return d, st, mux
}

func serveLink(t *testing.T, h http.Handler, method, path, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	h.ServeHTTP(rec, r)
	return rec
}

func TestLinkRoutingConfigDefaultAndRevision(t *testing.T) {
	_, st, h := newLinkRoutingMux(t)

	rec := serveLink(t, h, "GET", "/api/v1/link-routing/config", "", "")
	if rec.Code != 200 {
		t.Fatalf("GET default: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":0`) || !strings.Contains(rec.Body.String(), `"default_action":"open_local"`) {
		t.Fatalf("unexpected default body %s", rec.Body.String())
	}

	body := `{"revision":0,"default_action":"ask","rules":[{"id":"r1","action":"open_machine","target_machine_id":"mac","host_pattern":"^example\\.com$","priority":5}]}`
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":1`) {
		t.Fatalf("revision not incremented: %s", rec.Body.String())
	}
	if st.puts != 1 {
		t.Fatalf("expected one settings write, got %d", st.puts)
	}

	// Stale revision is a 409 and does not write.
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"revision_conflict"`) {
		t.Fatalf("conflict code missing: %s", rec.Body.String())
	}
	if st.puts != 1 {
		t.Fatalf("stale write must not persist, puts=%d", st.puts)
	}
}

func TestLinkRoutingConfigValidation(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)

	cases := []struct {
		name string
		body string
		code string
	}{
		{"bad default action", `{"revision":0,"default_action":"weird","rules":[]}`, "link_routing_invalid"},
		{"bad regex", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","host_pattern":"["}]}`, "link_routing_invalid"},
		{"machine rule without target", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_machine"}]}`, "link_routing_invalid"},
		{"in-app mode without target", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_machine","open_mode":"in_app"}]}`, "link_routing_invalid"},
		{"in-app mode on ask", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","target_machine_id":"mac","open_mode":"in_app"}]}`, "link_routing_invalid"},
		{"open mode on open_local", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_local","open_mode":"browser"}]}`, "link_routing_invalid"},
		{"unknown open mode", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_machine","target_machine_id":"mac","open_mode":"weird"}]}`, "link_routing_invalid"},
		{"removed open_in_app action", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_in_app","target_machine_id":"mac"}]}`, "link_routing_invalid"},
		{"session without source", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","session_id":"s1"}]}`, "link_routing_invalid"},
		{"duplicate ids", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask"},{"id":"r","action":"ask"}]}`, "link_routing_invalid"},
		{"whitespace in machine id", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","source_machine_id":"m 1"}]}`, "link_routing_invalid"},
		{"whitespace in rule id", `{"revision":0,"default_action":"open_local","rules":[{"id":"r 1","action":"ask"}]}`, "link_routing_invalid"},
	}
	for _, tc := range cases {
		rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", tc.body, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 101 rules rejected.
	var b strings.Builder
	b.WriteString(`{"revision":0,"default_action":"open_local","rules":[`)
	for i := 0; i < 101; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"r` + itoaTest(i) + `","action":"ask"}`)
	}
	b.WriteString(`]}`)
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", b.String(), "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("101 rules: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLinkRoutingConfigRejectsReadOnlyRole(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	body := `{"revision":0,"default_action":"open_local","rules":[]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "readonly")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("readonly PUT: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLinkRoutingConfigAutoIDsAndOpaqueBrowser(t *testing.T) {
	_, st, h := newLinkRoutingMux(t)
	body := `{"revision":0,"default_action":"open_local","rules":[{"action":"ask","browser_id":"chromium-x","profile_id":"p1"}]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"id":"rule_`) {
		t.Fatalf("server should assign a rule id: %s", rec.Body.String())
	}

	// A path-like browser id is rejected: rules never store local paths.
	bad := `{"revision":1,"default_action":"open_local","rules":[{"id":"r","action":"open_machine","target_machine_id":"m","browser_id":"/Users/x/Chrome"}]} `
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", bad, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("path browser id: %d %s", rec.Code, rec.Body.String())
	}
	_ = st
}

func TestLinkRoutingConfigHostPatternIsCaseInsensitive(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	// The client matcher uses the JS "i" flag; the server must compile the same case-insensitive semantics.
	body := `{"revision":0,"default_action":"open_local","rules":[{"id":"r1","action":"ask","host_pattern":"EXAMPLE\\.COM"}]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("mixed-case host pattern should compile: %d %s", rec.Code, rec.Body.String())
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func TestLinkRoutingPortZeroAndPatternSubset(t *testing.T) {
	base := func() linkwire.LinkRoutingConfigInput {
		return linkwire.LinkRoutingConfigInput{
			Revision:      0,
			DefaultAction: linkwire.LinkRoutingDefaultChoiceAsk,
			Rules:         []linkwire.LinkRoutingRuleInput{},
		}
	}
	// Omitted port decodes to zero and is valid.
	in := base()
	in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: `^example\.com$`}}
	if _, err := validateLinkRoutingInput(in); err != nil {
		t.Fatalf("omitted port should be valid: %v", err)
	}
	// Explicit port 0 is rejected even though the generated int also decodes an omitted port to 0.
	in.Rules[0].Port = 0
	if _, err := validateLinkRoutingInput(in, map[int]bool{0: true}); err == nil {
		t.Fatal("explicit port 0 must be rejected")
	}
	// RE2-only constructs are rejected for JS parity.
	for _, pattern := range []string{`\Aexample`, `example\z`, `(?i)example`, `(?P<host>example)`} {
		in := base()
		in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: pattern}}
		if _, err := validateLinkRoutingInput(in); err == nil {
			t.Fatalf("pattern %q should be rejected", pattern)
		}
	}
	// Common safe constructs are accepted.
	for _, pattern := range []string{`^example\.com$`, `(?:^|\.)example\.com$`, `[a-z0-9-]+\.example\.com`} {
		in := base()
		in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: pattern}}
		if _, err := validateLinkRoutingInput(in); err != nil {
			t.Fatalf("pattern %q should be accepted: %v", pattern, err)
		}
	}
}

func TestLinkRoutingRulesFieldRequired(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	base := `{"revision":0,"default_action":"open_local"`
	cases := []struct {
		name string
		body string
		want int
	}{
		{"missing rules", base + `}`, http.StatusBadRequest},
		{"null rules", base + `,"rules":null}`, http.StatusBadRequest},
		{"explicit empty array", base + `,"rules":[]}`, http.StatusOK},
	}
	for _, tc := range cases {
		rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", tc.body, "")
		if rec.Code != tc.want {
			t.Errorf("%s: want %d, got %d: %s", tc.name, tc.want, rec.Code, rec.Body.String())
		}
	}
}

func TestLinkRoutingUnicodeAndPOSIXClassesRejected(t *testing.T) {
	for _, pattern := range []string{
		`\p{L}`, `\P{L}`, `\pL`, `\PL`,
		`[[:alpha:]]`, `[[:digit:]]`, `[a-z[:^digit:]]`,
	} {
		if err := validateHostPatternSubset(pattern); err == nil {
			t.Fatalf("pattern %q should be rejected", pattern)
		}
	}
}

func TestLinkRoutingInAppRuleAccepted(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	body := `{"revision":0,"default_action":"open_local","rules":[{"id":"r_app","action":"open_machine","open_mode":"in_app","target_machine_id":"macbook","host_pattern":"^docs\\.example\\.com$","allow_private_network":true}]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"action":"open_machine"`) || !strings.Contains(rec.Body.String(), `"open_mode":"in_app"`) || !strings.Contains(rec.Body.String(), `"target_machine_id":"macbook"`) {
		t.Fatalf("in-app rule: %d %s", rec.Code, rec.Body.String())
	}
}

// TestLinkRoutingOpenModeProperty covers the closed open_mode parser and its action/target constraints, along with
// opaque IDs and canonical persistence through the stored JSON shape.
func TestLinkRoutingOpenModeProperty(t *testing.T) {
	actions := []linkwire.LinkRoutingRuleKind{
		linkwire.LinkRoutingRuleKindOpenMachine,
		linkwire.LinkRoutingRuleKindOpenLocal,
		linkwire.LinkRoutingRuleKindAsk,
		"open_in_app", "", "weird",
	}
	openModes := []linkwire.LinkRoutingOpenMode{
		"",
		linkwire.LinkRoutingOpenModeBrowser,
		linkwire.LinkRoutingOpenModeInApp,
		"weird", "OPEN_MACHINE",
	}
	rapid.Check(t, func(t *rapid.T) {
		action := rapid.SampledFrom(actions).Draw(t, "action")
		openMode := rapid.SampledFrom(openModes).Draw(t, "open_mode")
		hasTarget := rapid.Bool().Draw(t, "has_target")
		target := ""
		if hasTarget {
			target = rapid.SampledFrom([]string{"macbook", "m-1", "机器-2"}).Draw(t, "target")
		}
		id := rapid.SampledFrom([]string{"", "r1", "rule-opaque"}).Draw(t, "id")
		browserID := rapid.SampledFrom([]string{"", "chromium-chrome", "browser:1"}).Draw(t, "browser")
		profileID := rapid.SampledFrom([]string{"", "chromium-default", "profile/1"}).Draw(t, "profile")
		if rapid.Bool().Draw(t, "bad_path_browser") {
			browserID = rapid.SampledFrom([]string{"/Users/x/Chrome", `C:\Chrome`, "bad\\id"}).Draw(t, "bad_browser")
		}
		if rapid.Bool().Draw(t, "bad_space_id") {
			id = rapid.SampledFrom([]string{"r 1", "r\t1", "r\x7f1"}).Draw(t, "bad_id")
		}
		rule := linkwire.LinkRoutingRuleInput{
			ID:              linkwire.LinkRoutingRuleID(id),
			Action:          action,
			TargetMachineID: wireids.MachineID(target),
			OpenMode:        openMode,
			BrowserID:       linkwire.LinkRoutingBrowserID(browserID),
			ProfileID:       linkwire.LinkRoutingProfileID(profileID),
		}
		in := linkwire.LinkRoutingConfigInput{
			DefaultAction: linkwire.LinkRoutingDefaultChoiceOpenLocal,
			Rules:         []linkwire.LinkRoutingRuleInput{rule},
		}
		actionValid := action.Valid()
		openModeValid := openMode == "" || openMode.Valid()
		browserValid := browserID == "" || (!strings.ContainsAny(browserID, `/\`) && !hasControl(browserID))
		profileValid := profileID == "" || !strings.ContainsAny(profileID, `/\`)
		idValid := id == "" || validateLinkRoutingRuleID(id) == nil
		openModeOK := openMode == "" ||
			(openMode.Valid() && action == linkwire.LinkRoutingRuleKindOpenMachine && target != "")
		wantOK := actionValid && openModeValid && openModeOK &&
			browserValid && profileValid && idValid &&
			!(action == linkwire.LinkRoutingRuleKindOpenMachine && target == "")
		cfg, err := validateLinkRoutingInput(in)
		if !wantOK {
			if err == nil || !errors.Is(err, errLinkRoutingInvalid) {
				t.Fatalf("action=%q open_mode=%q target=%q id=%q browser=%q profile=%q: want invalid error, got cfg=%+v err=%v", action, openMode, target, id, browserID, profileID, cfg, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("action=%q open_mode=%q target=%q id=%q browser=%q profile=%q: want accepted, got %v", action, openMode, target, id, browserID, profileID, err)
		}
		if len(cfg.Rules) != 1 {
			t.Fatalf("canonical rules = %d, want 1", len(cfg.Rules))
		}
		got := cfg.Rules[0]
		if got.Action != action || got.TargetMachineID != wireids.MachineID(target) || got.OpenMode != openMode ||
			got.BrowserID != linkwire.LinkRoutingBrowserID(browserID) || got.ProfileID != linkwire.LinkRoutingProfileID(profileID) {
			t.Fatalf("canonical rule mismatch: got %+v input %+v", got, rule)
		}
		if id != "" && got.ID != linkwire.LinkRoutingRuleID(id) {
			t.Fatalf("explicit rule id not preserved: got %q want %q", got.ID, id)
		}
		if id == "" && (got.ID == "" || validateLinkRoutingRuleID(string(got.ID)) != nil) {
			t.Fatalf("auto rule id is not canonical: %q", got.ID)
		}
		// Persist through the real settings write path, then reload through a fresh manager (marshaled JSON row).
		store := &settingsStore{vals: map[string][]byte{}}
		writer := &Devices{opts: Options{Store: store}}
		if _, err := writer.putLinkRoutingConfig(context.Background(), in, nil); err != nil {
			t.Fatalf("putLinkRoutingConfig: %v", err)
		}
		reader := &Devices{opts: Options{Store: store}}
		stored, err := reader.linkRoutingConfig(context.Background())
		if err != nil {
			t.Fatalf("reload persisted config: %v", err)
		}
		if len(stored.Rules) != 1 || stored.Rules[0].OpenMode != openMode ||
			stored.Rules[0].Action != action || stored.Rules[0].TargetMachineID != wireids.MachineID(target) {
			t.Fatalf("persisted rule changed after reload: got %+v want %+v", stored.Rules, got)
		}
		if id != "" && stored.Rules[0].ID != linkwire.LinkRoutingRuleID(id) {
			t.Fatalf("persisted explicit rule id changed: got %q want %q", stored.Rules[0].ID, id)
		}
		if id == "" && (stored.Rules[0].ID == "" || validateLinkRoutingRuleID(string(stored.Rules[0].ID)) != nil) {
			t.Fatalf("persisted auto rule id is not canonical: %q", stored.Rules[0].ID)
		}
	})
}
