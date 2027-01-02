package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeviceCallBackfillWireCompatibility(t *testing.T) {
	var legacy DeviceCall
	if err := json.Unmarshal([]byte(`{"device":"m1","method":"session.items","params":{"session_id":"s1","after_seq":0,"limit":500}}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy DeviceCall: %v", err)
	}
	if legacy.Backfill {
		t.Fatal("legacy DeviceCall without backfill field must default to Backfill=false")
	}

	fgBytes, err := json.Marshal(DeviceCall{
		Device: "m1",
		Method: "session.items",
		Params: json.RawMessage(`{"session_id":"s1","after_seq":0,"limit":500}`),
	})
	if err != nil {
		t.Fatalf("marshal foreground DeviceCall: %v", err)
	}
	if strings.Contains(string(fgBytes), `"backfill"`) {
		t.Fatalf("foreground DeviceCall should omit backfill field, got %s", fgBytes)
	}

	bgBytes, err := json.Marshal(DeviceCall{
		Device:   "m1",
		Method:   "session.items",
		Params:   json.RawMessage(`{"session_id":"s1","after_seq":0,"limit":500}`),
		Backfill: true,
	})
	if err != nil {
		t.Fatalf("marshal backfill DeviceCall: %v", err)
	}
	var roundTrip DeviceCall
	if err := json.Unmarshal(bgBytes, &roundTrip); err != nil {
		t.Fatalf("unmarshal backfill DeviceCall: %v", err)
	}
	if !roundTrip.Backfill {
		t.Fatalf("expected round-tripped Backfill=true, got %+v (wire=%s)", roundTrip, bgBytes)
	}
}
