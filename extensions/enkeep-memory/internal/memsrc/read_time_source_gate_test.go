package memsrc

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestReadTimeSourceGateAcrossMemsrcExits(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const day = "2026-12-20"
	aiEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/kiln-dispatch", Day: day, N: 1,
		Role: "other", Authority: entry.AuthAutomatedDispatch, Quote: "Automated kiln patrol notice.",
	}
	ownerEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/kiln-owner", Day: day, N: 2,
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		Quote: "Check kiln door latch before firing.",
	}
	unvEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/kiln-legacy", Day: day, N: 3,
		Speaker: norm.UnverifiedSpeaker, Quote: "Legacy sender unresolved.",
	}

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-synth-all-ai": {
			ID: "e-synth-all-ai", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.Behavior, Domain: entry.Work, First: day, Last: day, Count: 3, Tagged: true,
			Text:     "Always echo automated kiln checklist headers before summarizing.",
			Evidence: []entry.Evidence{aiEv},
		},
		"e-synth-mixed": {
			ID: "e-synth-mixed", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.Behavior, Domain: entry.Work, First: day, Last: day, Count: 3, Tagged: true,
			Text:     "Always verify kiln door latches before starting a firing cycle.",
			Evidence: []entry.Evidence{aiEv, ownerEv},
		},
		"e-synth-unverified": {
			ID: "e-synth-unverified", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.Behavior, Domain: entry.Work, First: day, Last: day, Count: 3, Tagged: true,
			Text:     "Keep stoneware glaze buckets covered between studio shifts.",
			Evidence: []entry.Evidence{aiEv, unvEv},
		},
		"e-synth-world-ai": {
			ID: "e-synth-world-ai", Facet: entry.World, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.Behavior, Domain: entry.Work, First: day, Last: day, Count: 3, Tagged: true,
			Text:     "North studio kiln thermostat displays temperature in Celsius.",
			Evidence: []entry.Evidence{aiEv},
		},
	}}

	wantStatus := map[string]string{
		"e-synth-all-ai":     "candidate",
		"e-synth-mixed":      "active",
		"e-synth-unverified": "active",
		"e-synth-world-ai":   "active",
	}
	for id, want := range wantStatus {
		if got := StatusInState(st, st.Entries[id]); got != want {
			t.Fatalf("StatusInState(%s) = %q, want %q", id, got, want)
		}
	}

	page, _, err := HubPageWith(st, nil, nil, Params{Limit: 100, AsOfDay: day})
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(map[string]bool, len(page.Entries))
	for _, it := range page.Entries {
		delivered[it.ID] = true
	}
	if delivered["e-synth-all-ai"] {
		t.Fatal("all-AI work-method entry leaked into HubPageWith")
	}
	for _, id := range []string{"e-synth-mixed", "e-synth-unverified", "e-synth-world-ai"} {
		if !delivered[id] {
			t.Fatalf("expected %s in HubPageWith, delivered=%v", id, delivered)
		}
	}

	standing, _ := CompileResidentWithOptions(st, nil, 4096, CompileOptions{AsOfDay: day})
	if slices.ContainsFunc(standing, func(c Candidate) bool { return c.ID == "e-synth-all-ai" }) {
		t.Fatal("all-AI work-method entry leaked into resident standing")
	}
	if reason := standingForbiddenReason(st, st.Entries["e-synth-all-ai"], false); reason != entry.ExitReasonUntrustedAgentOnly {
		t.Fatalf("standingForbiddenReason(all-AI) = %q, want %q", reason, entry.ExitReasonUntrustedAgentOnly)
	}
}
