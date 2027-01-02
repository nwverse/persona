package overview

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestOverviewReadTimeSourceGateFourCases(t *testing.T) {
	const day = "2026-12-20"
	aiEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/bakery-dispatch", Day: day, N: 1,
		Role: "other", Authority: entry.AuthAutomatedDispatch, Quote: "Automated bakery timer alert.",
	}
	ownerEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/bakery-owner", Day: day, N: 2,
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		Quote: "Check oven steam valve before loading rye loaves.",
	}
	unvEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/bakery-legacy", Day: day, N: 3,
		Speaker: norm.UnverifiedSpeaker, Quote: "Unresolved sender.",
	}

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-ai-work": {
			ID: "e-ai-work", Facet: entry.Interaction, Status: entry.Stable, Last: day, Tagged: true,
			Text: "Always prefix automated bakery alerts.", Evidence: []entry.Evidence{aiEv},
		},
		"e-mixed-work": {
			ID: "e-mixed-work", Facet: entry.Interaction, Status: entry.Stable, Last: day, Tagged: true,
			Text: "Always check oven steam valves before loading loaves.", Evidence: []entry.Evidence{aiEv, ownerEv},
		},
		"e-unv-work": {
			ID: "e-unv-work", Facet: entry.Interaction, Status: entry.Stable, Last: day, Tagged: true,
			Text: "Keep sourdough starter jars labeled by date.", Evidence: []entry.Evidence{aiEv, unvEv},
		},
		"e-ai-world": {
			ID: "e-ai-world", Facet: entry.World, Status: entry.Stable, Last: day, Tagged: true,
			Text: "Deck oven B uses a cast-iron hearth plate.", Evidence: []entry.Evidence{aiEv},
		},
		"e-ai-persona": {
			ID: "e-ai-persona", Facet: entry.Persona, Status: entry.Stable, Last: day, Tagged: true,
			Text: "Prefers automated bakery patrol summaries.", Evidence: []entry.Evidence{aiEv},
		},
	}}

	s := newState()
	s.Patterns["ov:aiwork01"] = &Pattern{
		ID: "ov:aiwork01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Always prefix automated bakery alerts.", EvidenceIDs: []string{"e-ai-work"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:mix01"] = &Pattern{
		ID: "ov:mix01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Always check oven steam valves before loading loaves.", EvidenceIDs: []string{"e-mixed-work"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:unv01"] = &Pattern{
		ID: "ov:unv01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Keep sourdough starter jars labeled by date.", EvidenceIDs: []string{"e-unv-work"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:world01"] = &Pattern{
		ID: "ov:world01", Facet: string(entry.World), Kind: KindPrinciple, Lifecycle: Core,
		Text: "Deck oven B uses a cast-iron hearth plate.", EvidenceIDs: []string{"e-ai-world"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:cold01"] = &Pattern{
		ID: "ov:cold01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Verify flour sack humidity before mixing dough.", EvidenceIDs: []string{"e-ai-work", "e-cold-owner-missing"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:perscold01"] = &Pattern{
		ID: "ov:perscold01", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core,
		Text: "Prefers hand-scored rye crusts over machine slits.", EvidenceIDs: []string{"e-ai-persona", "e-cold-owner-missing"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:userhard01"] = &Pattern{
		ID: "ov:userhard01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Hard: true, HardSource: HardSourceUserConfirmed,
		Text: "Always log proofing box temperature twice daily.", EvidenceIDs: []string{"e-ai-work"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}
	s.Patterns["ov:seedhard01"] = &Pattern{
		ID: "ov:seedhard01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Hard: true, HardSource: HardSourceSeedHard,
		Text: "Always cool brioche pans on brass racks.", EvidenceIDs: []string{"e-ai-work"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: day,
	}

	if got := ExitClass(st, s.Patterns["ov:aiwork01"]); got != ExitClassUntrusted {
		t.Fatalf("ExitClass(all-AI work pattern) = %q, want %q", got, ExitClassUntrusted)
	}
	for _, id := range []string{"ov:mix01", "ov:unv01", "ov:world01", "ov:cold01", "ov:perscold01", "ov:userhard01", "ov:seedhard01"} {
		if got := ExitClass(st, s.Patterns[id]); got == ExitClassUntrusted {
			t.Fatalf("ExitClass(%s) unexpectedly marked untrusted", id)
		}
	}

	for name, ex := range map[string][]memsrc.Extra{
		"legacy":  ExitsWithState(st, s),
		"unified": ExitsWithOptions(st, s, ExitOptions{UnifiedLine: true}),
	} {
		seen := map[string]bool{}
		for _, x := range ex {
			seen[x.Entry.ID] = true
		}
		if seen["ov:pattern:aiwork01"] {
			t.Fatalf("%s: all-AI work-method pattern leaked into overview exits", name)
		}
		for _, id := range []string{
			"ov:pattern:mix01",
			"ov:pattern:unv01",
			"ov:pattern:world01",
			"ov:pattern:cold01",
			"ov:profile:perscold01",
			"ov:pattern:userhard01",
			"ov:pattern:seedhard01",
		} {
			if !seen[id] {
				t.Fatalf("%s: expected %s in overview exits, seen=%v", name, id, seen)
			}
		}
	}

	profItems := OverviewBackedProvider{Snapshot: func() *State { return s }}.Items(st)
	profSeen := map[string]bool{}
	for _, it := range profItems {
		profSeen[it.ID] = true
	}
	if profSeen["ov:aiwork01"] {
		t.Fatal("all-AI work-method pattern leaked into OverviewBackedProvider")
	}
	for _, id := range []string{"ov:mix01", "ov:unv01", "ov:world01", "ov:cold01", "ov:perscold01", "ov:userhard01", "ov:seedhard01"} {
		if !profSeen[id] {
			t.Fatalf("expected %s in OverviewBackedProvider, seen=%v", id, profSeen)
		}
	}
}
