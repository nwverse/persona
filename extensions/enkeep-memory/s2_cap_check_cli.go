package main

import (
	"encoding/json"
	"flag"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func s2CapCheckCmd(args []string) error {
	fs := flag.NewFlagSet("s2-cap-check", flag.ContinueOnError)
	dir := fs.String("state", "", "state directory")
	asOf := fs.String("as-of", "2026-12-26", "as-of day")
	maxTotal := fs.Int("max-total", 5, "total promotion cap")
	if err := fs.Parse(args); err != nil {
		return err
	}
	stStore, err := store.OpenWithOptions(*dir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		return err
	}
	defer stStore.Close()
	stStore.NoEvents = true
	ls, err := ledger.LoadState(*dir)
	if err != nil {
		return err
	}
	before := map[string]string{}
	for id, r := range ls.Rules {
		before[id] = string(r.Status)
	}
	coldLookups := 0
	stStore.S.ColdLookupHook = func(string) { coldLookups++ }
	evidenceBefore := stStore.S.EvidenceDiskReads()
	pol := ledger.DefaultPolicy()
	pol.StandingAutoPromoteMode = ledger.StandingAutoPromoteActive
	start := time.Now()
	_, promoted, deferred := ls.EvaluateAutoPromotionsBounded(stStore.S, *asOf, pol, *maxTotal, ledger.AutoPromoteMaxHardPerPass)
	elapsed := time.Since(start)
	var changed []string
	for id, r := range ls.Rules {
		if before[id] != string(r.Status) {
			changed = append(changed, id)
		}
	}
	sort.Strings(changed)
	out := map[string]any{
		"promoted": promoted, "deferred": deferred, "changed": changed,
		"elapsed_ms": elapsed.Milliseconds(), "cold_lookups": coldLookups,
		"evidence_disk_reads": stStore.S.EvidenceDiskReads() - evidenceBefore,
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
