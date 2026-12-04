package extwire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/jsonsubset"
)

// TestExtensionScheduleViewsRoundTrip reads every case of spec/fixtures/extension-schedules/views.json (#13402):
// each expected.view decodes into the generated ExtensionScheduleView with unknown fields refused, marshals back as
// the same JSON values (no field lost, renamed or added, and every time written the way Go writes it), and holds to
// schema/wire/extension-schedules.schema.json. The six cases pin the on/off/held states, both rule kinds, the
// ok/failed/running/skipped outcomes and both skip reasons; the generated closed enum also declares
// "interrupted", which no fixture case uses.
func TestExtensionScheduleViewsRoundTrip(t *testing.T) {
	root := extensionSchedulesSchema(t)
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "extension-schedules", "views.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name     string `json:"name"`
			Expected struct {
				View json.RawMessage `json:"view"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) != 6 {
		t.Fatalf("extension-schedules/views.json has %d cases, want 6", len(doc.Cases))
	}

	seenState := map[ExtensionScheduleState]bool{}
	seenKind := map[ExtensionScheduleRuleKind]bool{}
	seenStatus := map[ExtensionScheduleRunStatus]bool{}
	seenSkip := map[ExtensionScheduleSkipReason]bool{}

	for _, c := range doc.Cases {
		var view ExtensionScheduleView
		dec := json.NewDecoder(bytes.NewReader(c.Expected.View))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&view); err != nil {
			t.Fatalf("%s: decode: %v", c.Name, err)
		}
		if !view.State.Valid() {
			t.Errorf("%s: invalid state %q", c.Name, view.State)
		}
		if !view.Rule.Kind.Valid() {
			t.Errorf("%s: invalid rule kind %q", c.Name, view.Rule.Kind)
		}
		seenState[view.State] = true
		seenKind[view.Rule.Kind] = true
		if view.LastRun != nil {
			run := view.LastRun
			if !run.Status.Valid() {
				t.Errorf("%s: invalid run status %q", c.Name, run.Status)
			}
			seenStatus[run.Status] = true
			if run.SkipReason != "" {
				if !run.SkipReason.Valid() {
					t.Errorf("%s: invalid skip reason %q", c.Name, run.SkipReason)
				}
				seenSkip[run.SkipReason] = true
			}
		}

		out, err := json.Marshal(view)
		if err != nil {
			t.Fatalf("%s: marshal: %v", c.Name, err)
		}
		var want, got any
		if err := json.Unmarshal(c.Expected.View, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s: round-trip mismatch\n want %s\n got  %s", c.Name, c.Expected.View, out)
		}
		if problem := checkExtensionSchedulesSchema(t, root, "ExtensionScheduleView", out); problem != "" {
			t.Errorf("%s: schema violation: %s", c.Name, problem)
		}
	}

	for _, want := range []ExtensionScheduleState{
		ExtensionScheduleStateOn, ExtensionScheduleStateOff, ExtensionScheduleStateHeld,
	} {
		if !seenState[want] {
			t.Errorf("extension-schedules/views.json misses state %q", want)
		}
	}
	for _, want := range []ExtensionScheduleRuleKind{
		ExtensionScheduleRuleKindInterval, ExtensionScheduleRuleKindCron,
	} {
		if !seenKind[want] {
			t.Errorf("extension-schedules/views.json misses rule kind %q", want)
		}
	}
	for _, want := range []ExtensionScheduleRunStatus{
		ExtensionScheduleRunStatusOk, ExtensionScheduleRunStatusFailed,
		ExtensionScheduleRunStatusSkipped, ExtensionScheduleRunStatusRunning,
	} {
		if !seenStatus[want] {
			t.Errorf("extension-schedules/views.json misses run status %q", want)
		}
	}
	for _, want := range []ExtensionScheduleSkipReason{
		ExtensionScheduleSkipReasonMissed, ExtensionScheduleSkipReasonUnavailable,
	} {
		if !seenSkip[want] {
			t.Errorf("extension-schedules/views.json misses skip reason %q", want)
		}
	}
	for _, v := range ExtensionScheduleRunStatuses {
		if !v.Valid() {
			t.Errorf("generated run status %q is not Valid", v)
		}
	}
}

// extensionSchedulesSchema compiles schema/wire/extension-schedules.schema.json for jsonsubset checks.
func extensionSchedulesSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "wire", "extension-schedules.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := jsonsubset.Compile(data)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// checkExtensionSchedulesSchema reports what in raw does not hold to the named definition, "" when it all does.
func checkExtensionSchedulesSchema(t *testing.T, root map[string]any, def string, raw []byte) string {
	t.Helper()
	v, err := jsonsubset.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := root["$defs"].(map[string]any)[def].(map[string]any)
	if schema == nil {
		t.Fatalf("no definition %s", def)
	}
	return jsonsubset.ValidateAt(root, schema, v, "$", 0)
}
