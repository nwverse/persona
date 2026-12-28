package memsrc

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func s1DirectEv(ref, day string, cls entry.SessionClass) entry.Evidence {
	return entry.Evidence{
		Source:       entry.SrcAssistant,
		Ref:          ref,
		Day:          day,
		N:            1,
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfCorrection,
		SessionClass: cls,
		Quote:        "Verify assumptions directly before replying.",
	}
}

func TestProvenanceRetentionThreeStateGate(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			// 2 unclear S1 days (empty session_class + revoked-unverified legacy hint)
			"e-unclear-2d": {
				ID: "e-unclear-2d", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Never flatter; challenge weak reasoning directly.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-legacy-a", "2026-12-01", ""),
					s1DirectEv("chats/persona-legacy-b", "2026-12-05", entry.SessionDirectHuman),
				},
			},
			// 1 verified day + 1 unclear day
			"e-mix-1v1u": {
				ID: "e-mix-1v1u", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Check latest real artifact timestamp before reporting job progress.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-verified-1", "2026-12-02", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-legacy-c", "2026-12-06", ""),
				},
			},
			// 1 verified day + 1 proven-dispatched (not owner) day -> only 1 valid day left
			"e-proven-not-owner-drop": {
				ID: "e-proven-not-owner-drop", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Format telemetry counters with fixed column alignment.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-verified-2", "2026-12-02", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-dispatched-1", "2026-12-07", entry.SessionDirectHuman),
				},
			},
			// 1 proven-dispatched day + 1 verified day + 1 unclear day -> still 2 combined days after dropping non-owner
			"e-proven-not-owner-keep-pending": {
				ID: "e-proven-not-owner-keep-pending", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "State exact test scope and boundary conditions alongside conclusions.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-dispatched-2", "2026-12-01", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-verified-3", "2026-12-03", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-legacy-d", "2026-12-08", ""),
				},
			},
			// 1 proven-dispatched day + 2 verified days -> still 2 verified days (provenance_status cleared)
			"e-proven-not-owner-keep-verified": {
				ID: "e-proven-not-owner-keep-verified", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Keep original end goal intact instead of quietly narrowing scope.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-dispatched-3", "2026-12-01", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-verified-4", "2026-12-04", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-verified-5", "2026-12-09", entry.SessionDirectHuman),
				},
			},
			// User marked wrong -> must be excluded immediately even for an incumbent
			"e-user-wrong": {
				ID: "e-user-wrong", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text:     "Obsolete constraint rejected by owner.",
				Verdicts: []entry.Verdict{{Mark: "wrong", By: "user", At: "2026-12-10"}},
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-verified-6", "2026-12-01", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-verified-7", "2026-12-05", entry.SessionDirectHuman),
				},
			},
		},
		SeenSessions: map[string]*store.SeenSession{
			"persona-legacy-b":     {SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
			"persona-dispatched-1": {SessionClass: entry.SessionDispatchedTask},
			"persona-dispatched-2": {ByPersona: true, FirstMsgRelay: "persona_strong"},
			"persona-dispatched-3": {SessionClass: entry.SessionCodingAgent},
		},
	}

	lookup := func(id string) *entry.Entry { return st.Entries[id] }

	// 1. New entrant with 2 unclear days: blocked.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-unclear-2d"}, lookup, 2, false); ok || ps != "" {
		t.Fatalf("new entrant with 2 unclear days = (%v, %q), want (false, \"\")", ok, ps)
	}
	// 2. Incumbent with 2 unclear days: retained with provenance_pending.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-unclear-2d"}, lookup, 2, true); !ok || ps != entry.ProvenanceStatusPending {
		t.Fatalf("incumbent with 2 unclear days = (%v, %q), want (true, %q)", ok, ps, entry.ProvenanceStatusPending)
	}
	// 2b. Incumbent with 1 verified + 1 unclear day: retained with provenance_pending; new entrant blocked.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-mix-1v1u"}, lookup, 2, false); ok || ps != "" {
		t.Fatalf("new entrant with 1v+1u = (%v, %q), want (false, \"\")", ok, ps)
	}
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-mix-1v1u"}, lookup, 2, true); !ok || ps != entry.ProvenanceStatusPending {
		t.Fatalf("incumbent with 1v+1u = (%v, %q), want (true, %q)", ok, ps, entry.ProvenanceStatusPending)
	}
	// 3. Incumbent after proving 1 day not-owner leaves <2 days: dropped.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-proven-not-owner-drop"}, lookup, 2, true); ok || ps != "" {
		t.Fatalf("incumbent with 1v+1dispatched = (%v, %q), want (false, \"\")", ok, ps)
	}
	// 4a. Incumbent after proving 1 day not-owner still has 1v+1u=2 combined days: retained + pending.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-proven-not-owner-keep-pending"}, lookup, 2, true); !ok || ps != entry.ProvenanceStatusPending {
		t.Fatalf("incumbent with 1dispatched+1v+1u = (%v, %q), want (true, %q)", ok, ps, entry.ProvenanceStatusPending)
	}
	// 4b. Incumbent after proving 1 day not-owner still has 2 verified days: retained, pending cleared.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-proven-not-owner-keep-verified"}, lookup, 2, true); !ok || ps != "" {
		t.Fatalf("incumbent with 1dispatched+2v = (%v, %q), want (true, \"\")", ok, ps)
	}
	// 5. Incumbent whose backing entry was marked wrong by user: dropped immediately.
	if ok, ps := evalDirectOwnerStandingGate(st, []string{"e-user-wrong"}, lookup, 2, true); ok || ps != "" {
		t.Fatalf("incumbent with user-wrong backing = (%v, %q), want (false, \"\")", ok, ps)
	}
}

