package assistantwire

import (
	"encoding/json"
	"testing"
)

// The stored turn and its deduplication digest are this JSON: a hand-off that picks nothing keeps its earlier bytes.
func TestQueuedHandoffWire(t *testing.T) {
	const old = `{"item":"mail:1","version":"v1","text":"Look","main":true,"mark_done":true}`
	var plain QueuedHandoff
	if err := json.Unmarshal([]byte(old), &plain); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(plain); err != nil || string(raw) != old {
		t.Fatalf("earlier payload became %s, %v", raw, err)
	}
	if plain.PicksStart() || plain.StartsNew() {
		t.Fatalf("earlier payload read as a pick: %+v", plain)
	}

	const picked = `{"item":"mail:1","text":"Look","tier":"review","launcher":"cx","runtime":"codex","channel":"relay","model":"test-codex","effort":"high","service_tier":"priority","machine_id":"desk"}`
	var in QueuedHandoff
	if err := json.Unmarshal([]byte(picked), &in); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(in.WithoutReviewGeneration()); err != nil || string(raw) != picked {
		t.Fatalf("round trip: %s, %v", raw, err)
	}
	got := in.ConversationInput()
	if !in.StartsNew() || got.Prompt != "Look" || got.Launcher != "cx" || got.Runtime != "codex" || got.Channel != "relay" ||
		got.Model != "test-codex" || got.Effort != "high" || got.ServiceTier != "priority" || got.MachineID != "desk" {
		t.Fatalf("conversation input: %+v", got)
	}
	for _, field := range []string{"tier", "launcher", "runtime", "channel", "model", "effort", "service_tier", "machine_id"} {
		var one QueuedHandoff
		if err := json.Unmarshal([]byte(`{"`+field+`":"x"}`), &one); err != nil || !one.PicksStart() {
			t.Errorf("%s alone is a pick: %+v, %v", field, one, err)
		}
		if !QueuedHandoffRawPicksStart([]byte(`{"` + field + `":"x"}`)) {
			t.Errorf("raw %s string should be a pick", field)
		}
		if !QueuedHandoffRawPicksStart([]byte(`{"` + field + `":123}`)) {
			t.Errorf("raw %s non-string should fail closed as a pick", field)
		}
		if QueuedHandoffRawPicksStart([]byte(`{"` + field + `":null}`)) {
			t.Errorf("raw %s null should not be a pick", field)
		}
		if QueuedHandoffRawPicksStart([]byte(`{"` + field + `":"  "}`)) {
			t.Errorf("raw %s blank string should not be a pick", field)
		}
	}
	if QueuedHandoffRawPicksStart([]byte(`{"text":`)) {
		t.Error("malformed JSON should return false")
	}
	if QueuedHandoffRawPicksStart([]byte(`[]`)) {
		t.Error("non-object JSON should return false")
	}
}
