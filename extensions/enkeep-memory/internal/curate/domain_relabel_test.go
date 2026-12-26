package curate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type stubRelabelModel struct {
	calls     int
	decisions map[string]struct {
		Domain   string
		Category string
		Reason   string
	}
}

func (m *stubRelabelModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	m.calls++
	var in struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		return model.Response{}, err
	}
	type res struct {
		ID       string `json:"id"`
		Domain   string `json:"domain"`
		Category string `json:"category,omitempty"`
		Reason   string `json:"reason,omitempty"`
	}
	var out struct {
		Results []res `json:"results"`
	}
	for _, it := range in.Items {
		if d, ok := m.decisions[it.ID]; ok {
			out.Results = append(out.Results, res{ID: it.ID, Domain: d.Domain, Category: d.Category, Reason: d.Reason})
		} else {
			out.Results = append(out.Results, res{ID: it.ID, Domain: entry.Work, Reason: "work_confirmed"})
		}
	}
	b, err := json.Marshal(out)
	return model.Response{Text: string(b)}, err
}

func TestRelabelDomains_DryRunApplyIdempotentRollback(t *testing.T) {
	st := &store.State{
		DomainRelabelVersion: 0,
		Entries: map[string]*entry.Entry{
			"e-work-clean": {
				ID: "e-work-clean", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				Text: "Deployment pipeline runs Go unit tests before tagging releases.",
			},
			// Stage 1 structural rules: existing category, health origin space, persona interests type.
			"e-rule-cat": {
				ID: "e-rule-cat", Facet: entry.Persona, Status: entry.Stable, Domain: entry.Work,
				Categories: []entry.Category{{Name: entry.CatLegalID, By: entry.ByModel}},
				Text:       "Synthetic visa filing checklist for personal renewal.",
			},
			"e-rule-health-space": {
				ID: "e-rule-health-space", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				OriginSpace: "apple-health",
				Text:        "Synthetic overnight metric note in health space.",
			},
			"e-rule-interest": {
				ID: "e-rule-interest", Facet: entry.Persona, Type: "interests", Status: entry.Stable, Domain: entry.Work,
				Text: "Prefers brewing single-origin pour-over coffee on Sunday mornings.",
			},
			// Stage 2 batched model review: untagged content-only entries (no structural category/space).
			"e-model-life": {
				ID: "e-model-life", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				Text: "Considering a residential townhouse near the waterfront park.",
			},
			"e-model-health": {
				ID: "e-model-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				Text: "Wearable tracks nightly resting heart rate and blood pressure trends.",
			},
			"e-retired-skip": {
				ID: "e-retired-skip", Facet: entry.World, Status: entry.Retired, Domain: entry.Work,
				OriginSpace: "apple-health",
				Text:        "Retired health note should not be touched.",
			},
		},
	}

	stub := &stubRelabelModel{
		decisions: map[string]struct {
			Domain   string
			Category string
			Reason   string
		}{
			"e-model-life":   {Domain: entry.Life, Reason: "personal_housing"},
			"e-model-health": {Domain: entry.Health, Category: entry.CatHealth, Reason: "wearable_metrics"},
		},
	}
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "mapping.json")
	cachePath := filepath.Join(dir, "cache.json")
	fixedNow := func() time.Time { return time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC) }

	// 1. Dry-run previews changes without mutating state.
	dryRep, _, err := RelabelDomains(context.Background(), st, DomainRelabelOptions{
		DryRun: true, BatchSize: 2, MarkComplete: true, Model: stub, Now: fixedNow,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dryRep.Applied || st.DomainRelabelVersion != 0 {
		t.Fatalf("dry-run mutated state: rep=%+v ver=%d", dryRep, st.DomainRelabelVersion)
	}
	if st.Entries["e-rule-cat"].Domain != entry.Work || st.Entries["e-model-life"].Domain != entry.Work {
		t.Fatal("dry-run unexpectedly modified entry domains")
	}
	if dryRep.RuleChanges != 3 || dryRep.ModelCandidates != 3 || dryRep.ModelChanges != 2 || dryRep.TotalChanges != 5 {
		t.Fatalf("unexpected dry-run counts: %+v", dryRep)
	}

	// 2. Apply writes 0600 reversible mapping file first, then mutates state and stamps version=1.
	applyRep, mapping, err := RelabelDomains(context.Background(), st, DomainRelabelOptions{
		DryRun: false, BatchSize: 2, MarkComplete: true, MappingPath: mapPath, CachePath: cachePath, Model: stub, Now: fixedNow,
	})
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if !applyRep.Applied || st.DomainRelabelVersion != CurrentDomainRelabelVersion {
		t.Fatalf("apply did not stamp state: rep=%+v ver=%d", applyRep, st.DomainRelabelVersion)
	}
	fi, err := os.Stat(mapPath)
	if err != nil {
		t.Fatalf("mapping file missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mapping file mode=%o, want 0600", fi.Mode().Perm())
	}
	if st.Entries["e-work-clean"].Domain != entry.Work ||
		st.Entries["e-rule-cat"].Domain != entry.Life ||
		st.Entries["e-rule-interest"].Domain != entry.Life ||
		st.Entries["e-model-life"].Domain != entry.Life ||
		st.Entries["e-rule-health-space"].Domain != entry.Health ||
		st.Entries["e-model-health"].Domain != entry.Health ||
		st.Entries["e-retired-skip"].Domain != entry.Work {
		t.Fatalf("unexpected post-apply domains")
	}
	if !slices.Contains(st.Entries["e-rule-health-space"].Cats(), entry.CatHealth) ||
		!slices.Contains(st.Entries["e-model-health"].Cats(), entry.CatHealth) {
		t.Fatal("health relabeled entries must carry health category")
	}

	// 3. Re-running apply is idempotent (0 changes, 0 new model calls due to cache).
	callsBefore := stub.calls
	repeatRep, _, err := RelabelDomains(context.Background(), st, DomainRelabelOptions{
		DryRun: false, BatchSize: 2, MarkComplete: true, CachePath: cachePath, Model: stub, Now: fixedNow,
	})
	if err != nil {
		t.Fatalf("repeat apply failed: %v", err)
	}
	if repeatRep.TotalChanges != 0 || repeatRep.Applied || stub.calls != callsBefore {
		t.Fatalf("repeat apply not idempotent: rep=%+v callsDelta=%d", repeatRep, stub.calls-callsBefore)
	}

	// 4. One-step rollback from the persisted mapping file restores exact prior domains, categories, and version=0.
	loaded, err := ReadDomainRelabelMapping(mapPath)
	if err != nil {
		t.Fatalf("read mapping: %v", err)
	}
	if len(loaded.Changes) != len(mapping.Changes) {
		t.Fatalf("loaded mapping changes=%d want %d", len(loaded.Changes), len(mapping.Changes))
	}
	restored, changed, err := RollbackDomainRelabel(st, loaded)
	if err != nil || !changed || restored != 5 {
		t.Fatalf("rollback failed: restored=%d changed=%v err=%v", restored, changed, err)
	}
	if st.DomainRelabelVersion != 0 {
		t.Fatalf("rollback did not restore DomainRelabelVersion=0, got %d", st.DomainRelabelVersion)
	}
	for id, e := range st.Entries {
		if e.Domain != entry.Work {
			t.Fatalf("entry %s domain=%q after rollback, want work", id, e.Domain)
		}
	}
	if slices.Contains(st.Entries["e-rule-health-space"].Cats(), entry.CatHealth) ||
		slices.Contains(st.Entries["e-model-health"].Cats(), entry.CatHealth) {
		t.Fatal("rollback did not restore prior categories")
	}
}
