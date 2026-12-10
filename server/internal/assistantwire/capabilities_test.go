package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestCapabilityVisibilityValid(t *testing.T) {
	for _, v := range []CapabilityVisibility{CapabilityVisibilityAllowed, CapabilityVisibilityDisabled, "", "unknown"} {
		want := v == CapabilityVisibilityAllowed || v == CapabilityVisibilityDisabled
		if v.Valid() != want {
			t.Fatalf("%q.Valid() = %v, want %v", v, v.Valid(), want)
		}
	}
}

func TestCapabilityUsageVisibilityJSON(t *testing.T) {
	for _, v := range []CapabilityVisibility{CapabilityVisibilityAllowed, CapabilityVisibilityDisabled, ""} {
		t.Run(string(v), func(t *testing.T) {
			data, err := json.Marshal(CapabilityUsageEntry{Visibility: v})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, present := fields["visibility"]; present != (v != "") {
				t.Fatalf("visibility presence for %q: %s", v, data)
			}
			if _, present := fields["visibility_disabled"]; present {
				t.Fatalf("legacy visibility flag: %s", data)
			}
			if v != "" {
				var got string
				if err := json.Unmarshal(fields["visibility"], &got); err != nil || got != string(v) {
					t.Fatalf("visibility = %q, err = %v", got, err)
				}
			}
			var roundTrip CapabilityUsageEntry
			if err := json.Unmarshal(data, &roundTrip); err != nil || roundTrip.Visibility != v {
				t.Fatalf("round trip = %+v, err = %v", roundTrip, err)
			}
		})
	}
}
