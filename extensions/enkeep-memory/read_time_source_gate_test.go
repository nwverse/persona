package main

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestReadTimeSourceGateAcrossRecallExits(t *testing.T) {
	const day = "2026-12-20"
	aiEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/greenhouse-dispatch", Day: day, N: 1,
		Role: "other", Authority: entry.AuthAutomatedDispatch, Quote: "Automated misting digest.",
	}
	ownerEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/greenhouse-owner", Day: day, N: 2,
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		Quote: "Check cedar misting valves before dusk.",
	}
	unvEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/greenhouse-legacy", Day: day, N: 3,
		Speaker: norm.UnverifiedSpeaker, Quote: "Unresolved sender.",
	}

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-recall-ai-work": {
			ID: "e-recall-ai-work", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Work,
			Text: "Always verify quartzrelay automated prompt wording before posting.", ActiveDays: []string{"2026-12-10", day}, Count: 2,
			Evidence: []entry.Evidence{aiEv},
		},
		"c-recall-ai-class": {
			ID: "c-recall-ai-class", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work,
			Text: "Always mirror quartzrelay dispatch notices.", ActiveDays: []string{"2026-12-10", day}, Count: 2,
			Members: []string{"e-recall-ai-work"},
		},
		"e-recall-mixed": {
			ID: "e-recall-mixed", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Work,
			Text: "Always check cedarvalve misting pressure before dusk.", ActiveDays: []string{"2026-12-10", day}, Count: 2,
			Evidence: []entry.Evidence{aiEv, ownerEv},
		},
		"e-recall-unverified": {
			ID: "e-recall-unverified", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Work,
			Text: "Keep fernbench tray tags aligned across greenhouse shifts.", ActiveDays: []string{"2026-12-10", day}, Count: 2,
			Evidence: []entry.Evidence{unvEv},
		},
		"e-recall-world-ai": {
			ID: "e-recall-world-ai", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
			Text: "Greenhouse bay seven uses a brassmeter Celsius gauge.", ActiveDays: []string{"2026-12-10", day}, Count: 2,
			Evidence: []entry.Evidence{aiEv},
		},
	}}

	ov := &overview.State{Patterns: map[string]*overview.Pattern{
		"ov:rcai01": {
			ID: "ov:rcai01", Facet: string(entry.Interaction), Kind: overview.KindContract, Lifecycle: overview.Core,
			Text: "Always verify quartzrelay automated prompt wording before posting.", EvidenceIDs: []string{"e-recall-ai-work"},
			SourcesCount: 3, ScenesCount: 2, LastEvidence: day,
		},
		"ov:rccold01": {
			ID: "ov:rccold01", Facet: string(entry.Interaction), Kind: overview.KindContract, Lifecycle: overview.Core,
			Text: "Always check rainbarrel screens after autumn storms.", EvidenceIDs: []string{"e-recall-ai-work", "e-cold-missing"},
			SourcesCount: 3, ScenesCount: 2, LastEvidence: day,
		},
		"ov:rcworld01": {
			ID: "ov:rcworld01", Facet: string(entry.World), Kind: overview.KindPrinciple, Lifecycle: overview.Core,
			Text: "Greenhouse bay seven uses a brassmeter Celsius gauge.", EvidenceIDs: []string{"e-recall-world-ai"},
			SourcesCount: 3, ScenesCount: 2, LastEvidence: day,
		},
	}}

	led := ledger.NewState()
	led.Rules["lr-rc-ai"] = &ledger.LedgerRule{
		ID: "lr-rc-ai", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always verify quartzrelay automated prompt wording.", EvidenceIDs: []string{"e-recall-ai-work@chats/greenhouse-dispatch@" + day},
		EvidenceCount: 2, LastEvidenceAt: day,
	}
	led.Rules["lr-rc-bound-ai"] = &ledger.LedgerRule{
		ID: "lr-rc-bound-ai", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always copy quartzrelay dispatch logs into alerts.", BoundClasses: []string{"c-recall-ai-class"},
		EvidenceCount: 2, LastEvidenceAt: day,
	}
	led.Rules["lr-rc-unverified"] = &ledger.LedgerRule{
		ID: "lr-rc-unverified", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always label ceramic seed trays with kiln batch dates.", EvidenceIDs: []string{"e-recall-unverified@chats/greenhouse-legacy@" + day},
		EvidenceCount: 2, LastEvidenceAt: day,
	}
	led.Rules["lr-rc-cold"] = &ledger.LedgerRule{
		ID: "lr-rc-cold", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always rinse copper watering spouts after fertilizing.", EvidenceIDs: []string{"e-recall-ai-work", "e-cold-missing"},
		EvidenceCount: 2, LastEvidenceAt: day,
	}
	led.Rules["lr-rc-confirmed"] = &ledger.LedgerRule{
		ID: "lr-rc-confirmed", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always lock glasshouse roof vents before high wind.", EvidenceIDs: []string{"e-recall-ai-work"},
		EvidenceCount: 2, LastEvidenceAt: day,
	}
	led.Rules["lr-rc-owner"] = &ledger.LedgerRule{
		ID: "lr-rc-owner", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, PermissionPolarity: ledger.PermissionRestrictOrVerify,
		Text: "Always inspect redwood trellis bolts before autumn winds.", EvidenceIDs: []string{"e-recall-mixed"},
		EvidenceCount: 2, LastEvidenceAt: day,
	}

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-22"
	opts.IncludesSidecars = true
	in := RecallProjectionInputs{State: st, Overview: ov, Ledger: led}
	idx := BuildRecallIndexFromInputs(in, opts)
	hotIDs := map[string]bool{}
	for _, it := range idx.Items() {
		hotIDs[it.ID] = true
	}
	for _, blockedID := range []string{"e-recall-ai-work", "c-recall-ai-class", "ov:ov:rcai01", "led:lr-rc-ai", "led:lr-rc-bound-ai"} {
		if hotIDs[blockedID] {
			t.Fatalf("all-AI item %s leaked into hot recall index", blockedID)
		}
	}
	for _, keptID := range []string{
		"e-recall-mixed",
		"e-recall-unverified",
		"ov:ov:rccold01",
		"ov:ov:rcworld01",
		"led:lr-rc-unverified",
		"led:lr-rc-cold",
		"led:lr-rc-confirmed",
		"led:lr-rc-owner",
	} {
		if !hotIDs[keptID] {
			t.Fatalf("expected %s in hot recall index, got %v", keptID, hotIDs)
		}
	}

	// Objective-fact world entry stays eligible at the read-time source gate while all-AI work entry is blocked.
	if liveEligibleEntry(st, st.Entries["e-recall-ai-work"], nil, nil, false) {
		t.Fatal("all-AI work-method entry must not pass liveEligibleEntry")
	}
	if !liveEligibleEntry(st, st.Entries["e-recall-world-ai"], nil, nil, false) {
		t.Fatal("all-AI world objective-fact entry must pass liveEligibleEntry")
	}

	for _, tc := range []struct {
		query  string
		wantID string
		want   bool
	}{
		{query: "quartzrelay", wantID: "e-recall-ai-work", want: false},
		{query: "cedarvalve", wantID: "e-recall-mixed", want: true},
		{query: "fernbench", wantID: "e-recall-unverified", want: true},
	} {
		liveItems, _ := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			Query: tc.query,
		}, opts)
		found := false
		for _, it := range liveItems {
			if it.ID == tc.wantID {
				found = true
			}
			if it.ID == "e-recall-ai-work" || it.ID == "ov:ov:rcai01" || it.ID == "led:lr-rc-ai" || it.ID == "led:lr-rc-bound-ai" {
				t.Fatalf("query %q leaked all-AI item %s into live recall", tc.query, it.ID)
			}
		}
		if found != tc.want {
			t.Fatalf("live recall query %q for %s: found=%t, want %t (items=%+v)", tc.query, tc.wantID, found, tc.want, liveItems)
		}
	}
}
