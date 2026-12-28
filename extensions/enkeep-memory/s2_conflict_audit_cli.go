package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Temporary read-only S2/#47052 analysis command. It never saves state.
func s2ConflictAuditCmd(args []string) error {
	fs := flag.NewFlagSet("s2-conflict-audit", flag.ContinueOnError)
	dir := fs.String("state", "", "state directory")
	asOf := fs.String("as-of", "2026-12-26", "as-of day")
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
	before := map[string][]string{}
	for id, r := range ls.Rules {
		if ids := r.AllSupersededRuleIDs(); len(ids) > 0 {
			before[id] = ids
		}
	}
	props := ls.ResolveConflicts(stStore.S, *asOf)
	after := map[string][]string{}
	for id, r := range ls.Rules {
		if ids := r.AllSupersededRuleIDs(); len(ids) > 0 {
			after[id] = ids
		}
	}
	type change struct {
		RuleID  string   `json:"rule_id"`
		Status  string   `json:"status"`
		Before  []string `json:"before,omitempty"`
		After   []string `json:"after,omitempty"`
	}
	var changes []change
	for id, ids := range after {
		if fmt.Sprint(ids) == fmt.Sprint(before[id]) {
			continue
		}
		changes = append(changes, change{RuleID: id, Status: string(ls.Rules[id].Status), Before: before[id], After: ids})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].RuleID < changes[j].RuleID })
	var proposals []map[string]any
	for _, p := range props {
		proposals = append(proposals, map[string]any{"kind": p.Kind, "rule_id": p.RuleID, "other_ids": p.OtherIDs})
	}
	sort.Slice(proposals, func(i, j int) bool {
		return fmt.Sprint(proposals[i]["rule_id"]) < fmt.Sprint(proposals[j]["rule_id"])
	})
	out := map[string]any{"as_of": *asOf, "changed_rules": changes, "proposals": proposals, "at": time.Now().UTC().Format(time.RFC3339)}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
