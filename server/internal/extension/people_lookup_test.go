package extension

import (
	"strings"
	"testing"
)

// The people_lookup point (docs/extensions/extensions.md "Looking up people"): an id, an optional display name and
// optional explicit source prefixes. It needs the program to speak the protocol.
func TestPeopleLookupPoint(t *testing.T) {
	rpc := func(items []any) []byte {
		return with(t, func(m map[string]any) {
			m["runtime"] = map[string]any{"command": "bin/x", "rpc": "stdio"}
			m["contributes"] = map[string]any{"people_lookup": items}
		})
	}
	m, err := Parse(rpc([]any{
		map[string]any{"id": "directory"},
		map[string]any{"id": "github", "name": "GitHub", "prefixes": []any{"github", "gh"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Items("people_lookup"); strings.Join(got, ",") != "directory,github" {
		t.Fatalf("items %v", got)
	}
	if got := m.PeopleLookups(); len(got) != 2 || got[1].Name != "GitHub" || len(got[1].Prefixes) != 2 {
		t.Fatalf("PeopleLookups = %+v", got)
	}
	p := Points["people_lookup"]
	if p.Version != 1 || p.Namespace != "people_lookup" || !p.NeedsRPC || p.NeedsHTTP {
		t.Fatalf("%+v", p)
	}
	if PointVersions()["people_lookup"] != 1 {
		t.Fatal("the point's version goes to the programs")
	}

	for name, items := range map[string][]any{
		"empty list":        {},
		"bad id":            {map[string]any{"id": "Bad ID"}},
		"id too long":       {map[string]any{"id": strings.Repeat("a", 65)}},
		"no id":             {map[string]any{"name": "x"}},
		"duplicate id":      {map[string]any{"id": "dir"}, map[string]any{"id": "dir"}},
		"unknown field":     {map[string]any{"id": "dir", "extra": true}},
		"blank name":        {map[string]any{"id": "dir", "name": "   "}},
		"empty prefixes":    {map[string]any{"id": "dir", "prefixes": []any{}}},
		"duplicate prefix":  {map[string]any{"id": "dir", "prefixes": []any{"gh", "gh"}}},
		"bad prefix":        {map[string]any{"id": "dir", "prefixes": []any{"Bad!"}}},
		"too many prefixes": {map[string]any{"id": "dir", "prefixes": []any{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}}},
	} {
		if _, err := Parse(rpc(items)); err == nil {
			t.Errorf("%s: unexpectedly accepted", name)
		}
	}
	if _, err := Parse(with(t, func(m map[string]any) {
		m["runtime"] = map[string]any{"command": "bin/x", "rpc": "none"}
		m["contributes"] = map[string]any{"people_lookup": []any{map[string]any{"id": "dir"}}}
	})); err == nil || !strings.Contains(err.Error(), "people_lookup") {
		t.Fatalf("people_lookup without rpc: %v", err)
	}
}
