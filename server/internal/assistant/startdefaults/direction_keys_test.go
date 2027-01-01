package startdefaults

import (
	"encoding/json"
	"testing"
)

// A rule whose directions are all refused goes with them: with none left it would fit every task.
func TestRuleWithoutItsDirectionsFitsNothing(t *testing.T) {
	read := func(raw string) Policy {
		t.Helper()
		p, _, err := ReadPolicy(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	leads := map[string]string{"x": "y", "own": "x"}
	shown := func(key string) (string, bool) { lead, ok := leads[key]; return lead, ok }
	p := read(`{"rules":[{"applies_when":{"directions":["gone"]},"then":{"effort":"low"}},
		{"applies_when":{"directions":["gone","x"]},"then":{"effort":"high"}},{"applies_when":{"role":"worker"},"then":{"effort":"max"}}]}`)
	got := p.Shown(shown)
	for _, tc := range []struct{ direction, role, want string }{{"y", "", "high"}, {"x", "", ""}, {"gone", "", ""}, {"", "", ""}, {"x", "worker", "max"}} {
		if start, _ := got.Fit("", tc.role, false, tc.direction, "", ""); start.Effort() != tc.want {
			t.Errorf("a %q task of %q starts with %q, want %q", tc.role, tc.direction, start.Effort(), tc.want)
		}
	}
	if !p.NamesDirections() || len(p.v.Rules) != 3 || p.v.Rules[1].When.Directions[1] != "x" {
		t.Error("the stored policy was changed in place")
	}
	if alone := read(`{"rules":[{"applies_when":{"directions":["gone"]},"then":{"effort":"low"}}],"by":"x"}`).Shown(shown); !alone.Empty() || alone.Author() != "" {
		t.Errorf("left of a policy for no one: %+v", alone)
	}
	plain := read(`{"rules":[{"applies_when":{"projects":["p"]},"then":{"effort":"low"}}],"by":"x"}`)
	before, _ := json.Marshal(plain)
	if after, _ := json.Marshal(plain.Shown(shown)); string(after) != string(before) || plain.NamesDirections() {
		t.Errorf("a policy without directions reads %s, was %s", after, before)
	}
}
