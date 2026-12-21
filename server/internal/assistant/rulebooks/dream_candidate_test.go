package rulebooks

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func newDreamCandidateComponent(t *testing.T) (*Component, *rbLedgerProvStore) {
	t.Helper()
	base := platformtest.NewBase(t)
	ledger := newRBLedgerProvStore(base.MemStore())
	cfg := assistantwire.RulebookConfig{Slug: "owner-corrections", Title: "Owner corrections"}
	h := &rbProvHost{FakeBase: base, store: ledger, books: []assistantwire.RulebookConfig{cfg}}
	return New(h), ledger
}

func TestWriteDreamRuleCandidateValidatesAndStampsOwner(t *testing.T) {
	ctx := context.Background()
	c, ledger := newDreamCandidateComponent(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cand := assistantwire.MemoryDreamRuleCandidate{
		RulebookSlug:    "owner-corrections",
		Key:             "recall-memory-first",
		Group:           "memory",
		CompactText:     "Search memory before posting a blocker card.",
		FullText:        "When a blocker is reported, search memory first.",
		Priority:        99, // clamped below the hard threshold
		SourceSession:   "leader-1",
		SourceMessageID: "msg-1",
		SourceQuote:     "search memory first",
	}
	if err := c.WriteDreamRuleCandidate(ctx, cand, now, "run-1"); err != nil {
		t.Fatal(err)
	}
	if len(ledger.entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(ledger.entries))
	}
	e := ledger.entries[0]
	if e.By != "user" || e.Trust != "user_verbatim" {
		t.Fatalf("stamp = %s/%s", e.By, e.Trust)
	}
	if e.Rule == nil || e.Rule.Priority != dreamCandidateMaxPriority {
		t.Fatalf("rule = %+v, priority must clamp to %d", e.Rule, dreamCandidateMaxPriority)
	}
	if e.Rule.CompactText != cand.CompactText || e.Rule.Group != "memory" {
		t.Fatalf("rule fields = %+v", e.Rule)
	}
	if e.Source.Session != "leader-1" || e.Source.Message != "msg-1" {
		t.Fatalf("source = %+v", e.Source)
	}
	if e.Quote != "search memory first" {
		t.Fatalf("quote = %q", e.Quote)
	}
	if e.Status != "active" {
		t.Fatalf("status = %q", e.Status)
	}
}

func TestWriteDreamRuleCandidateReplacesSameKey(t *testing.T) {
	ctx := context.Background()
	c, ledger := newDreamCandidateComponent(t)
	now := time.Now().UTC()
	first := assistantwire.MemoryDreamRuleCandidate{RulebookSlug: "owner-corrections", Key: "kk", CompactText: "First rule text.", SourceQuote: "first correction quote"}
	if err := c.WriteDreamRuleCandidate(ctx, first, now, "run-1"); err != nil {
		t.Fatal(err)
	}
	firstID := ledger.entries[0].ID
	second := assistantwire.MemoryDreamRuleCandidate{RulebookSlug: "owner-corrections", Key: "kk", CompactText: "Second rule text.", SourceQuote: "second correction quote"}
	if err := c.WriteDreamRuleCandidate(ctx, second, now.Add(time.Minute), "run-2"); err != nil {
		t.Fatal(err)
	}
	all, err := c.Entries(ctx, "owner-corrections", true)
	if err != nil {
		t.Fatal(err)
	}
	var activeCount int
	var predecessorRetired, successorActive bool
	for _, e := range all {
		if e.ID == firstID && e.Status == "superseded" {
			predecessorRetired = true
		}
		if e.Rule != nil && e.Rule.Key == "kk" && e.Status == "active" {
			activeCount++
			if e.Text == "Second rule text." {
				successorActive = true
			}
		}
	}
	if !predecessorRetired || !successorActive || activeCount != 1 {
		t.Fatalf("predecessorRetired=%v successorActive=%v activeCount=%d entries=%+v",
			predecessorRetired, successorActive, activeCount, all)
	}
}

func TestWriteDreamRuleCandidateRejectsUnknownBookAndBadShape(t *testing.T) {
	ctx := context.Background()
	c, _ := newDreamCandidateComponent(t)
	now := time.Now().UTC()
	bad := []assistantwire.MemoryDreamRuleCandidate{
		{RulebookSlug: "missing", Key: "kk", CompactText: "x"},
		{RulebookSlug: "owner-corrections", Key: "", CompactText: "x"},
		{RulebookSlug: "owner-corrections", Key: "kk", CompactText: ""},
	}
	for _, cand := range bad {
		if err := c.WriteDreamRuleCandidate(ctx, cand, now, "run-x"); err == nil {
			t.Fatalf("candidate %+v must fail", cand)
		}
	}
}

func TestRulebookSlugsListsConfigured(t *testing.T) {
	ctx := context.Background()
	c, _ := newDreamCandidateComponent(t)
	got := c.RulebookSlugs(ctx)
	if len(got) != 1 || got[0] != "owner-corrections" {
		t.Fatalf("slugs = %v", got)
	}
}
