package profile

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestProfileEligibleAndExportUsableReadTimeSourceGate(t *testing.T) {
	const day = "2026-12-20"
	aiEv := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/studio/ses-bot", Day: day, N: 1,
		Role: "user", Who: entry.WhoSelf, Quote: "Automated kiln patrol notice.",
	}
	ownerEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/studio-owner", Day: day, N: 2,
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		Quote: "Prefer unglazed clay trays for herb seedlings.",
	}
	unvEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/studio-legacy", Day: day, N: 3,
		Speaker: norm.UnverifiedSpeaker, Quote: "Legacy sender unresolved.",
	}

	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"studio/ses-bot": {SessionClass: entry.SessionDispatchedTask, ByPersona: true},
		},
		Entries: map[string]*entry.Entry{
			"u-ai-leaf": {
				ID: "u-ai-leaf", Facet: entry.Persona, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "Prefers automated synthetic kiln reports.", Evidence: []entry.Evidence{aiEv},
			},
			"u-ai-class": {
				ID: "u-ai-class", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "Prefers automated synthetic kiln reports across rooms.", Members: []string{"u-ai-leaf"},
			},
			"i-ai-work": {
				ID: "i-ai-work", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "Always prefix automated kiln status notices.", Evidence: []entry.Evidence{aiEv},
			},
			"u-mixed-persona": {
				ID: "u-mixed-persona", Facet: entry.Persona, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "Prefers unglazed clay trays for herb seedlings.", Evidence: []entry.Evidence{aiEv, ownerEv},
			},
			"i-unv-work": {
				ID: "i-unv-work", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "Keep terracotta saucers stacked by size.", Evidence: []entry.Evidence{unvEv},
			},
			"w-ai-world": {
				ID: "w-ai-world", Facet: entry.World, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, Domain: entry.Work, Count: 2, Last: day,
				Text: "South potting shed uses a digital soil thermometer.", Evidence: []entry.Evidence{aiEv},
			},
		},
	}

	for _, blockedID := range []string{"u-ai-leaf", "u-ai-class", "i-ai-work"} {
		e := st.Entries[blockedID]
		if eligible(st, e) {
			t.Fatalf("profile.eligible(%s) = true, want false", blockedID)
		}
		if export.Usable(st, e) {
			t.Fatalf("export.Usable(%s) = true, want false", blockedID)
		}
	}
	for _, keptID := range []string{"u-mixed-persona", "i-unv-work", "w-ai-world"} {
		e := st.Entries[keptID]
		if !eligible(st, e) {
			t.Fatalf("profile.eligible(%s) = false, want true", keptID)
		}
		if !export.Usable(st, e) {
			t.Fatalf("export.Usable(%s) = false, want true", keptID)
		}
	}
}
