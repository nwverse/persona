package main

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestRelabelCLI_EndToEndAndQuarantineRemoval tests the CLI dry-run, apply (with 0600 mapping),
// post-relabel scene isolation without exit quarantine, and one-step rollback on synthetic state.
func TestRelabelCLI_EndToEndAndQuarantineRemoval(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct owner line"}}
	days := []string{"2026-12-18", "2026-12-20"}
	st.S.Entries = map[string]*entry.Entry{
		"e-mislabeled-life": {
			ID: "e-mislabeled-life", Facet: entry.Persona, Type: "interests", Status: entry.Stable, Domain: entry.Work,
			Text:  "Synthetic weekend bonsai pruning interest markerqrelab.",
			Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
		},
		"e-mislabeled-health": {
			ID: "e-mislabeled-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
			OriginSpace: "apple-health",
			Text:        "Synthetic overnight recovery metric reading markerqhealth.",
			Count:       3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
		},
	}
	if _, err := st.SaveHotStateOnly(); err != nil {
		t.Fatalf("save seed state: %v", err)
	}

	mapPath := filepath.Join(dir, "relabel-map.json")
	var buf bytes.Buffer

	// Dry-run must leave state untouched.
	if err := runDomainRelabelCommand([]string{"-state", dir, "-dry-run", "-json"}, &buf, nil); err != nil {
		t.Fatalf("dry-run cli: %v", err)
	}
	ro, err := store.LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("load ro: %v", err)
	}
	if ro.Entries["e-mislabeled-life"].Domain != entry.Work || ro.DomainRelabelVersion != 0 {
		t.Fatal("dry-run CLI modified state on disk")
	}

	// Apply with -mark-complete writes mapping and relabels entries.
	buf.Reset()
	if err := runDomainRelabelCommand([]string{"-state", dir, "-apply", "-mark-complete", "-map-out", mapPath, "-json"}, &buf, nil); err != nil {
		t.Fatalf("apply cli: %v", err)
	}
	after, err := store.LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("load after apply: %v", err)
	}
	if after.Entries["e-mislabeled-life"].Domain != entry.Life || after.Entries["e-mislabeled-health"].Domain != entry.Health || after.DomainRelabelVersion != 1 {
		t.Fatalf("unexpected post-apply state: life=%s health=%s ver=%d",
			after.Entries["e-mislabeled-life"].Domain, after.Entries["e-mislabeled-health"].Domain, after.DomainRelabelVersion)
	}

	// With quarantine empty, work_space leaks 0 items while owner_main recalls both on demand.
	in := RecallProjectionInputs{State: after}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	idx := BuildRecallIndexFromInputs(in, opts)
	for _, q := range []string{"markerqrelab", "markerqhealth"} {
		if r := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Query: q}, idx, nil, time.Now()); len(r.Items) != 0 {
			t.Fatalf("work_space leaked relabeled item for %s without quarantine: %+v", q, r.Items)
		}
		if r := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneOwnerMain, Query: q}, idx, nil, time.Now()); len(r.Items) == 0 {
			t.Fatalf("owner_main failed to recall relabeled item for %s", q)
		}
	}

	// Rollback restores exact pre-relabel domains and version=0.
	buf.Reset()
	if err := runDomainRelabelCommand([]string{"-state", dir, "-rollback", mapPath, "-json"}, &buf, nil); err != nil {
		t.Fatalf("rollback cli: %v", err)
	}
	rolled, err := store.LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("load after rollback: %v", err)
	}
	if rolled.Entries["e-mislabeled-life"].Domain != entry.Work || rolled.Entries["e-mislabeled-health"].Domain != entry.Work || rolled.DomainRelabelVersion != 0 {
		t.Fatalf("rollback failed to restore state: life=%s health=%s ver=%d",
			rolled.Entries["e-mislabeled-life"].Domain, rolled.Entries["e-mislabeled-health"].Domain, rolled.DomainRelabelVersion)
	}
}
