package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Temporary read-only S2/#47052 analysis command. It never saves state.
func s2ConflictAuditCmd(args []string) error {
	fs := flag.NewFlagSet("s2-conflict-audit", flag.ContinueOnError)
	dir := fs.String("state", "", "state directory")
	asOf := fs.String("as-of", "2026-12-26", "as-of day")
	settle := fs.Bool("settle", false, "run deterministic settle_v2 in memory")
	promote := fs.Bool("promote", false, "recompute violations and run active auto-promotion")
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
	authorityBefore := map[string]string{}
	for id, e := range stStore.S.Entries {
		if e == nil {
			continue
		}
		for i, ev := range stStore.S.EntryEvidence(e) {
			authorityBefore[fmt.Sprintf("%s#%d", id, i)] = string(ev.Authority)
		}
	}
	statusBefore := map[string]string{}
	before := map[string][]string{}
	for id, r := range ls.Rules {
		statusBefore[id] = string(r.Status)
		if ids := r.AllSupersededRuleIDs(); len(ids) > 0 {
			before[id] = ids
		}
	}
	out := map[string]any{"as_of": *asOf}

	if *settle {
		c := &curate.Curator{St: stStore, Cfg: curate.Defaults(), Loc: time.UTC}
		c.Cfg.SettleV2 = curate.SettleV2On
		c.Cfg.ClaimsRead = "off"
		rep, serr := c.RunSettleV2(*asOf, nil)
		if serr != nil {
			return serr
		}
		if rep != nil {
			out["settle_totals"] = rep.Totals
		}
	}
	if *promote {
		ledger.RecomputeRecentViolations(ls, *asOf)
		pol := ledger.DefaultPolicy()
		pol.StandingAutoPromoteMode = ledger.StandingAutoPromoteActive
		_, promoted, hard := ls.EvaluateAutoPromotionsBounded(stStore.S, *asOf, pol, 100000, 100000)
		out["promoted"], out["hard_promoted"] = promoted, hard
	}

	props := ls.ResolveConflicts(stStore.S, *asOf)
	after := map[string][]string{}
	for id, r := range ls.Rules {
		if ids := r.AllSupersededRuleIDs(); len(ids) > 0 {
			after[id] = ids
		}
	}
	type change struct {
		RuleID string   `json:"rule_id"`
		Status string   `json:"status"`
		Before []string `json:"before,omitempty"`
		After  []string `json:"after,omitempty"`
	}
	var changes []change
	for id, ids := range after {
		if fmt.Sprint(ids) == fmt.Sprint(before[id]) {
			continue
		}
		changes = append(changes, change{RuleID: id, Status: string(ls.Rules[id].Status), Before: before[id], After: ids})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].RuleID < changes[j].RuleID })

	var statusChanges []map[string]string
	for id, r := range ls.Rules {
		if statusBefore[id] != string(r.Status) {
			statusChanges = append(statusChanges, map[string]string{"rule_id": id, "before": statusBefore[id], "after": string(r.Status)})
		}
	}
	sort.Slice(statusChanges, func(i, j int) bool { return statusChanges[i]["rule_id"] < statusChanges[j]["rule_id"] })

	authorityChanges := 0
	for id, e := range stStore.S.Entries {
		if e == nil {
			continue
		}
		for i, ev := range stStore.S.EntryEvidence(e) {
			if authorityBefore[fmt.Sprintf("%s#%d", id, i)] != string(ev.Authority) {
				authorityChanges++
			}
		}
	}
	var proposals []map[string]any
	for _, p := range props {
		proposals = append(proposals, map[string]any{"kind": p.Kind, "rule_id": p.RuleID, "other_ids": p.OtherIDs})
	}
	sort.Slice(proposals, func(i, j int) bool {
		return fmt.Sprint(proposals[i]["rule_id"]) < fmt.Sprint(proposals[j]["rule_id"])
	})
	out["changed_rules"] = changes
	out["status_changes"] = statusChanges
	out["authority_changes"] = authorityChanges
	out["proposals"] = proposals
	out["at"] = time.Now().UTC().Format(time.RFC3339)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
