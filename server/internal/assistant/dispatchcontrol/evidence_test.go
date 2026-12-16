package dispatchcontrol

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestDispatchExistingArchitectureRole(t *testing.T) {
	tiers := map[string]assistantwire.ModelTier{"core": {Launcher: "a", Model: "default"}}
	if Role("complex_plan", "", tiers) != "" {
		t.Fatal("created absent preset")
	}
	tiers["architecture"] = assistantwire.ModelTier{Candidates: []assistantwire.TierCandidate{{Launcher: "a", Model: "first"}, {Launcher: "b", Model: "second"}}}
	for kind, want := range map[string]string{"complex_plan": "architecture", "architecture": "architecture", "plan": "core", "research": "core", "unknown": ""} {
		if got := Role(kind, "", tiers); got != want {
			t.Errorf("%s got %q", kind, got)
		}
	}
}

func TestDispatchEvidenceBounds(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(time.Minute)
	a := db.TodoAgentRow{MachineID: "box", SessionID: "sid", LinkedAt: start, ReleasedAt: &end}
	want := Receipt{Request: "req", Model: "model", Effort: "high"}
	for _, tc := range []struct {
		at           time.Time
		source       string
		got          Receipt
		valid, known bool
	}{
		{start, "header", want, true, true}, {end, "header", want, false, false},
		{start, "usage_event", Receipt{Request: "other", Model: "model"}, true, false},
		{start, "session", want, true, false}, {start, "none", Receipt{}, true, false},
	} {
		row, ok := Evidence(a, "todo", "attempt", "key", tc.at, want, tc.got, tc.source)
		if ok != tc.valid || (row["served_model"] != nil) != tc.known || row["request_id"] == "req" {
			t.Fatal(row)
		}
	}
}
