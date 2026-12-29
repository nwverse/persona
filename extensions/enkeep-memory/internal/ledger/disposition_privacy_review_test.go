package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestComputeRulePrivacyTierUsesSupervisorDecisionOwnership(t *testing.T) {
	r := dispLedgerRule("rule-privacy", StatusActive)
	r.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
	r.EvidenceIDs = []string{"missing-evidence"}
	lookup := func(string) (entry.PrivacyTier, entry.SourceKind) {
		return entry.PrivacyWorkOrGeneral, entry.SourceNormal
	}
	tier, reason := ComputeRulePrivacyTier(r, lookup, 1, nil)
	if tier != entry.PrivacyWorkOrGeneral || reason == "backing:unknown" {
		t.Fatalf("supervisor decision did not use user-owned privacy mode: tier=%v reason=%q", tier, reason)
	}
}

func TestEvaluateCountersOnlyProposesForSupervisorDecision(t *testing.T) {
	r := dispLedgerRule("rule-counter", StatusActive)
	r.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
	r.CounterCount = 3
	r.CounterDays = []string{"2026-12-29"}
	for i := 0; i < 3; i++ {
		r.CounterEvents = append(r.CounterEvents, SightingEvent{ID: "counter-" + string(rune('a'+i)), Day: "2026-12-29"})
	}
	demoted, proposal := EvaluateCounters(r, []string{"2026-12-29"}, "2026-12-30")
	if demoted || r.Status != StatusActive || proposal == nil || proposal.Kind != PropRuleReconcile {
		t.Fatalf("supervisor counters demoted rule: demoted=%v status=%s proposal=%+v", demoted, r.Status, proposal)
	}
}
