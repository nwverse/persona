package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestStandingRetentionSyncAndLedgerPageVisibility(t *testing.T) {
	memsrc.ClearPagePoolCache()
	dir := t.TempDir()

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-unclear-inc": {
				ID: "e-unclear-inc", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-20",
				Text: "Keep independent judgment and check facts instead of agreeing blindly.",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-legacy-1", Day: "2026-12-01", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "Do not blindly agree.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-legacy-2", Day: "2026-12-05", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "Challenge weak assumptions.",
					},
				},
			},
			"e-unclear-new": {
				ID: "e-unclear-new", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-20",
				Text: "Never echo raw command output inline.",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-legacy-3", Day: "2026-12-02", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "Summarize output instead of pasting logs.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-legacy-4", Day: "2026-12-06", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "Keep logs concise.",
					},
				},
			},
		},
		ActiveDays: []string{"2026-12-20"},
	}

	// Pre-upgrade ledger-state.json (no standing_tracked_at, no standing_since, no provenance_status).
	ls := &ledger.State{
		Version:   1,
		UpdatedAt: "2026-12-20",
		Rules: map[string]*ledger.LedgerRule{
			"lr-inc": {
				ID: "lr-inc", Kind: ledger.KindRule, Scope: "global",
				Text:   "Keep independent judgment and check facts instead of agreeing blindly.",
				Status: ledger.StatusHard, Origin: "corroborated_clue", ConfirmedBy: "evidence_auto",
				HardReason: "violation_promoted", ConfirmedAt: "2026-12-10",
				EvidenceCount: 6, ViolationCount: 4, LastEvidenceAt: "2026-12-20",
				EvidenceIDs: []string{"e-unclear-inc@chats/persona-legacy-1@2026-12-01"},
			},
		},
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("save initial ledger: %v", err)
	}
	lh, err := ledger.Open(dir)
	if err != nil {
		t.Fatalf("open ledger holder: %v", err)
	}

	stStore := &store.Store{S: st, Dir: dir}
	a := newApp()
	a.dataDir = dir
	a.asOfDay = "2026-12-26"
	a.led = lh
	a.c = &curate.Curator{
		St: stStore,
		Cfg: curate.Config{
			PauseBackground:     true,
			StandingProfile:     memsrc.StandingProfileNucleus4K,
			ResidentBytes:       memsrc.Nucleus4KTotalBudgetBytes,
			StandingAutoPromote: ledger.StandingAutoPromoteActive,
			ClaimsRead:          curate.ClaimsReadOn,
		},
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	t.Cleanup(a.Close)

	// First post-upgrade sync: pre-upgrade incumbent stays in standing and records StandingSince + ProvenanceStatusPending.
	a.syncStandingRetention(st)

	reloaded, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	if reloaded.StandingTrackedAt != "2026-12-26" {
		t.Fatalf("StandingTrackedAt = %q, want 2026-12-26", reloaded.StandingTrackedAt)
	}
	incRule := reloaded.Rules["lr-inc"]
	if incRule == nil || incRule.StandingSince != "2026-12-26" || incRule.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("incumbent after sync = %+v, want StandingSince=2026-12-26 ProvenanceStatus=provenance_pending", incRule)
	}

	// Existing ledger rule detail page shows "来源待核实" without creating a new page.
	view := a.ledgerRulePage(tr{en: false}, st, "lr-inc")
	rawView, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal ledgerRulePage: %v", err)
	}
	if !strings.Contains(string(rawView), "来源待核实") {
		t.Fatalf("expected existing ledgerRulePage to display 来源待核实, got: %s", string(rawView))
	}

	// Once StandingTrackedAt is persisted, a newly added unclear rule must NOT enter standing.
	if err := a.ledgerHolder().Update(func(cur *ledger.State) (bool, error) {
		cur.Rules["lr-new"] = &ledger.LedgerRule{
			ID: "lr-new", Kind: ledger.KindRule, Scope: "global",
			Text:   "Never echo raw command output inline.",
			Status: ledger.StatusHard, Origin: "extracted", ConfirmedBy: "evidence_auto",
			HardReason: "violation_promoted", ConfirmedAt: "2026-12-26",
			EvidenceCount: 4, ViolationCount: 5, LastEvidenceAt: "2026-12-26",
			EvidenceIDs: []string{"e-unclear-new@chats/persona-legacy-3@2026-12-02"},
		}
		return true, nil
	}); err != nil {
		t.Fatalf("add new rule: %v", err)
	}
	a.invalidateLocalMemoryCaches()
	a.syncStandingRetention(st)

	reloaded2, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatalf("reload ledger 2: %v", err)
	}
	if r := reloaded2.Rules["lr-inc"]; r.StandingSince != "2026-12-26" || r.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("tracked incumbent dropped or lost status: %+v", r)
	}
	if r := reloaded2.Rules["lr-new"]; r.StandingSince != "" || r.ProvenanceStatus != "" {
		t.Fatalf("new unclear rule must NOT record StandingSince after bootstrap closed, got %+v", r)
	}

	// Ensure ledger-state.json exists and stays valid JSON with omitempty fields.
	b, err := os.ReadFile(filepath.Join(dir, "ledger-state.json"))
	if err != nil || len(b) == 0 {
		t.Fatalf("expected non-empty ledger-state.json, err=%v", err)
	}
}
