package memsrc

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const segmentAsOf = "2026-12-30"

func pendingStoreEntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Type: "correction", Status: entry.Candidate,
		Origin: entry.Behavior, Text: text, First: "2026-11-01", Last: "2026-11-01",
		Flags: []string{entry.FlagFastHot + "2026-11-01"},
	}
}

func segmentLedgerRule(id, text string) entry.ResidentLedgerItem {
	return entry.ResidentLedgerItem{
		ID: id, Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusActive,
		Origin: "user_authored", ConfirmedBy: "user", Text: text,
		EvidenceCount: 1, LastEvidenceAt: "2026-12-01",
	}
}

func compileSegmentFixture(t *testing.T, st *store.State, extras []Extra, profile string) ([]Entry, []Candidate, []entry.ExitTraceItem) {
	t.Helper()
	ClearPagePoolCache()
	opts := CompileOptions{StandingProfile: profile, AsOfDay: segmentAsOf, UnifiedLine: true}
	cands, traces := CompileResidentWithOptions(st, extras, Nucleus4KTotalBudgetBytes, opts)
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: 500, AsOfDay: segmentAsOf,
		StandingProfile: profile, ResidentBytes: Nucleus4KTotalBudgetBytes, UnifiedLine: true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	return res.Entries, cands, traces
}

func pageByID(entries []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range entries {
		out[e.ID] = e
	}
	return out
}

func traceReason(traces []entry.ExitTraceItem, id string) string {
	for _, tr := range traces {
		if tr.ID == id {
			return tr.ExcludeReason
		}
	}
	return ""
}

func TestRealPath11PendingAnd61CatalogRowsNotLost(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for i := 0; i < 11; i++ {
		e := pendingStoreEntry(fmt.Sprintf("i-pending%02d", i), fmt.Sprintf("Synthetic pending requirement %02d", i))
		st.Entries[e.ID] = e
	}
	rules := make([]entry.ResidentLedgerItem, 0, 61)
	for i := 0; i < 61; i++ {
		rules = append(rules, segmentLedgerRule(fmt.Sprintf("lr-catalog%02d", i), fmt.Sprintf("Synthetic catalog requirement %02d", i)))
	}
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: rules}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	pending, catalog := 0, 0
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("i-pending%02d", i)
		if e := byID[id]; !e.Standing || !strings.HasPrefix(e.Text, pendingCorrectionTag) {
			t.Fatalf("%s missing from pending segment: %+v", id, e)
		}
		pending++
	}
	for i := 0; i < 61; i++ {
		id := fmt.Sprintf("lr-catalog%02d", i)
		e := byID[id]
		if !e.Standing || !strings.HasPrefix(e.Text, sceneCatalogTag) {
			t.Fatalf("%s missing from catalog segment: %+v", id, e)
		}
		if e.Who == nil || len(e.Who.Executors) != 2 || e.Who.Executors[0] != "main" || e.Who.Executors[1] != "leader" {
			t.Fatalf("%s who=%+v", id, e.Who)
		}
		catalog++
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 11 || sum.Sent != 11 || sum.Blocked != 0 {
		t.Fatalf("pending summary=%+v", sum)
	}
}

func TestRealPathOldProfilesKeepSevenDayHotSlot(t *testing.T) {
	e := pendingStoreEntry("i-oldpending", "Synthetic old unresolved correction")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	now, _ := time.Parse("2006-01-02", segmentAsOf)
	if _, ok := HotSlotCandidate(st, e, nil, now); ok {
		t.Fatal("hardeval-compatible HotSlotCandidate accepted an expired fast_hot row")
	}
	for _, profile := range []string{StandingProfileLegacy, StandingProfileCore15, StandingProfileApplicability, StandingProfileNucleus4K} {
		_, cands, _ := compileSegmentFixture(t, st, nil, profile)
		found := false
		for _, c := range cands {
			found = found || c.ID == e.ID && c.Bucket == BucketHot
		}
		if profile == StandingProfileNucleus4K && !found {
			t.Fatalf("%s did not admit old pending correction", profile)
		}
		if profile != StandingProfileNucleus4K && found {
			t.Fatalf("%s admitted expired pending correction into hot layer", profile)
		}
	}
}

