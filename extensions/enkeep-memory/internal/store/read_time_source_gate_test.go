package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func synthAIOnlyEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/orchard-dispatch", Day: day, N: 1,
		Role: "other", Authority: entry.AuthAutomatedDispatch, Quote: "Automated orchard patrol reminder.",
	}
}

func synthOwnerEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/orchard-owner", Day: day, N: 2,
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		Quote: "Check cedar crate humidity before sealing.",
	}
}

func synthUnverifiedEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/orchard-legacy", Day: day, N: 3,
		Speaker: norm.UnverifiedSpeaker, Quote: "Legacy sender unresolved.",
	}
}

func TestEntryAllDefiniteAIGateBoundaries(t *testing.T) {
	st := &State{
		Entries: map[string]*entry.Entry{},
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-dispatched": {SessionClass: entry.SessionDispatchedTask, ByPersona: true},
		},
	}

	t.Run("all AI work-method entry is blocked", func(t *testing.T) {
		for _, facet := range []entry.Facet{entry.Interaction, entry.Workflow, entry.Judgement, entry.Tools, entry.Persona} {
			e := &entry.Entry{
				ID: "e-ai-" + string(facet), Facet: facet, Status: entry.Stable,
				Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-20")},
			}
			if !st.EntryAllDefiniteAI(e) {
				t.Fatalf("all-AI %s entry unexpectedly allowed", facet)
			}
		}
		byHint := &entry.Entry{
			ID: "e-ai-hint", Facet: entry.Interaction, Status: entry.Stable,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-dispatched", Day: "2026-12-20",
				Who: entry.WhoSelf, Role: "user", Quote: "Dispatched agent prompt.",
			}},
		}
		if !st.EntryAllDefiniteAI(byHint) {
			t.Fatal("entry backed only by ByPersona/dispatched session hint must be blocked")
		}
	})

	t.Run("mixed entry with one owner quote is kept", func(t *testing.T) {
		e := &entry.Entry{
			ID: "e-mixed", Facet: entry.Interaction, Status: entry.Stable,
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthOwnerEvidence("2026-12-20")},
		}
		if st.EntryAllDefiniteAI(e) {
			t.Fatal("mixed entry carrying a verified owner quote must not be blocked")
		}
	})

	t.Run("entry with one unverified speaker row is kept", func(t *testing.T) {
		e := &entry.Entry{
			ID: "e-unverified", Facet: entry.Interaction, Status: entry.Stable,
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthUnverifiedEvidence("2026-12-20")},
		}
		if st.EntryAllDefiniteAI(e) {
			t.Fatal("entry carrying an unverified speaker row must not be blocked")
		}
		unvWithAuth := &entry.Entry{
			ID: "e-unv-auth", Facet: entry.Interaction, Status: entry.Stable,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/orchard-legacy", Day: "2026-12-20",
				Speaker: norm.UnverifiedSpeaker, Authority: entry.AuthAutomatedDispatch,
			}},
		}
		if st.EntryAllDefiniteAI(unvWithAuth) {
			t.Fatal("unverified speaker mark must remain unproven even alongside automated authority")
		}
	})

	t.Run("all AI objective-fact world and people entries are kept", func(t *testing.T) {
		for _, facet := range []entry.Facet{entry.World, entry.People} {
			e := &entry.Entry{
				ID: "e-fact-" + string(facet), Facet: facet, Status: entry.Stable,
				Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-20")},
			}
			if st.EntryAllDefiniteAI(e) {
				t.Fatalf("objective-fact %s entry must not be blocked", facet)
			}
		}
	})

	t.Run("tools S4 logs, agent tool notes, user-owned, cap-60, and all-cold classes are kept", func(t *testing.T) {
		s4Tool := &entry.Entry{
			ID: "e-tool-s4", Facet: entry.Tools, Status: entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcTools, Ref: "tools/kiln", Day: "2026-12-20", Authority: entry.AuthAutomatedDispatch}},
		}
		agentNoteTool := &entry.Entry{
			ID: "e-tool-agent", Facet: entry.Tools, Status: entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/ses-dispatched", Day: "2026-12-20", Role: "agent"}},
		}
		pinned := &entry.Entry{
			ID: "e-pinned", Facet: entry.Interaction, Status: entry.Stable, Pinned: true,
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-20")},
		}
		confirmedSeed := &entry.Entry{
			ID: "e-seed", Facet: entry.Interaction, Status: entry.Stable, Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-20")},
		}
		capped := &entry.Entry{ID: "e-cap60", Facet: entry.Interaction, Status: entry.Stable}
		for i := 0; i < entry.MaxEvidenceCap; i++ {
			capped.Evidence = append(capped.Evidence, synthAIOnlyEvidence("2026-12-20"))
		}
		for _, e := range []*entry.Entry{s4Tool, agentNoteTool, pinned, confirmedSeed, capped} {
			if st.EntryAllDefiniteAI(e) {
				t.Fatalf("%s must not be blocked", e.ID)
			}
		}

		st.Entries["m-ai-1"] = &entry.Entry{
			ID: "m-ai-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-20")},
		}
		st.Entries["m-owner-1"] = &entry.Entry{
			ID: "m-owner-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			Evidence: []entry.Evidence{synthOwnerEvidence("2026-12-20")},
		}
		st.Entries["m-retired-owner"] = &entry.Entry{
			ID: "m-retired-owner", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Retired,
			Evidence: []entry.Evidence{synthOwnerEvidence("2026-12-20")},
		}
		hotAIClass := &entry.Entry{ID: "c-hot-ai", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Members: []string{"m-ai-1"}}
		mixedClass := &entry.Entry{ID: "c-mixed", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Members: []string{"m-ai-1", "m-owner-1"}}
		allColdClass := &entry.Entry{ID: "c-cold", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Members: []string{"m-cold-missing"}}
		partialColdClass := &entry.Entry{ID: "c-partial-cold", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Members: []string{"m-ai-1", "m-cold-missing"}}
		if !st.EntryAllDefiniteAI(hotAIClass) {
			t.Fatal("all-hot-AI class must be blocked")
		}
		if st.EntryAllDefiniteAI(mixedClass) {
			t.Fatal("mixed-hot class must not be blocked")
		}
		if st.EntryAllDefiniteAI(allColdClass) {
			t.Fatal("all-cold class must fail-safe allow without scanning cold segments")
		}
		if st.EntryAllDefiniteAI(partialColdClass) {
			t.Fatal("partial-cold class with missing cold member must fail-safe allow")
		}
		if st.BackingAllDefiniteAI([]string{"m-ai-1", "m-retired-owner"}) {
			t.Fatal("backing with a retired owner-backed entry must fail-safe allow")
		}
	})
}

