package ledger

import (
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// S2RuleDiag is temporary read-only diagnostics for the promotion-impact audit.
type S2RuleDiag struct {
	RuleID              string   `json:"rule_id"`
	Status              string   `json:"status"`
	Origin              string   `json:"origin"`
	ConfirmedBy         string   `json:"confirmed_by"`
	MemoryClass         string   `json:"memory_class"`
	V07                 bool     `json:"v07"`
	OK                  bool     `json:"ok"`
	Reason              string   `json:"reason"`
	Blocked             bool     `json:"blocked"`
	BlockReason         string   `json:"block_reason"`
	NonS6Quotes         int      `json:"non_s6_quotes"`
	Weeks               int      `json:"weeks"`
	Scenes              int      `json:"scenes"`
	HydratedWeeks       int      `json:"hydrated_weeks"`
	HydratedScenes      int      `json:"hydrated_scenes"`
	ObsWeeks            int      `json:"obs_weeks"`
	ObsScenes           int      `json:"obs_scenes"`
	DefaultOwnerWeeks   int      `json:"default_owner_weeks"`
	AllEvidenceScenes   int      `json:"all_evidence_scenes"`
	MemberSummaryWeeks  int      `json:"member_summary_weeks"`
	MemberSummaryScenes int      `json:"member_summary_scenes"`
	VerifiedQuotes      int      `json:"verified_quotes"`
	VerifiedWeeks       int      `json:"verified_weeks"`
	VerifiedScenes      int      `json:"verified_scenes"`
	VerifiedPass        bool     `json:"verified_pass"`
	MinWeeks            int      `json:"min_weeks"`
	MinScenes           int      `json:"min_scenes"`
	ViolationCount      int      `json:"violation_count"`
	RecentViolations14  int      `json:"recent_violations_14d"`
	CounterCount        int      `json:"counter_count"`
	LatestActivityDay   string   `json:"latest_activity_day"`
	BasisWeeks          int      `json:"basis_weeks"`
	BasisScenes         int      `json:"basis_scenes"`
	BasisQuoteIDs       int      `json:"basis_quote_ids"`
	UserWeeks           []string `json:"user_weeks,omitempty"`
	SceneTypes          []string `json:"scene_types,omitempty"`
}

func S2DiagnoseRule(s *State, st *store.State, r *LedgerRule, asOf string) S2RuleDiag {
	pol := DefaultPolicy()
	mc := ruleMemoryClassV06With(r, st, false, nil)
	cb := s.circuitBreakerForWith(mc, r.Origin, asOf, nil)
	blocked, blockReason := s.isRuleBlockedBySafetyGatesWith(r, st, false, nil)
	prov := collectRuleProvenanceWith(r, st, nil)
	ok, basis, reason := s.MeetsSchemeA(r, st, asOf)
	d := S2RuleDiag{
		RuleID: r.ID, Status: string(r.Status), Origin: r.Origin, ConfirmedBy: r.ConfirmedBy,
		MemoryClass: string(mc), V07: UsesV07Provenance(r), OK: ok, Reason: reason,
		Blocked: blocked, BlockReason: blockReason,
		NonS6Quotes: prov.NonS6UserQuotes, Weeks: len(prov.UserWeeks), Scenes: len(prov.SceneTypes),
		HydratedWeeks: len(r.HydratedWeeks), HydratedScenes: len(r.HydratedSceneTypes),
		MinWeeks: SchemeAMinISOWeeks + cb.ISOWeeksBoost, MinScenes: SchemeAMinSceneTypes + cb.SceneTypesBoost,
		ViolationCount: r.ViolationCount, RecentViolations14: r.RecentViol14d,
		CounterCount: r.CounterCount, LatestActivityDay: prov.LatestActivityDay,
		UserWeeks: prov.UserWeeks, SceneTypes: prov.SceneTypes,
	}
	if basis != nil {
		d.BasisWeeks, d.BasisScenes, d.BasisQuoteIDs = basis.ISOWeeks, len(basis.SceneTypes), len(basis.QuoteIDs)
	}
	obsW, obsS := map[string]bool{}, map[string]bool{}
	defW, allS := map[string]bool{}, map[string]bool{}
	memW, memS := map[string]bool{}, map[string]bool{}
	verW, verS := map[string]bool{}, map[string]bool{}
	verifiedQuotes := 0
	seenEvidence := map[string]bool{}
	scanVerified := func(item *entry.Entry) {
		if item == nil {
			return
		}
		for i, ev := range st.EntryEvidence(item) {
			key := fmt.Sprintf("%s#%d", item.ID, i)
			if seenEvidence[key] {
				continue
			}
			seenEvidence[key] = true
			hint := st.QuoteHint(ev.Ref)
			if entry.IsVerifiedOwnerEvidenceResolved(ev, hint, st.QuoteOf(ev), true) {
				verifiedQuotes++
				if wk := entry.ISOWeekOfDay(ev.Day); wk != "" { verW[wk] = true }
				if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" { verS[sc] = true }
			}
		}
	}
	batch := newIndexOnlyBatchCtx(s, st, asOf, pol)
	for _, root := range batch.backingEntries(r, st) {
		for _, item := range expandEntryForHydration(st, root) {
			w, sc := st.EntryObservedProvenance(item)
			for _, x := range w { obsW[x] = true }
			for _, x := range sc { obsS[x] = true }
			for _, ev := range st.EntryEvidence(item) {
				hint := st.QuoteHint(ev.Ref)
				if entry.IsOwnerQuote(ev, hint, entry.ProfileDefault) {
					if wk := entry.ISOWeekOfDay(ev.Day); wk != "" { defW[wk] = true }
				}
				if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" { allS[sc] = true }
			}
			scanVerified(item)
		}
		if len(root.Members) > 0 && (root.Grain == entry.Class || root.Grain == entry.Abstract) {
			for _, mid := range root.Members {
				m := st.Entries[mid]
				if m == nil && st.ColdStore() != nil {
					m, _, _ = st.ColdStore().LookupEntry(mid)
				}
				if m != nil && m.Live() && m.Grain != entry.Abstract {
					scanVerified(m)
				}
			}
		}
		if root.Grain == entry.Abstract && st.EntryEvidenceCount(root) == 0 {
			if ms := st.MemberSummaryOf(root); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
				for _, w := range ms.Ledger.Hydrate.Weeks { memW[w] = true }
				for _, sc := range ms.Ledger.Hydrate.Scenes { memS[sc] = true }
			}
		}
	}
	d.ObsWeeks, d.ObsScenes = len(obsW), len(obsS)
	d.DefaultOwnerWeeks, d.AllEvidenceScenes = len(defW), len(allS)
	d.MemberSummaryWeeks, d.MemberSummaryScenes = len(memW), len(memS)
	d.VerifiedQuotes, d.VerifiedWeeks, d.VerifiedScenes = verifiedQuotes, len(verW), len(verS)
	d.VerifiedPass = verifiedQuotes >= SchemeAMinNonS6Quotes && len(verW) >= d.MinWeeks && len(verS) >= d.MinScenes
	return d
}

// S2HydrateAlreadyMapped runs the deterministic first-day hydration step in memory.
func S2HydrateAlreadyMapped(st *store.State, s *State) int {
	return hydrateAlreadyMappedEntries(st, s)
}
