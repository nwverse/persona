package ledger

import "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"

// S2RuleDiag is temporary read-only diagnostics for the promotion-impact audit.
type S2RuleDiag struct {
	RuleID             string   `json:"rule_id"`
	Status             string   `json:"status"`
	Origin             string   `json:"origin"`
	ConfirmedBy        string   `json:"confirmed_by"`
	MemoryClass        string   `json:"memory_class"`
	V07                bool     `json:"v07"`
	OK                 bool     `json:"ok"`
	Reason             string   `json:"reason"`
	Blocked            bool     `json:"blocked"`
	BlockReason        string   `json:"block_reason"`
	NonS6Quotes        int      `json:"non_s6_quotes"`
	Weeks              int      `json:"weeks"`
	Scenes             int      `json:"scenes"`
	HydratedWeeks      int      `json:"hydrated_weeks"`
	HydratedScenes     int      `json:"hydrated_scenes"`
	MinWeeks           int      `json:"min_weeks"`
	MinScenes          int      `json:"min_scenes"`
	ViolationCount     int      `json:"violation_count"`
	RecentViolations14 int      `json:"recent_violations_14d"`
	CounterCount       int      `json:"counter_count"`
	LatestActivityDay  string   `json:"latest_activity_day"`
	BasisWeeks         int      `json:"basis_weeks"`
	BasisScenes        int      `json:"basis_scenes"`
	BasisQuoteIDs      int      `json:"basis_quote_ids"`
	UserWeeks          []string `json:"user_weeks,omitempty"`
	SceneTypes         []string `json:"scene_types,omitempty"`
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
		MemoryClass: mc, V07: UsesV07Provenance(r), OK: ok, Reason: reason,
		Blocked: blocked, BlockReason: blockReason,
		NonS6Quotes: prov.NonS6UserQuotes, Weeks: len(prov.UserWeeks), Scenes: len(prov.SceneTypes),
		HydratedWeeks: len(r.HydratedWeeks), HydratedScenes: len(r.HydratedSceneTypes),
		MinWeeks: SchemeAMinISOWeeks + cb.ISOWeeksBoost, MinScenes: SchemeAMinSceneTypes + cb.SceneTypesBoost,
		ViolationCount: r.ViolationCount, RecentViolations14: r.RecentViolations14d,
		CounterCount: r.CounterCount, LatestActivityDay: prov.LatestActivityDay,
		UserWeeks: prov.UserWeeks, SceneTypes: prov.SceneTypes,
	}
	if basis != nil {
		d.BasisWeeks = basis.ISOWeeks
		d.BasisScenes = len(basis.SceneTypes)
		d.BasisQuoteIDs = len(basis.QuoteIDs)
	}
	return d
}
