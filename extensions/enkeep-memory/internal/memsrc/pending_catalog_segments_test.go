package memsrc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func segmentTestCandidate(id string, pending bool) Candidate {
	c := Candidate{
		ID: id, Text: "Synthetic standing requirement " + id, Bucket: BucketContract,
		Facet: string(entry.Interaction), Domain: WireDomainGeneral, Score: 50,
	}
	if pending {
		c.Pending = true
		c.Facet = string(entry.Tools)
		c.Domain = WireDomainWork
		c.Scope = "project:synthetic"
	} else {
		c.FromLedger = true
		c.LedgerStatus = entry.LedgerStatusActive
		c.ConfirmedBy = "user"
	}
	return c
}

func TestNucleus4K11PendingAnd61CatalogRowsNotLost(t *testing.T) {
	cands := []Candidate{{
		ID: "hard-kept-full", Text: "[硬] Synthetic confirmed hard requirement.", Bucket: BucketContract,
		Hard: true, FromLedger: true, LedgerStatus: entry.LedgerStatusHard, ConfirmedBy: "user",
		HardReason: "user_confirmed", Facet: string(entry.Interaction), Domain: WireDomainGeneral,
	}}
	for i := 0; i < 11; i++ {
		cands = append(cands, segmentTestCandidate(fmt.Sprintf("pending-%02d", i), true))
	}
	for i := 0; i < 61; i++ {
		cands = append(cands, segmentTestCandidate(fmt.Sprintf("catalog-%02d", i), false))
	}
	// Repeating an existing hard requirement is still a pending correction signal.
	cands[1].Text = cands[0].Text
	chosen, _ := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K, AsOfDay: "2026-12-30",
	})
	var pending, catalog, hard int
	for _, c := range chosen {
		switch c.ID {
		case "hard-kept-full":
			hard++
			if strings.HasPrefix(c.Text, sceneCatalogTag) || !strings.HasPrefix(c.Text, HardTag) {
				t.Fatalf("confirmed hard row changed lane: %q", c.Text)
			}
		default:
			switch {
			case strings.HasPrefix(c.Text, pendingCorrectionTag):
				pending++
			case strings.HasPrefix(c.Text, sceneCatalogTag):
				catalog++
				if len(c.ruleExecutors) != 2 || c.ruleExecutors[0] != "main" || c.ruleExecutors[1] != "leader" {
					t.Fatalf("catalog executors = %v", c.ruleExecutors)
				}
			}
		}
	}
	if pending != 11 || catalog != 61 || hard != 1 || len(chosen) != 73 {
		t.Fatalf("chosen=%d pending=%d catalog=%d hard=%d, want 73/11/61/1", len(chosen), pending, catalog, hard)
	}
}

func TestPendingKeepsPersonalAndSensitiveSubjectGates(t *testing.T) {
	cands := []Candidate{
		{ID: "pending-personal", Text: "Synthetic personal detail", Pending: true, PersonalDetail: true, Facet: string(entry.Persona)},
		{ID: "pending-life", Text: "Synthetic life subject", Pending: true, Subjects: []string{"life"}},
		{ID: "pending-health", Text: "Synthetic health subject", Pending: true, Subjects: []string{"track:health"}},
		{ID: "pending-life-domain", Text: "Synthetic life domain without sensitive subject", Pending: true, Domain: WireDomainLife},
	}
	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K, AsOfDay: "2026-12-30",
	})
	if len(chosen) != 1 || chosen[0].ID != "pending-life-domain" {
		t.Fatalf("chosen = %+v, want only the domain-exempt row", chosen)
	}
	reasons := map[string]string{}
	for _, tr := range traces {
		reasons[tr.ID] = tr.ExcludeReason
	}
	if reasons["pending-personal"] != entry.ExitReasonNucleus4KPersonalDetailRecallOnly {
		t.Fatalf("personal reason = %q", reasons["pending-personal"])
	}
	for _, id := range []string{"pending-life", "pending-health"} {
		if reasons[id] != entry.ExitReasonNucleus4KDomainRecallOnly {
			t.Fatalf("%s reason = %q", id, reasons[id])
		}
	}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for _, id := range []string{"pending-personal", "pending-life", "pending-health", "pending-life-domain"} {
		st.Entries[id] = &entry.Entry{ID: id, Status: entry.Candidate, Flags: []string{entry.FlagFastHot + "2026-12-01"}}
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 4 || sum.Sent != 1 || sum.Blocked != 3 || sum.Total != sum.Sent+sum.Blocked {
		t.Fatalf("pending summary = %+v", sum)
	}
	if sum.Reasons[entry.ExitReasonNucleus4KPersonalDetailRecallOnly] != 1 || sum.Reasons[entry.ExitReasonNucleus4KDomainRecallOnly] != 2 {
		t.Fatalf("blocked reasons = %v", sum.Reasons)
	}
}

func TestPendingGrantCorrectionStaysBlockedOutsideUnabsorbedPath(t *testing.T) {
	e := &entry.Entry{
		ID: "i-grant-pending", Facet: entry.Interaction, Type: "correction", Status: entry.Candidate,
		Origin: entry.Behavior, First: "2026-11-01", Last: "2026-11-01",
		Flags: []string{entry.FlagFastHot + "2026-11-01", entry.PermissionGrantOrRelax},
	}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	chosen, traces := CompileResidentWithOptions(st, nil, Nucleus4KTotalBudgetBytes, CompileOptions{
		StandingProfile: StandingProfileNucleus4K, AsOfDay: "2026-12-30", UnifiedLine: true,
	})
	for _, c := range chosen {
		if c.ID == e.ID {
			t.Fatalf("grant/relax pending correction entered standing: %+v", c)
		}
	}
	var tr entry.ExitTraceItem
	for _, candidate := range traces {
		if candidate.ID == e.ID {
			tr = candidate
		}
	}
	if tr.Disposition == entry.ExitDispStanding || tr.ExcludeReason == "" {
		t.Fatalf("blocked pending trace = %+v", tr)
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 1 || sum.Sent != 0 || sum.Blocked != 1 || sum.Total != sum.Sent+sum.Blocked {
		t.Fatalf("pending summary = %+v", sum)
	}
}

func TestPendingDispositionRemovesRowAndUndoRestoresIt(t *testing.T) {
	e := &entry.Entry{ID: "i-pending-roundtrip", Facet: entry.Interaction, Type: "correction", Status: entry.Candidate,
		Text: "Synthetic pending roundtrip requirement", Flags: []string{entry.FlagFastHot + "2026-12-01"}}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	compile := func() (bool, PendingCorrectionSummary) {
		chosen, traces := CompileResidentWithOptions(st, nil, Nucleus4KTotalBudgetBytes, CompileOptions{
			StandingProfile: StandingProfileNucleus4K, AsOfDay: "2026-12-30", UnifiedLine: true,
		})
		found := false
		for _, c := range chosen {
			found = found || c.ID == e.ID
		}
		return found, SummarizePendingCorrections(st, traces)
	}
	if found, sum := compile(); !found || sum.Sent != 1 {
		t.Fatalf("initial found=%v summary=%+v", found, sum)
	}
	e.Flags = nil
	e.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{PendingDay: "2026-12-01"}}}
	if found, sum := compile(); found || sum.Total != 0 {
		t.Fatalf("after disposition found=%v summary=%+v", found, sum)
	}
	e.Verdicts = nil
	e.Flags = []string{entry.FlagFastHot + "2026-12-01"}
	if found, sum := compile(); !found || sum.Sent != 1 {
		t.Fatalf("after undo found=%v summary=%+v", found, sum)
	}
}
