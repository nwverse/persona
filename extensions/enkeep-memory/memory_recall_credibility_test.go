package main

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRecallSourceFromEntry_MixedNoiseSessionClassGate(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-20"

	makeEntry := func(id, dom string, evs []entry.Evidence) *entry.Entry {
		return &entry.Entry{
			ID:         id,
			Facet:      entry.Interaction,
			Status:     entry.Stable,
			Domain:     dom,
			Text:       "Always summarize migration rollback risks before deployment.",
			Sessions:   2,
			Count:      len(evs),
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Last:       "2026-12-18",
			Evidence:   evs,
		}
	}

	cases := []struct {
		name       string
		domain     string
		evs        []entry.Evidence
		wantOK     bool
		wantReason string
	}{
		{
			name:   "mixed_meta_dev_and_direct_human_owner_admitted",
			domain: "work",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "mixed_meta_dev_and_unclassified_chat_owner_admitted",
			domain: "work",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, SessionClass: "", Day: "2026-12-12"},
			},
			wantOK: true,
		},
		{
			name:   "mixed_meta_dev_and_ordinary_agent_evidence_rejected",
			domain: "work",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "agent", Speaker: "Agent", SessionClass: entry.SessionDirectHuman, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "mixed_meta_dev_and_reported_ordinary_evidence_rejected",
			domain: "work",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, Reported: true, SessionClass: entry.SessionDirectHuman, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "mixed_meta_dev_and_automated_authority_rejected",
			domain: "work",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, Authority: entry.AuthAutomatedDispatch, SessionClass: entry.SessionDirectHuman, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "noise_session_class",
		},
		{
			name:   "mixed_health_domain_still_blocked",
			domain: "health",
			evs: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionMetaDev, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-12"},
			},
			wantOK:     false,
			wantReason: "domain_health",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := makeEntry("e-"+tc.name, tc.domain, tc.evs)
			st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
			src := recallSourceFromEntry(st, e)
			_, reason, ok := memsrc.ProjectRecallSource(src, opts, opts.NowDay)
			if ok != tc.wantOK {
				t.Fatalf("ProjectRecallSource ok=%v reason=%q, want ok=%v reason=%q", ok, reason, tc.wantOK, tc.wantReason)
			}
			if !tc.wantOK && reason != tc.wantReason {
				t.Fatalf("reason=%q, want %q", reason, tc.wantReason)
			}
		})
	}
}

func TestLiveRecallMatchesToolScopesAndDedupsEntities(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-20"

	toolEntry := &entry.Entry{
		ID:         "t-deployctl",
		Facet:      entry.Tools,
		Status:     entry.Stable,
		Domain:     "work",
		Object:     "cli:deployctl",
		Pitfall:    "deployctl stalls without explicit region flag",
		Fix:        "pass --region us-east on every deployctl invocation",
		Text:       "deployctl stalls without explicit region flag",
		Sessions:   2,
		Count:      2,
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Last:       "2026-12-18",
		Evidence: []entry.Evidence{
			{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-10"},
			{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-15"},
		},
	}
	entEntry := &entry.Entry{
		ID:         "w-alpha",
		Facet:      entry.World,
		Status:     entry.Stable,
		Domain:     "work",
		Object:     "alpha-service",
		Text:       "alpha-service serves read-only staging snapshots on port 8081.",
		Sessions:   2,
		Count:      2,
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Last:       "2026-12-18",
		Evidence: []entry.Evidence{
			{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-10"},
			{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-15"},
		},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		toolEntry.ID: toolEntry,
		entEntry.ID:  entEntry,
	}}
	in := RecallProjectionInputs{State: st}

	// 1. Live recall must match ToolScopes even without free-text Query.
	items, _ := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:    memsrc.RecallTriggerTurnOpen,
		Domain:     memsrc.WireDomainWork,
		ToolScopes: []string{"cli:deployctl"},
	}, opts)
	if len(items) != 1 || items[0].ID != toolEntry.ID {
		t.Fatalf("expected live recall to match tool scope %q, got %+v", toolEntry.ID, items)
	}

	// 2. Duplicate entities in live recall must not double-score.
	// Build a single-entity corpus where repeated "alpha-service" must produce the
	// exact same candidate set and score parity as a single occurrence.
	idx := BuildRecallIndexFromState(st, nil, opts)
	singleLive, statsSingle := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service"},
	}, opts)
	dupLive, statsDup := QueryLiveRecallCandidatesFromInputs(in, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service", "ALPHA-SERVICE", "alpha-service"},
	}, opts)
	if len(singleLive) != 1 || len(dupLive) != 1 || singleLive[0].ID != dupLive[0].ID {
		t.Fatalf("unexpected live entity results: single=%+v dup=%+v", singleLive, dupLive)
	}
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	respSingle := memsrc.SelectRecallWithStats(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service"},
	}, idx, singleLive, statsSingle, nil, now)
	respDup := memsrc.SelectRecallWithStats(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"alpha-service", "ALPHA-SERVICE", "alpha-service"},
	}, idx, dupLive, statsDup, nil, now)
	if len(respSingle.Items) != 1 || len(respDup.Items) != 1 || respSingle.Items[0].Score != respDup.Items[0].Score {
		t.Fatalf("duplicate entities changed score: single=%+v dup=%+v", respSingle.Items, respDup.Items)
	}

	// 3. Duplicate common entity on a >=500-doc corpus must not accumulate
	// multiple scores to clear the live relevance floor (820).
	largeEntries := make(map[string]*entry.Entry, 520)
	for i := 0; i < 520; i++ {
		id := "w-common-" + string(rune('a'+(i/26)%26)) + string(rune('a'+i%26)) + string(rune('0'+(i/676)%10))
		largeEntries[id] = &entry.Entry{
			ID:         id,
			Facet:      entry.World,
			Status:     entry.Stable,
			Domain:     "work",
			Object:     "common-host",
			Text:       "common-host runs routine background health checks.",
			Sessions:   2,
			Count:      2,
			ActiveDays: []string{"2026-12-10", "2026-12-15"},
			Last:       "2026-12-18",
			Evidence: []entry.Evidence{
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-10"},
				{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionDirectHuman, Day: "2026-12-15"},
			},
		}
	}
	largeLive, _ := QueryLiveRecallCandidatesFromInputs(RecallProjectionInputs{State: &store.State{Entries: largeEntries}}, memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		Entities: []string{"common-host", "COMMON-HOST", "common-host", "common-host", "common-host", "common-host"},
	}, opts)
	if len(largeLive) != 0 {
		t.Fatalf("duplicate common entity must not bypass live floor via double scoring, got %d items", len(largeLive))
	}
}