func TestEntryAllDefiniteAILazyServeParityZeroDiskReads(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Lock()
	s.S.Entries = map[string]*entry.Entry{
		"e-lazy-ai": {
			ID: "e-lazy-ai", Facet: entry.Interaction, Status: entry.Stable, Text: "Synthetic all-AI work rule",
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthAIOnlyEvidence("2026-12-20")},
		},
		"e-lazy-mixed": {
			ID: "e-lazy-mixed", Facet: entry.Interaction, Status: entry.Stable, Text: "Synthetic mixed work rule",
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthOwnerEvidence("2026-12-20")},
		},
		"e-lazy-unv": {
			ID: "e-lazy-unv", Facet: entry.Interaction, Status: entry.Stable, Text: "Synthetic unverified work rule",
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthUnverifiedEvidence("2026-12-20")},
		},
		"e-lazy-world": {
			ID: "e-lazy-world", Facet: entry.World, Status: entry.Stable, Text: "Synthetic all-AI world fact",
			Evidence: []entry.Evidence{synthAIOnlyEvidence("2026-12-19"), synthAIOnlyEvidence("2026-12-20")},
		},
	}
	if err := s.Save(); err != nil {
		s.Unlock()
		t.Fatal(err)
	}
	if _, err := s.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		s.Unlock()
		t.Fatal(err)
	}
	s.Unlock()
	_ = s.Close()

	lazySt, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lazySt.Close()

	if len(lazySt.S.evLazy) != 4 {
		t.Fatalf("evLazy len = %d, want 4 externalized entries", len(lazySt.S.evLazy))
	}
	beforeReads := lazySt.S.EvidenceDiskReads()
	want := map[string]bool{
		"e-lazy-ai":    true,
		"e-lazy-mixed": false,
		"e-lazy-unv":   false,
		"e-lazy-world": false,
	}
	for id, w := range want {
		if got := lazySt.S.EntryAllDefiniteAI(lazySt.S.Entries[id]); got != w {
			t.Fatalf("lazy EntryAllDefiniteAI(%s) = %t, want %t", id, got, w)
		}
	}
	if delta := lazySt.S.EvidenceDiskReads() - beforeReads; delta != 0 {
		t.Fatalf("lazy EntryAllDefiniteAI triggered %d disk reads, want 0", delta)
	}
}
