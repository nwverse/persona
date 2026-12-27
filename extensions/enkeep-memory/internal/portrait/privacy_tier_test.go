package portrait

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestPortraitPrivacyTiers_L5_LedgerRef_RefreshReuse_AndImmutability(t *testing.T) {
	stStore, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	stStore.S.DomainRelabelVersion = 1
	stStore.S.Entries["e-work"] = &entry.Entry{
		ID: "e-work", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work,
		Text: "prefers small focused pull requests with clear tests", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/1", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "keep PRs small"}},
	}
	stStore.S.Entries["e-hobby"] = &entry.Entry{
		ID: "e-hobby", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Domain: entry.Life,
		Text: "enjoys weekend landscape photography", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/2", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "shooting landscapes on Sunday"}},
	}
	ruleTiers := map[string]entry.PrivacyTier{
		"lr-work":   entry.PrivacyWorkOrGeneral,
		"lr-health": entry.PrivacyOwnerHealth,
	}
	ruleLookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if tier, ok := ruleTiers[id]; ok {
			return tier, entry.SourceNormal
		}
		return entry.PrivacyUnset, entry.SourceMissing
	}

	opts := BuildOptions{
		Now:  time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC),
		Lang: "en",
		LedgerItems: []entry.ResidentLedgerItem{
			{ID: "lr-work", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "always verify before replying", EvidenceCount: 3},
			{ID: "lr-health", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "track personal recovery cadence", EvidenceCount: 3},
			{ID: "lr-dangling", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "dangling ledger ref rule", EvidenceCount: 3},
		},
		RuleLookup: ruleLookup,
	}
	baseline := Build(stStore.S, opts)

	idx, err := stStore.EnsurePrivacyIndex(nil)
	if err != nil {
		t.Fatalf("EnsurePrivacyIndex: %v", err)
	}
	stamped := Build(stStore.S, opts)

	// PR 1 must not alter any outbound portrait output (BioOverview, BioSentences, BasisHash, counts).
	if stamped.BioOverview != baseline.BioOverview || stamped.BasisHash != baseline.BasisHash ||
		stamped.ConfirmedCount != baseline.ConfirmedCount || stamped.SensitiveCount != baseline.SensitiveCount {
		t.Fatalf("portrait output changed after stamping PrivacyTier: baseline=%+v stamped=%+v", baseline, stamped)
	}

	// Missing test #4: Build end-to-end propagates LedgerRef tiers (work, health, and missing->fail-closed life).
	seen := map[string]entry.PrivacyTier{}
	for _, sec := range stamped.Sections {
		for _, cl := range sec.Claims {
			if cl.LedgerRef != "" {
				seen[cl.LedgerRef] = cl.PrivacyTier
			}
		}
	}
	if seen["lr-work"] != entry.PrivacyWorkOrGeneral {
		t.Errorf("Build claim lr-work PrivacyTier = %q, want %q", seen["lr-work"], entry.PrivacyWorkOrGeneral)
	}
	if seen["lr-health"] != entry.PrivacyOwnerHealth {
		t.Errorf("Build claim lr-health PrivacyTier = %q, want %q", seen["lr-health"], entry.PrivacyOwnerHealth)
	}
	if seen["lr-dangling"] != entry.PrivacyOwnerLife {
		t.Errorf("Build claim lr-dangling (missing LedgerRef) PrivacyTier = %q, want %q", seen["lr-dangling"], entry.PrivacyOwnerLife)
	}

	// JSON serialization omits PrivacyTier, and RefreshWithFingerprint reuse path re-computes tiers on reload.
	dir := t.TempDir()
	raw, _, _, err := SaveBytes(dir, stamped)
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("portrait.json must omit PrivacyTier: %s", string(raw))
	}
	refreshed, _, saved, err := RefreshWithFingerprint(context.Background(), stStore.S, dir, RefreshOptions{
		Now:         func() time.Time { return opts.Now },
		Lang:        opts.Lang,
		LedgerItems: opts.LedgerItems,
		SkipModel:   true,
		RuleLookup:  ruleLookup,
	})
	if err != nil || saved {
		t.Fatalf("RefreshWithFingerprint reuse = (saved=%v, err=%v), want (false, nil)", saved, err)
	}
	for _, sec := range refreshed.Sections {
		for _, cl := range sec.Claims {
			if cl.LedgerRef == "lr-health" && cl.PrivacyTier != entry.PrivacyOwnerHealth {
				t.Errorf("reused portrait claim lr-health PrivacyTier = %q, want %q", cl.PrivacyTier, entry.PrivacyOwnerHealth)
			}
			if !cl.PrivacyTier.Valid() {
				t.Errorf("reused portrait claim %s has empty PrivacyTier", cl.ID)
			}
		}
	}

	// L5 + MF-4 guardrail concrete private text + CloneWithPrivacyTiers immutability.
	cHobby := PortraitClaim{ID: "cl-hobby", Dimension: entry.PortraitDimNonWorkInterests, EvidenceIDs: []string{"cl-hobby", "e-work"}}
	if got, _ := ComputeClaimPrivacyTier(cHobby, idx.Lookup, ruleLookup, 1, nil); got != entry.PrivacyOwnerLife {
		t.Fatalf("L5 non_work_interests claim = %q, want %q", got, entry.PrivacyOwnerLife)
	}
	cGuardrailConcrete := PortraitClaim{
		ID: "cl-ge", Dimension: entry.PortraitDimGuardrails, GuardrailExempt: true,
		EvidenceIDs: []string{"e-work"}, Text: "remind me about blood pressure medication prescription",
	}
	if got, _ := ComputeClaimPrivacyTier(cGuardrailConcrete, idx.Lookup, ruleLookup, 0, nil); got != entry.PrivacyOwnerHealth {
		t.Fatalf("MF-4 guardrail-exempt claim with concrete private text (v0) = %q, want %q", got, entry.PrivacyOwnerHealth)
	}

	// CloneWithPrivacyTiers must not mutate original Portrait pointer; returns same pointer when unchanged.
	unchanged, changed := CloneWithPrivacyTiers(stamped, idx.Lookup, ruleLookup, 1, nil)
	if changed || unchanged != stamped {
		t.Fatalf("no-op CloneWithPrivacyTiers must return (samePtr, false)")
	}
	ruleTiers["lr-work"] = entry.PrivacyOwnerLife
	updated, changed := CloneWithPrivacyTiers(stamped, idx.Lookup, ruleLookup, 1, nil)
	if !changed || updated == stamped {
		t.Fatalf("changed CloneWithPrivacyTiers must return a new Portrait pointer")
	}
	for _, sec := range stamped.Sections {
		for _, cl := range sec.Claims {
			if cl.LedgerRef == "lr-work" && cl.PrivacyTier != entry.PrivacyWorkOrGeneral {
				t.Fatalf("CloneWithPrivacyTiers mutated old Portrait snapshot in place!")
			}
		}
	}
	if b, err := json.Marshal(updated); err != nil || strings.Contains(string(b), "PrivacyTier") {
		t.Fatalf("json.Marshal(updated) err=%v or leaked PrivacyTier", err)
	}
}
