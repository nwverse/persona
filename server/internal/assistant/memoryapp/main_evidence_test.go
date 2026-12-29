package memoryapp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLocalFactsPreserveOrder(t *testing.T) {
	rows := []Entry{{record: wire.MemoryEntry{ID: "a", Text: "pump 12345"}}, {record: wire.MemoryEntry{ID: "b", Text: "valve 123456"}}, {record: wire.MemoryEntry{ID: "c", Text: "pump 12345 schedule"}}}
	for _, tc := range []struct {
		q         string
		completed bool
		want      string
	}{
		{"pump schedule", true, ""}, {"pump schedule", false, "abc"}, {"pump schedule 12345", true, "ac"}, {"pump schedule 12345", false, "ac"},
	} {
		var got string
		for _, row := range LocalFacts(tc.q, append([]Entry(nil), rows...), tc.completed) {
			got += row.ID()
		}
		if got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
}

func TestDecisionListWordBoundaries(t *testing.T) {
	if !DecisionRelevant("Atlas supports Export、Import、Validate", "Atlas Import") {
		t.Fatal("joined separate command names")
	} // i18n-ignore
}

func TestWorkerDenseScopeRanking(t *testing.T) {
	for _, slug := range []string{"sample-orchard", "sample_orchard"} {
		var rows []Entry
		for i := 0; i < 15; i++ {
			text := "Orchard furnace log " + strconv.Itoa(i)
			if i == 0 {
				text = "Orchard calendar"
			}
			if i == 14 {
				text = "Orchard furnace pressure threshold"
			}
			row, ok, _ := FromWire(wire.MemoryEntry{ID: strconv.Itoa(i), Text: text, Subjects: []string{"orchard"}, Layer: "fact", Status: "active", SourceRef: "project:" + slug, Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: wire.MemoryPlaceID(slug)}}}})
			if !ok {
				t.Fatal("bad fixture")
			}
			rows = append(rows, row)
		}
		const q = "Orchard furnace pressure threshold"
		got := RankedWorkerFacts(q, ProjectWorkerCandidates(q, rows))
		if len(got) != 14 || !strings.Contains(got[0].Assistant("").Text, "threshold") {
			t.Errorf("lost tail or included scope-only fact: %d", len(got))
		}
	}
}

func TestWorkerProjectNameIsNotTaskEvidence(t *testing.T) {
	row, ok, _ := FromWire(wire.MemoryEntry{ID: "item", Text: "Orchard planting", Layer: "fact", Status: "active", SourceRef: "project:orchard", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "orchard"}}}})
	if !ok {
		t.Fatal("bad fixture")
	}
	if len(ProjectWorkerCandidates("orchard", []Entry{row})) != 0 {
		t.Fatal("scope alone selected unrelated facts")
	}
	if len(ProjectWorkerCandidates("", []Entry{row})) != 1 {
		t.Fatal("empty handoff lost fallback")
	}
}

func TestOrderMainFactsKeepsEngineOrder(t *testing.T) {
	row := func(id, text string, inferred bool) Entry {
		w := wire.MemoryEntry{ID: id, Layer: "fact", Status: "active", SourceRef: "projects/example/summary.md", Text: text, Observation: inferred}
		if inferred {
			w.SourceRefs = []string{w.SourceRef}
		}
		e, ok, _ := FromWire(w)
		if !ok {
			t.Fatal("invalid fixture")
		}
		return e
	}
	engine := []Entry{row("a", "Turn the red lever.", true), row("b", "Pressure is 2 bar.", false), row("c", "Ask Rowan first.", true), row("a2", "turn the red lever", false)}
	local := []Entry{row("rule", "Drain the hose.", false), row("copy", "Pressure is 2 bar", false)}
	for _, tc := range []struct {
		engine, local []Entry
		want          string
	}{
		{engine, nil, "a b c"},
		{engine, local, "a b rule c"},
		{engine, []Entry{local[0], row("second", "Check the gauge.", false)}, "a b rule c second"},
		{engine[:1], local, "a rule copy"},
		{nil, local, "rule copy"},
		{nil, nil, ""},
	} {
		var got []string
		for _, e := range OrderMainFacts(tc.engine, tc.local) {
			got = append(got, e.ID())
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("got %v, want %q", got, tc.want)
		}
	}
}
