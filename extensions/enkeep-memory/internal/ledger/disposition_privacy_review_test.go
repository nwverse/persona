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