func TestProvenanceRetentionEndToEndNucleus4KAndZeroBudgetOverhead(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-unclear-new": {
				ID: "e-unclear-new", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Never echo raw command logs when summarizing status.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-unv-1", "2026-12-01", ""),
					s1DirectEv("chats/persona-unv-2", "2026-12-04", ""),
				},
			},
			"e-unclear-incumbent": {
				ID: "e-unclear-incumbent", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Maintain independent judgment and verify facts instead of agreeing blindly.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-unv-3", "2026-12-02", ""),
					s1DirectEv("chats/persona-unv-4", "2026-12-06", entry.SessionDirectHuman),
				},
			},
			"e-drop-not-owner": {
				ID: "e-drop-not-owner", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Emit fixed-width counters for every routine check.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-ok-1", "2026-12-02", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-disp-1", "2026-12-05", entry.SessionDirectHuman),
				},
			},
			"e-keep-after-drop": {
				ID: "e-keep-after-drop", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Check real recent artifact timestamps before reporting long job progress.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-disp-2", "2026-12-01", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-ok-2", "2026-12-03", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-unv-5", "2026-12-07", ""),
				},
			},
			"e-user-revoked-wrong": {
				ID: "e-user-revoked-wrong", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text:     "Always attach raw diff headers to every status ping.",
				Verdicts: []entry.Verdict{{Mark: "wrong", By: "user", At: "2026-12-10"}},
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-ok-3", "2026-12-02", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-ok-4", "2026-12-06", entry.SessionDirectHuman),
				},
			},
			"e-verified-twin": {
				ID: "e-verified-twin", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Maintain independent judgment and verify facts instead of agreeing blindly.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-ok-5", "2026-12-02", entry.SessionDirectHuman),
					s1DirectEv("chats/persona-ok-6", "2026-12-06", entry.SessionDirectHuman),
				},
			},
		},
		SeenSessions: map[string]*store.SeenSession{
			"persona-unv-4":  {SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
			"persona-disp-1": {SessionClass: entry.SessionDispatchedTask},
			"persona-disp-2": {SessionClass: entry.SessionScheduled},
		},
	}

	items := []entry.ResidentLedgerItem{
		{
			ID: "lr-new-unclear", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-unclear-new"},
			Text: "Never echo raw command logs when summarizing status.", EvidenceCount: 4, ViolationCount: 5, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-incumbent-unclear", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "corroborated_clue", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-unclear-incumbent"}, StandingSince: "2026-12-08",
			Text: "Maintain independent judgment and verify facts instead of agreeing blindly.", EvidenceCount: 6, ViolationCount: 8, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-incumbent-drop", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-drop-not-owner"}, StandingSince: "2026-12-08",
			Text: "Emit fixed-width counters for every routine check.", EvidenceCount: 4, ViolationCount: 7, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-incumbent-keep-after-drop", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "corroborated_clue", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-keep-after-drop"}, StandingSince: "2026-12-08",
			Text: "Check real recent artifact timestamps before reporting long job progress.", EvidenceCount: 6, ViolationCount: 6, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-incumbent-demoted", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusDemoted,
			Origin: "extracted", ConfirmedBy: "evidence_auto",
			Scope: "global", CoveredIDs: []string{"e-unclear-incumbent"}, StandingSince: "2026-12-08",
			Text: "User demoted rule must leave standing immediately.", EvidenceCount: 5, ViolationCount: 5, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-incumbent-wrong", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-user-revoked-wrong"}, StandingSince: "2026-12-08",
			Text: "Always attach raw diff headers to every status ping.", EvidenceCount: 5, ViolationCount: 5, LastEvidenceAt: "2026-12-10",
		},
		{
			ID: "lr-user-sovereign", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "overview_synth", ConfirmedBy: "user", HardReason: "user_confirmed",
			Scope: "global",
			Text:  "Keep final goal intact without quietly narrowing scope.", EvidenceCount: 3, ViolationCount: 3, LastEvidenceAt: "2026-12-10",
		},
	}

	opts := ResidentOptions{
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		UnifiedLine:     true,
	}
	chosen, traces := CompileResidentWithOptions(st, []Extra{{LedgerItems: items}}, Nucleus4KContentBudgetBytes, opts)

	chosenByID := map[string]Candidate{}
	for _, c := range chosen {
		chosenByID[c.ID] = c
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}

	// New unclear entrant must NOT enter standing.
	if _, ok := chosenByID["lr-new-unclear"]; ok {
		t.Fatalf("lr-new-unclear (2 unclear days, not incumbent) must NOT enter standing")
	}
	// Incumbent with 2 unclear days MUST stay and carry provenance_pending in trace, NOT in Text.
	inc, ok := chosenByID["lr-incumbent-unclear"]
	if !ok {
		t.Fatalf("lr-incumbent-unclear must remain in standing")
	}
	if inc.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("lr-incumbent-unclear ProvenanceStatus = %q, want %q", inc.ProvenanceStatus, entry.ProvenanceStatusPending)
	}
	if tr := traceByID["lr-incumbent-unclear"]; tr.Disposition != entry.ExitDispStanding || tr.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("lr-incumbent-unclear trace = %+v, want standing + provenance_pending", tr)
	}
	if strings.Contains(inc.Text, "来源待核实") || strings.Contains(inc.Text, entry.ProvenanceStatusPending) {
		t.Fatalf("provenance_pending marker leaked into standing Text (violates 0-byte budget rule): %q", inc.Text)
	}

	// Verify 0-byte budget overhead: compare rendered text bytes with an identical verified twin.
	twinChosen, _ := CompileResidentWithOptions(st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{{
		ID: "lr-incumbent-unclear", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
		Origin: "corroborated_clue", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
		Scope: "global", CoveredIDs: []string{"e-verified-twin"}, StandingSince: "2026-12-08",
		Text: "Maintain independent judgment and verify facts instead of agreeing blindly.", EvidenceCount: 6, ViolationCount: 8, LastEvidenceAt: "2026-12-10",
	}}}}, Nucleus4KContentBudgetBytes, opts)
	if len(twinChosen) != 1 || twinChosen[0].Text != inc.Text {
		t.Fatalf("provenance_pending altered standing text/budget: pending=%q verified=%+v", inc.Text, twinChosen)
	}

	// Incumbent proven not-owner with <2 days left MUST be removed.
	if _, ok := chosenByID["lr-incumbent-drop"]; ok {
		t.Fatalf("lr-incumbent-drop (<2 valid days after dropping dispatched session) must be removed from standing")
	}
	// Incumbent proven not-owner with >=2 remaining combined days MUST remain with provenance_pending.
	if c, ok := chosenByID["lr-incumbent-keep-after-drop"]; !ok || c.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("lr-incumbent-keep-after-drop = (ok=%v, status=%q), want (true, provenance_pending)", ok, c.ProvenanceStatus)
	}
	// User-demoted and user-wrong incumbents MUST be removed immediately.
	if _, ok := chosenByID["lr-incumbent-demoted"]; ok {
		t.Fatalf("user-demoted incumbent must be removed immediately")
	}
	if _, ok := chosenByID["lr-incumbent-wrong"]; ok {
		t.Fatalf("incumbent with user-wrong backing entry must be removed immediately")
	}
	// User-sovereign channel remains unaffected with empty ProvenanceStatus.
	if c, ok := chosenByID["lr-user-sovereign"]; !ok || c.ProvenanceStatus != "" {
		t.Fatalf("user-sovereign rule = (ok=%v, status=%q), want (true, \"\")", ok, c.ProvenanceStatus)
	}
}

