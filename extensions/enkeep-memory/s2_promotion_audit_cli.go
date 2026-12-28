package main

import (
	"encoding/json"
	"flag"
	"os"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func s2PromotionAuditCmd(args []string) error {
	fs := flag.NewFlagSet("s2-promotion-audit", flag.ContinueOnError)
	dir := fs.String("state", "", "state directory")
	asOf := fs.String("as-of", "2026-12-26", "as-of day")
	promote := fs.Bool("promote", false, "run capped active promotion")
	hydrate := fs.Bool("hydrate", false, "run deterministic hydrateAlreadyMappedEntries first")
	maxTotal := fs.Int("max-total", ledger.AutoPromoteMaxTotalPerPass, "per-pass total cap")
	maxHard := fs.Int("max-hard", ledger.AutoPromoteMaxHardPerPass, "per-pass hard cap")
	if err := fs.Parse(args); err != nil {
		return err
	}
	stStore, err := store.OpenWithOptions(*dir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		return err
	}
	defer stStore.Close()
	stStore.NoEvents = true
	if err := stStore.EnsureColdFor(); err != nil {
		return err
	}
	ls, err := ledger.LoadState(*dir)
	if err != nil {
		return err
	}
	out := map[string]any{}
	if *hydrate {
		out["hydrated_rules"] = ledger.S2HydrateAlreadyMapped(stStore.S, ls)
	}
	if *promote {
		before := map[string]string{}
		for id, r := range ls.Rules {
			before[id] = string(r.Status)
		}
		pol := ledger.DefaultPolicy()
		pol.StandingAutoPromoteMode = ledger.StandingAutoPromoteActive
		manifest, promoted, deferred := ls.EvaluateAutoPromotionsBounded(stStore.S, *asOf, pol, *maxTotal, *maxHard)
		var changes []map[string]string
		for id, r := range ls.Rules {
			if before[id] != string(r.Status) {
				changes = append(changes, map[string]string{"rule_id": id, "before": before[id], "after": string(r.Status)})
			}
		}
		sort.Slice(changes, func(i, j int) bool { return changes[i]["rule_id"] < changes[j]["rule_id"] })
		out["promoted"], out["deferred"], out["status_changes"] = promoted, deferred, changes
		out["standing_candidates"] = len(manifest.StandingCandidates)
	} else {
		var diags []ledger.S2RuleDiag
		for _, r := range ls.Rules {
			if r != nil {
				diags = append(diags, ledger.S2DiagnoseRule(ls, stStore.S, r, *asOf))
			}
		}
		sort.Slice(diags, func(i, j int) bool { return diags[i].RuleID < diags[j].RuleID })
		out["rules"] = diags
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
