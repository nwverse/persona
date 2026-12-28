package ledger

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestStandingRetentionUpgradeBootstrapAndRollbackRoundtrip(t *testing.T) {
	storeSt := &store.State{
		Entries: map[string]*entry.Entry{
			"e-inc": {
				ID: "e-inc", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-18",
				Text: "Keep independent judgment instead of agreeing blindly.",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-legacy-1", Day: "2026-12-18",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
					Quote: "Do not blindly agree.",
				}},
			},
			"e-new": {
				ID: "e-new", Facet: entry.Interaction, Status: entry.Stable, Last: "2026-12-29",
				Text: "Never repeat boilerplate disclaimers.",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-legacy-2", Day: "2026-12-29",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
					Quote: "Skip boilerplate.",
				}},
			},
		},
	}

	// 1. Legacy pre-upgrade ledger-state.json has NO standing_tracked_at / standing_since / provenance_status.
	legacyJSON := `{
		"version": 1,
		"updated_at": "2026-12-22",
		"rules": {
			"lr-incumbent-unclear": {
				"id": "lr-incumbent-unclear",
				"kind": "rule",
				"scope": "global",
				"text": "Keep independent judgment instead of agreeing blindly.",
				"status": "hard",
				"origin": "corroborated_clue",
				"confirmed_by": "evidence_auto",
				"hard_reason": "violation_promoted",
				"confirmed_at": "2026-12-10",
				"evidence_count": 6,
				"violation_count": 4,
				"evidence_ids": ["e-inc@chats/persona-legacy-1@2026-12-18"],
				"last_evidence_at": "2026-12-18"
			},
			"lr-user-hard": {
				"id": "lr-user-hard",
				"kind": "rule",
				"scope": "global",
				"text": "State prerequisites and test boundaries alongside conclusions.",
				"status": "hard",
				"origin": "overview_synth",
				"confirmed_by": "user",
				"hard_reason": "user_confirmed",
				"confirmed_at": "2026-12-14",
				"evidence_count": 4,
				"violation_count": 3,
				"last_evidence_at": "2026-12-20"
			}
		}
	}`

	var st State
	if err := json.Unmarshal([]byte(legacyJSON), &st); err != nil {
		t.Fatalf("unmarshal legacy ledger: %v", err)
	}
	if st.StandingTrackedAt != "" {
		t.Fatalf("expected empty StandingTrackedAt on legacy snapshot, got %q", st.StandingTrackedAt)
	}

	// Upgrade moment (before first standing write): non-user/seed hard rule receives LegacyStandingBootstrap=true
	// so it never drops out on the first post-upgrade compilation.
	items := st.ExportResidentWithPolicy(storeSt, "2026-12-26", DefaultPolicy())
	byID := map[string]entry.ResidentLedgerItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if !byID["lr-incumbent-unclear"].LegacyStandingBootstrap {
		t.Fatalf("legacy pre-upgrade auto-hard rule must carry LegacyStandingBootstrap=true on first compile (got %+v)", byID["lr-incumbent-unclear"])
	}
	if byID["lr-user-hard"].LegacyStandingBootstrap {
		t.Fatalf("user-confirmed hard rule does not need LegacyStandingBootstrap")
	}

	// 2. First post-upgrade publish records actual standing outcome -> closes bootstrap.
	changed := st.RecordStandingOutcome(
		map[string]bool{"lr-incumbent-unclear": true, "lr-user-hard": true},
		map[string]bool{"lr-incumbent-unclear": true},
		"2026-12-28",
	)
	if !changed {
		t.Fatalf("first RecordStandingOutcome must report changed=true")
	}
	if st.StandingTrackedAt != "2026-12-28" {
		t.Fatalf("StandingTrackedAt = %q, want 2026-12-28", st.StandingTrackedAt)
	}
	if r := st.Rules["lr-incumbent-unclear"]; r.StandingSince != "2026-12-28" || r.ProvenanceStatus != entry.ProvenanceStatusPending {
		t.Fatalf("incumbent after RecordStandingOutcome = (since=%q, prov=%q), want (2026-12-28, provenance_pending)", r.StandingSince, r.ProvenanceStatus)
	}
	// Idempotent second call with identical standing set produces zero spurious writes.
	if st.RecordStandingOutcome(
		map[string]bool{"lr-incumbent-unclear": true, "lr-user-hard": true},
		map[string]bool{"lr-incumbent-unclear": true},
		"2026-12-29",
	) {
		t.Fatalf("unchanged standing set must not trigger a write")
	}

	// After bootstrap is closed, a brand-new hard rule added later gets StandingSince=="" and LegacyStandingBootstrap=false.
	st.Rules["lr-brand-new"] = &LedgerRule{
		ID: "lr-brand-new", Kind: KindRule, Scope: "global",
		Text: "Never repeat boilerplate disclaimers.", Status: StatusHard,
		Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
		ConfirmedAt: "2026-12-29", EvidenceCount: 3, ViolationCount: 2,
		EvidenceIDs: []string{"e-new@chats/persona-legacy-2@2026-12-29"}, LastEvidenceAt: "2026-12-29",
	}
	afterItems := st.ExportResidentWithPolicy(storeSt, "2026-12-29", DefaultPolicy())
	afterByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range afterItems {
		afterByID[it.ID] = it
	}
	if afterByID["lr-incumbent-unclear"].StandingSince != "2026-12-28" || afterByID["lr-incumbent-unclear"].LegacyStandingBootstrap {
		t.Fatalf("tracked incumbent export = %+v, want StandingSince=2026-12-28 and LegacyStandingBootstrap=false", afterByID["lr-incumbent-unclear"])
	}
	if afterByID["lr-brand-new"].StandingSince != "" || afterByID["lr-brand-new"].LegacyStandingBootstrap {
		t.Fatalf("brand-new rule after StandingTrackedAt must have empty StandingSince and LegacyStandingBootstrap=false, got %+v", afterByID["lr-brand-new"])
	}

	// 3. Rollback to old version (Case A: old version reads JSON ignoring unknown fields; Case B: old version re-saves stripping new fields)
	// then re-upgrade to new version -> zero data loss, zero corruption, re-bootstrap protects incumbent.
	newBytes, err := json.Marshal(&st)
	if err != nil {
		t.Fatalf("marshal new state: %v", err)
	}
	// Simulate an older binary without standing_tracked_at / standing_since / provenance_status unmarshaling and re-saving.
	type legacyRuleView struct {
		ID             string     `json:"id"`
		Kind           RuleKind   `json:"kind"`
		Scope          string     `json:"scope"`
		Text           string     `json:"text"`
		Status         RuleStatus `json:"status"`
		Origin         string     `json:"origin,omitempty"`
		ConfirmedBy    string     `json:"confirmed_by,omitempty"`
		HardReason     string     `json:"hard_reason,omitempty"`
		ConfirmedAt    string     `json:"confirmed_at,omitempty"`
		EvidenceCount  int        `json:"evidence_count"`
		ViolationCount int        `json:"violation_count"`
		EvidenceIDs    []string   `json:"evidence_ids,omitempty"`
		LastEvidenceAt string     `json:"last_evidence_at,omitempty"`
	}
	type legacyStateView struct {
		Version   int                        `json:"version"`
		UpdatedAt string                     `json:"updated_at,omitempty"`
		Rules     map[string]*legacyRuleView `json:"rules"`
	}
	var oldSt legacyStateView
	if err := json.Unmarshal(newBytes, &oldSt); err != nil {
		t.Fatalf("old binary failed to read new ledger-state.json: %v", err)
	}
	resavedByOld, err := json.Marshal(&oldSt)
	if err != nil {
		t.Fatalf("old binary marshal: %v", err)
	}
	var reupgraded State
	if err := json.Unmarshal(resavedByOld, &reupgraded); err != nil {
		t.Fatalf("new binary failed to read old-resaved ledger-state.json: %v", err)
	}
	reItems := reupgraded.ExportResidentWithPolicy(storeSt, "2026-12-29", DefaultPolicy())
	reByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range reItems {
		reByID[it.ID] = it
	}
	if !reByID["lr-incumbent-unclear"].LegacyStandingBootstrap {
		t.Fatalf("after rollback+resave+reupgrade, incumbent must re-enter LegacyStandingBootstrap cleanly instead of dropping out (got %+v)", reByID["lr-incumbent-unclear"])
	}

	// 4. User revocation actions immediately clear StandingSince and ProvenanceStatus.
	st.DemoteRule("lr-incumbent-unclear", "2026-12-29")
	if r := st.Rules["lr-incumbent-unclear"]; r.StandingSince != "" || r.ProvenanceStatus != "" || r.Status != StatusDemoted {
		t.Fatalf("DemoteRule did not clear standing retention fields: %+v", r)
	}
	st.Rules["lr-stepdown"] = &LedgerRule{
		ID: "lr-stepdown", Kind: KindRule, Scope: "global", Text: "Test step-down.",
		Status: StatusHard, StandingSince: "2026-12-28", ProvenanceStatus: entry.ProvenanceStatusPending,
	}
	if !st.StepDownHard("lr-stepdown", "2026-12-29") {
		t.Fatalf("StepDownHard failed")
	}
	if r := st.Rules["lr-stepdown"]; r.StandingSince != "" || r.ProvenanceStatus != "" || r.Status != StatusActive {
		t.Fatalf("StepDownHard did not clear standing retention fields: %+v", r)
	}
	st.Rules["lr-retire"] = &LedgerRule{
		ID: "lr-retire", Kind: KindRule, Scope: "global", Text: "Test retire.",
		Status: StatusHard, StandingSince: "2026-12-28", ProvenanceStatus: entry.ProvenanceStatusPending,
	}
	if !st.RetireRuleWithTombstone("lr-retire", "user", "2026-12-29", "user_wrong") {
		t.Fatalf("RetireRuleWithTombstone failed")
	}
	if r := st.Rules["lr-retire"]; r.StandingSince != "" || r.ProvenanceStatus != "" || r.Status != StatusRetired {
		t.Fatalf("RetireRuleWithTombstone did not clear standing retention fields: %+v", r)
	}
}
