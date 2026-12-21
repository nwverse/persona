package memorydream

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRulesSwitchDefaultsOff(t *testing.T) {
	ctx := context.Background()
	if rulesEnabled(ctx, nil) {
		t.Fatal("nil store must default the rules switch off")
	}
	store := make(preferencesTestStore)
	if rulesEnabled(ctx, store) {
		t.Fatal("missing key must default off")
	}
	if err := store.PutSetting(ctx, RulesSwitchKey, true); err != nil {
		t.Fatal(err)
	}
	if !rulesEnabled(ctx, store) {
		t.Fatal("explicit true must enable the rules switch")
	}
}

func TestRulesProgressKeyIsScopedPerSession(t *testing.T) {
	if got := RulesProgressKey("leader-1"); got != "assistant.memory_dream_rules.leader-1" {
		t.Fatalf("key = %q", got)
	}
	if RulesProgressKey("a") == RulesProgressKey("b") || RulesProgressKey("a") == ProgressKey {
		t.Fatal("rule watermark keys must be distinct per session and from the preference key")
	}
}

func TestSanitizeRuleKey(t *testing.T) {
	cases := map[string]string{
		"Verify Before Send": "verify_before_send",
		"do-TCC!":            "do-tcc",
		"  a..b__c  ":        "a..b__c",
		"UPPER.Case-Key_1":   "upper.case-key_1",
		"!@#":                "",
	}
	for in, want := range cases {
		if got := sanitizeRuleKey(in); got != want {
			t.Errorf("sanitizeRuleKey(%q) = %q, want %q", in, got, want)
		}
	}
	if !validRuleKey("ab") || !validRuleKey("a_b.c-d") {
		t.Fatal("expected keys to be valid")
	}
	if validRuleKey("a") || validRuleKey("A") || validRuleKey("a b") {
		t.Fatal("short/uppercase/spaced keys must be invalid")
	}
}

func TestValidateRuleCandidatesEvidenceAndSlugGate(t *testing.T) {
	originals := map[string]string{
		"m1": "你没读记忆吗？以后卡点先搜记忆再发卡。",
		"m2": "Always verify the diff before sending.",
	}
	slugs := map[string]bool{"owner-corrections": true}
	good := assistantwire.MemoryDreamRuleCandidate{
		RulebookSlug:    "owner-corrections",
		Key:             "recall-memory-first",
		CompactText:     "Search memory before posting a blocker card.",
		Priority:        70,
		SourceMessageID: "m2",
		SourceQuote:     "Always verify the diff before sending.",
	}
	withQuote := func(mut func(*assistantwire.MemoryDreamRuleCandidate)) assistantwire.MemoryDreamRuleCandidate {
		c := good
		mut(&c)
		return c
	}
	candidates := []assistantwire.MemoryDreamRuleCandidate{
		good,
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // unknown rulebook
			c.RulebookSlug = "does-not-exist"
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // quote not verbatim
			c.SourceQuote = "this sentence was never written"
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // quote too short
			c.SourceQuote = "verify"
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // empty key after sanitize
			c.Key = "!!!"
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // priority clamped, distinct key
			c.Key = "safety-repeat"
			c.Priority = 100
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // same identity as good → duplicate dropped
			c.Priority = 100
		}),
		withQuote(func(c *assistantwire.MemoryDreamRuleCandidate) { // quote matches another message by fallback
			c.SourceMessageID = "missing-id"
			c.SourceQuote = "以后卡点先搜记忆再发卡。"
			c.Key = "search-memory-card"
			c.CompactText = "Search memory before blocker cards."
		}),
	}
	got := validateRuleCandidates(candidates, slugs, originals)
	if len(got) != 3 {
		t.Fatalf("validated %d candidates: %+v", len(got), got)
	}
	if got[0].Priority != 70 || got[0].Key != "recall-memory-first" {
		t.Fatalf("first candidate = %+v", got[0])
	}
	if got[1].Priority != rulesMaxPriority || got[1].Key != "safety-repeat" {
		t.Fatalf("clamped candidate = %+v, want priority %d distinct key", got[1], rulesMaxPriority)
	}
	if got[2].Key != "search-memory-card" || got[2].SourceMessageID != "missing-id" {
		t.Fatalf("fallback candidate = %+v; id anchoring happens at enqueue", got[2])
	}
}

func TestRuleCandidateDedupeMergesRepeatCount(t *testing.T) {
	ctx := context.Background()
	st := make(preferencesTestStore)
	ps := ProposalsAt(st)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	mk := func(text string, repeat int) assistantwire.MemoryDreamProposalRecord {
		return assistantwire.MemoryDreamProposalRecord{
			MemoryDreamProposal: assistantwire.MemoryDreamProposal{
				ID:            assistantwire.MemoryDreamProposalID("prop-" + text),
				Scope:         assistantwire.MemoryDreamProposalScopeRuleCandidate,
				Status:        assistantwire.MemoryDreamProposalStatusPending,
				EntityKey:     "owner-corrections:recall-memory-first",
				EntityLabel:   text,
				EntityKind:    assistantwire.MemoryDreamProposalEntityKindGlobal,
				Lang:          assistantwire.MemoryDreamProposalLangEn,
				After:         text,
				Summary:       text,
				CreatedAt:     now.Format(time.RFC3339),
				RuleCandidate: &assistantwire.MemoryDreamRuleCandidate{RulebookSlug: "owner-corrections", Key: "recall-memory-first", CompactText: text, RepeatCount: repeat},
			},
		}
	}
	if _, changed, err := ps.UpsertPending(ctx, mk("first wording", 1)); err != nil || !changed {
		t.Fatalf("first upsert changed=%v err=%v", changed, err)
	}
	merged, changed, err := ps.UpsertPending(ctx, mk("second wording", 2))
	if err != nil || !changed {
		t.Fatalf("merge upsert changed=%v err=%v", changed, err)
	}
	if merged.RuleCandidate == nil || merged.RuleCandidate.CompactText != "second wording" {
		t.Fatalf("merged candidate = %+v, want newest wording", merged.RuleCandidate)
	}
	// First pass counted 1, second batch counted 2: merging accumulates distinct corrections across passes.
	if merged.RuleCandidate.RepeatCount != 3 {
		t.Fatalf("repeat count = %d, want 3", merged.RuleCandidate.RepeatCount)
	}
	pending, _ := ps.ListPending(ctx)
	if len(pending) != 1 {
		t.Fatalf("pending count = %d, want exactly 1", len(pending))
	}
}

