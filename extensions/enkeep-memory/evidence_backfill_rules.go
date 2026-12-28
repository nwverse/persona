package main

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type ruleComparisonRow struct {
	Status        string
	ConfirmedBy   string
	Privacy       entry.PrivacyTier
	PrivacyReason string
	Hard          bool
	ConfirmedHard bool
}

func collectRuleComparison(st *store.State, ls *ledger.State, lookup entry.PrivacyLookup) map[string]ruleComparisonRow {
	out := make(map[string]ruleComparisonRow, len(ls.Rules))
	for id, r := range ls.Rules {
		if r == nil {
			continue
		}
		tier, reason := ledger.ComputeRulePrivacyTier(r, lookup, st.DomainRelabelVersion, map[string]string{})
		out[id] = ruleComparisonRow{
			Status: string(r.Status), ConfirmedBy: r.ConfirmedBy, Privacy: tier, PrivacyReason: reason,
			Hard: r.Status == entry.LedgerStatusHard, ConfirmedHard: ledger.IsConfirmedHardRule(r),
		}
	}
	return out
}

func writeRuleComparison(path string, before, after map[string]ruleComparisonRow) error {
	ids := make([]string, 0, len(before)+len(after))
	seen := map[string]bool{}
	for id := range before {
		ids = append(ids, id)
		seen[id] = true
	}
	for id := range after {
		if !seen[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	fmt.Fprintln(w, strings.Join([]string{
		"rule_id", "changed",
		"before_status", "after_status",
		"before_hard", "after_hard",
		"before_confirmed_hard", "after_confirmed_hard",
		"before_privacy", "after_privacy",
		"before_privacy_reason", "after_privacy_reason",
		"before_confirmed_by", "after_confirmed_by",
	}, "\t"))
	for _, id := range ids {
		b, a := before[id], after[id]
		changed := b.Status != a.Status || b.Hard != a.Hard || b.ConfirmedHard != a.ConfirmedHard || b.Privacy != a.Privacy
		fmt.Fprintf(w, "%s\t%t\t%s\t%s\t%t\t%t\t%t\t%t\t%s\t%s\t%s\t%s\t%s\t%s\n",
			id, changed,
			b.Status, a.Status,
			b.Hard, a.Hard,
			b.ConfirmedHard, a.ConfirmedHard,
			b.Privacy, a.Privacy,
			b.PrivacyReason, a.PrivacyReason,
			b.ConfirmedBy, a.ConfirmedBy,
		)
	}
	return w.Flush()
}