// End-to-end negative test: a non-user/seed hard rule backed by only 1 distinct day
// of verified direct owner quotes (even with multiple entries on that same day, or
// combined with S8/S3/automated rows on other days) MUST NOT enter standing.
func TestSingleDayDirectOwnerCannotEnterStandingEndToEnd(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-one-day-a": {
				ID: "e-one-day-a", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Never invent numbers when a field is missing from command output.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-human-d1", "2026-12-05", entry.SessionDirectHuman),
				},
			},
			"e-one-day-b-same-day": {
				ID: "e-one-day-b-same-day", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-10",
				Text: "Never invent numbers when a field is missing from command output.",
				Evidence: []entry.Evidence{
					s1DirectEv("chats/persona-human-d1b", "2026-12-05", entry.SessionDirectHuman),
					// Second day is S8 external chat -> must not satisfy direct owner 2-day gate.
					{
						Source: entry.SrcChat, Ref: "chats/lark-group-1", Day: "2026-12-08", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "External chat correction on day 2.",
					},
					// Third day is single-row dispatched_task inside a direct_human session -> M-2 must reject!
					s1DirectEv("chats/persona-human-d1", "2026-12-09", entry.SessionDispatchedTask),
				},
			},
		},
		SeenSessions: map[string]*store.SeenSession{
			"persona-human-d1": {SessionClass: entry.SessionDirectHuman},
		},
	}

	items := []entry.ResidentLedgerItem{
		{
			ID: "lr-single-day-only", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			Scope: "global", CoveredIDs: []string{"e-one-day-a", "e-one-day-b-same-day"},
			Text:          "Never invent numbers when a field is missing from command output.",
			EvidenceCount: 6, ViolationCount: 10, RecentViol14d: 3, LastEvidenceAt: "2026-12-10",
		},
	}

	res, _, err := HubPageWith(st, nil, []Extra{{LedgerItems: items}}, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	for _, e := range res.Entries {
		if e.ID == "lr-single-day-only" && e.Standing {
			t.Fatalf("single-day direct owner rule lr-single-day-only MUST NOT enter standing, got %+v", e)
		}
	}
}
