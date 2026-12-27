package ledger

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestLedgerPrivacyTier_L2_O4_BoundClasses_Guardrail_AndImmutableSwap(t *testing.T) {
	type rec struct {
		t entry.PrivacyTier
		k entry.SourceKind
	}
	recs := map[string]rec{
		"e-work":        {entry.PrivacyWorkOrGeneral, entry.SourceNormal},
		"e-life":        {entry.PrivacyOwnerLife, entry.SourceNormal},
		"e-health":      {entry.PrivacyOwnerHealth, entry.SourceNormal},
		"e-tomb-health": {entry.PrivacyOwnerHealth, entry.SourceTombstone},
	}
	lookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if r, ok := recs[id]; ok {
			return r.t, r.k
		}
		return entry.PrivacyUnset, entry.SourceMissing
	}

	cases := []struct {
		name string
		rule *LedgerRule
		rv   int
		want entry.PrivacyTier
	}{
		{"L2_mixed_health", &LedgerRule{ID: "lr-1", Status: StatusHard, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-health"}, Text: "always verify"}, 1, entry.PrivacyOwnerHealth},
		{"L2_user_mixed_health", &LedgerRule{ID: "lr-2", Status: StatusActive, Origin: "user_authored", EvidenceIDs: []string{"e-work", "e-health"}, Text: "track metrics"}, 1, entry.PrivacyOwnerHealth},
		{"L2_mixed_life", &LedgerRule{ID: "lr-3", Status: StatusHard, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-life"}, Text: "keep concise"}, 1, entry.PrivacyWorkOrGeneral},
		{"O4_user_unbacked", &LedgerRule{ID: "lr-4", Status: StatusActive, Origin: "user_authored", EvidenceIDs: []string{"syn:manual-1"}, Text: "run tests"}, 1, entry.PrivacyWorkOrGeneral},
		{"O4_auto_unbacked", &LedgerRule{ID: "lr-5", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"syn:auto-1"}, Text: "auto rule"}, 1, entry.PrivacyOwnerLife},
		// Missing test #1: BoundClasses propagates life/health/missing.
		{"bound_classes_health", &LedgerRule{ID: "lr-bc-h", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work"}, BoundClasses: []string{"e-health"}, Text: "bound health"}, 1, entry.PrivacyOwnerHealth},
		{"bound_classes_life_only", &LedgerRule{ID: "lr-bc-l", Status: StatusActive, Origin: "extracted", BoundClasses: []string{"e-life"}, Text: "bound life"}, 1, entry.PrivacyOwnerLife},
		{"bound_classes_missing", &LedgerRule{ID: "lr-bc-m", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work"}, BoundClasses: []string{"no-such-class"}, Text: "bound missing"}, 1, entry.PrivacyOwnerLife},
		// MF-3: deleted/wrong health entry still elevates rule to health.
		{"tombstone_health", &LedgerRule{ID: "lr-th", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-tomb-health"}, Text: "with tombstone health"}, 1, entry.PrivacyOwnerHealth},
		// MF-4: GuardrailExempt with concrete private text cannot exempt legacy health text.
		{"guardrail_concrete_private_no_exempt", &LedgerRule{ID: "lr-ge-bad", Status: StatusActive, Origin: "user_authored", GuardrailExempt: true, Text: "remind about medication prescription and blood pressure"}, 0, entry.PrivacyOwnerHealth},
		{"guardrail_clean_exempt", &LedgerRule{ID: "lr-ge-ok", Status: StatusActive, Origin: "user_authored", GuardrailExempt: true, Text: "resting heart rate dashboard api retry rule"}, 0, entry.PrivacyWorkOrGeneral},
	}
	for _, tc := range cases {
		if got, _ := ComputeRulePrivacyTier(tc.rule, lookup, tc.rv, nil); got != tc.want {
			t.Errorf("%s: ComputeRulePrivacyTier = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Immutable SwapPrivacyTiers: must not mutate old snapshot, skips swap when unchanged, swaps on change, omits JSON field.
	dir := t.TempDir()
	h, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := h.Update(func(s *State) (bool, error) {
		s.Rules["lr-swap"] = &LedgerRule{ID: "lr-swap", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work"}, Text: "check outputs"}
		return true, nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	snap0 := h.Snapshot()
	oldRulePtr := snap0.Rules["lr-swap"]
	if oldRulePtr.PrivacyTier != entry.PrivacyUnset {
		t.Fatalf("initial rule PrivacyTier = %q, want unset", oldRulePtr.PrivacyTier)
	}
	if !h.SwapPrivacyTiers(lookup, 1, nil) {
		t.Fatalf("first SwapPrivacyTiers expected changed=true")
	}
	if oldRulePtr.PrivacyTier != entry.PrivacyUnset {
		t.Fatalf("SwapPrivacyTiers mutated previous snapshot rule in place!")
	}
	snap1 := h.Snapshot()
	if snap1 == snap0 || snap1.Rules["lr-swap"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("snap1 rule tier = %q, want work_or_general on new snapshot", snap1.Rules["lr-swap"].PrivacyTier)
	}
	if h.SwapPrivacyTiers(lookup, 1, nil) {
		t.Fatalf("second identical SwapPrivacyTiers expected changed=false")
	}
	if h.Snapshot() != snap1 {
		t.Fatalf("no-op SwapPrivacyTiers must keep identical snapshot pointer")
	}
	// JSON serialization must omit PrivacyTier completely.
	raw, err := json.Marshal(snap1.Rules["lr-swap"])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("LedgerRule JSON must not contain PrivacyTier: %s", string(raw))
	}
}