func TestApproveRuleCandidateWritesAndSettles(t *testing.T) {
	ctx := context.Background()
	st := make(preferencesTestStore)
	ps := ProposalsAt(st)
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	rec := assistantwire.MemoryDreamProposalRecord{
		MemoryDreamProposal: assistantwire.MemoryDreamProposal{
			ID:            "prop-rule-1",
			Scope:         assistantwire.MemoryDreamProposalScopeRuleCandidate,
			Status:        assistantwire.MemoryDreamProposalStatusPending,
			EntityKey:     "owner-corrections:recall-memory-first",
			EntityLabel:   "Search memory first",
			EntityKind:    assistantwire.MemoryDreamProposalEntityKindGlobal,
			Lang:          assistantwire.MemoryDreamProposalLangEn,
			After:         "Search memory first",
			Summary:       "Search memory first",
			CreatedAt:     now.Format(time.RFC3339),
			RuleCandidate: &assistantwire.MemoryDreamRuleCandidate{RulebookSlug: "owner-corrections", Key: "recall-memory-first", CompactText: "Search memory first."},
		},
	}
	if _, _, err := ps.UpsertPending(ctx, rec); err != nil {
		t.Fatal(err)
	}
	runID := assistantwire.MemoryDreamOperationID("1766314800000-abcdef")
	claimed, err := ps.ClaimApplying(ctx, rec.ID, runID)
	if err != nil {
		t.Fatal(err)
	}
	var gotCandidate assistantwire.MemoryDreamRuleCandidate
	writer := func(_ context.Context, cand assistantwire.MemoryDreamRuleCandidate, at time.Time, idem string) error {
		gotCandidate = cand
		if at.IsZero() {
			t.Fatal("writer must receive the approval time")
		}
		if idem != string(runID) {
			t.Fatalf("idempotency key = %q, want run id %q", idem, runID)
		}
		return nil
	}
	resp, err := ApproveRuleCandidate(ctx, st, claimed, runID, now, writer)
	if err != nil {
		t.Fatal(err)
	}
	if gotCandidate.Key != "recall-memory-first" {
		t.Fatalf("writer got %+v", gotCandidate)
	}
	if resp.Proposal.Status != assistantwire.MemoryDreamProposalStatusApproved || resp.Proposal.AppliedRunID != runID {
		t.Fatalf("response = %+v", resp.Proposal)
	}
	again, _, err := ps.Get(ctx, rec.ID)
	if err != nil || again.Status != assistantwire.MemoryDreamProposalStatusApproved {
		t.Fatalf("stored proposal status=%q err=%v", again.Status, err)
	}
}

func TestApproveRuleCandidateRejectsMissingWriter(t *testing.T) {
	ctx := context.Background()
	st := make(preferencesTestStore)
	rec := assistantwire.MemoryDreamProposalRecord{
		MemoryDreamProposal: assistantwire.MemoryDreamProposal{
			ID: "prop-rule-nil", Scope: assistantwire.MemoryDreamProposalScopeRuleCandidate, Status: assistantwire.MemoryDreamProposalStatusPending,
			RuleCandidate: nil,
		},
	}
	ps := ProposalsAt(st)
	if _, _, err := ps.UpsertPending(ctx, rec); err != nil {
		t.Fatal(err)
	}
	claimed, err := ps.ClaimApplying(ctx, rec.ID, "1766314800000-abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApproveRuleCandidate(ctx, st, claimed, "1766314800000-abcdef", time.Now(), nil); err != ErrProposalConflict {
		t.Fatalf("err = %v, want ErrProposalConflict", err)
	}
}

func TestRejectRuleCandidateSettles(t *testing.T) {
	ctx := context.Background()
	st := make(preferencesTestStore)
	ps := ProposalsAt(st)
	rec := assistantwire.MemoryDreamProposalRecord{
		MemoryDreamProposal: assistantwire.MemoryDreamProposal{
			ID: "prop-rule-rej", Scope: assistantwire.MemoryDreamProposalScopeRuleCandidate, Status: assistantwire.MemoryDreamProposalStatusPending,
			RuleCandidate: &assistantwire.MemoryDreamRuleCandidate{RulebookSlug: "rb", Key: "k", CompactText: "x"},
		},
	}
	if _, _, err := ps.UpsertPending(ctx, rec); err != nil {
		t.Fatal(err)
	}
	resp, err := RejectRuleCandidate(ctx, st, rec.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Proposal.Status != assistantwire.MemoryDreamProposalStatusRejected {
		t.Fatalf("status = %q", resp.Proposal.Status)
	}
}