func TestRealPathPendingDomainsAndSubjects(t *testing.T) {
	life := pendingStoreEntry("i-lifedomain", "Synthetic life-domain correction")
	life.Domain = entry.Life
	health := pendingStoreEntry("i-healthdomain", "Synthetic health-domain correction")
	health.Domain = "health"
	work := pendingStoreEntry("i-workdomain", "Synthetic work-domain correction")
	work.Domain = entry.Work
	st := &store.State{Entries: map[string]*entry.Entry{life.ID: life, health.ID: health, work.ID: work}}
	entries, _, traces := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if !byID[work.ID].Standing {
		t.Fatalf("work-domain correction blocked: %+v", byID[work.ID])
	}
	for _, id := range []string{life.ID, health.ID} {
		if byID[id].Standing {
			t.Fatalf("%s was sent despite life/health domain", id)
		}
		if reason := traceReason(traces, id); reason != entry.ExitReasonNucleus4KDomainRecallOnly {
			t.Fatalf("%s reason=%q", id, reason)
		}
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 3 || sum.Sent != 1 || sum.Blocked != 2 || sum.Reasons[entry.ExitReasonNucleus4KDomainRecallOnly] != 2 {
		t.Fatalf("summary=%+v", sum)
	}
}

func TestRealPathCatalogActorLimitBeforeWireGate(t *testing.T) {
	worker := segmentLedgerRule("lr-workeronly", "Synthetic worker-only catalog rule")
	worker.Executors = []string{"worker"}
	hard := entry.ResidentLedgerItem{
		ID: "lr-hard-prefix", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard,
		Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		Text:      "[场合] Synthetic hard rule whose own wording starts with the catalog tag",
		Executors: []string{"worker"}, EvidenceCount: 1, LastEvidenceAt: "2026-12-01",
	}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{worker, hard}}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if byID[worker.ID].Standing {
		t.Fatal("worker-only catalog row was sent")
	}
	if reason := traceReason(traces, worker.ID); reason != entry.ExitReasonApplicabilityNoSend {
		t.Fatalf("worker-only catalog reason=%q", reason)
	}
	if e := byID[hard.ID]; !e.Standing || e.Who == nil || len(e.Who.Executors) != 1 || e.Who.Executors[0] != "worker" {
		t.Fatalf("hard row actor restriction changed: standing=%v who=%+v", e.Standing, e.Who)
	}
}

func TestRealPathCatalogGrantAuthority(t *testing.T) {
	supervisor := segmentLedgerRule("lr-supervisor-grant", "Synthetic supervisor grant catalog rule")
	supervisor.Origin = "extracted"
	supervisor.ConfirmedBy = entry.ConfirmedBySupervisor
	supervisor.HardReason = entry.HardReasonSupervisor
	supervisor.PermissionPolarity = entry.PermissionGrantOrRelax
	user := segmentLedgerRule("lr-user-grant", "Synthetic user grant catalog rule")
	user.PermissionPolarity = entry.PermissionGrantOrRelax
	st := &store.State{Entries: map[string]*entry.Entry{}}
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{supervisor, user}}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if byID[supervisor.ID].Standing {
		t.Fatal("supervisor-only grant/relax rule entered catalog")
	}
	if reason := traceReason(traces, supervisor.ID); reason != entry.ExitReasonPendingUserConfirm {
		t.Fatalf("supervisor grant reason=%q", reason)
	}
	if !byID[user.ID].Standing || !strings.HasPrefix(byID[user.ID].Text, sceneCatalogTag) {
		t.Fatalf("user-authored grant rule missing catalog: %+v", byID[user.ID])
	}
}

func TestRealPathPendingOpsExemptionPreservesGrantReason(t *testing.T) {
	ops := pendingStoreEntry("i-opsmention", "Synthetic correction mentioning CI 门禁 and 工作树 and 推分支")
	ops.MemoryClassV06 = entry.ClassEnvProcedure
	grant := pendingStoreEntry("i-granttool", "Synthetic tool correction granting temporary permission")
	grant.Facet = entry.Tools
	grant.Flags = append(grant.Flags, entry.PermissionGrantOrRelax)
	st := &store.State{Entries: map[string]*entry.Entry{ops.ID: ops, grant.ID: grant}}
	if !entry.IsOpsRunbookEntry(ops) {
		t.Fatal("ops fixture did not trigger the existing ops classifier")
	}
	entries, _, traces := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if !byID[ops.ID].Standing {
		t.Fatalf("ops-mentioned correction blocked: reason=%q", traceReason(traces, ops.ID))
	}
	if byID[grant.ID].Standing {
		t.Fatal("grant/relax tool correction was sent")
	}
	if reason := traceReason(traces, grant.ID); reason != entry.Band0ExcludeGrantOrRelax {
		t.Fatalf("grant reason=%q, want %q (trace=%+v)", reason, entry.Band0ExcludeGrantOrRelax, traces)
	}
}

func TestRealPathPendingWithLedgerRefSurvivesHardCoverage(t *testing.T) {
	pending := pendingStoreEntry("i-coveredrepeat", "Synthetic repeated correction covered by a hard rule")
	pending.LedgerRef = "lr-covering-hard"
	st := &store.State{Entries: map[string]*entry.Entry{pending.ID: pending}}
	hard := entry.ResidentLedgerItem{
		ID: "lr-covering-hard", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard,
		Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		Text: "Synthetic hard rule covering the repeated correction", CoveredIDs: []string{pending.ID},
		EvidenceCount: 2, LastEvidenceAt: "2026-12-01",
	}
	entries, _, _ := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{hard}}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if !byID[hard.ID].Standing || !byID[pending.ID].Standing {
		t.Fatalf("hard=%+v pending=%+v", byID[hard.ID], byID[pending.ID])
	}
}

func TestRealPathDispositionRoundtripAndActorWhoShape(t *testing.T) {
	e := pendingStoreEntry("i-roundtrip", "Synthetic disposition roundtrip correction")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	compile := func() map[string]Entry {
		entries, _, _ := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
		return pageByID(entries)
	}
	if !compile()[e.ID].Standing {
		t.Fatal("pending row missing before disposition")
	}
	e.Flags = nil
	e.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{PendingDay: "2026-11-01"}}}
	if compile()[e.ID].Standing {
		t.Fatal("resolved row remained in pending segment")
	}
	e.Verdicts = nil
	e.Flags = []string{entry.FlagFastHot + "2026-11-01"}
	if !compile()[e.ID].Standing {
		t.Fatal("undone row did not return")
	}
}
