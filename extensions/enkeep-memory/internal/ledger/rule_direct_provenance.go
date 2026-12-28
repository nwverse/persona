package ledger

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// directRuleProvenance is computed only from per-message verified owner evidence. It deliberately does not read
// HydratedWeeks/HydratedSceneTypes, EntryObservedProvenance, or member-summary aggregates.
type directRuleProvenance struct {
	quotes    int
	weeks     []string
	scenes    []string
	quoteIDs            []string
	latestDay           string
	leaves              int
	latestCorrectionDay string
}

func directRuleProvenanceWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) directRuleProvenance {
	var out directRuleProvenance
	if r == nil || st == nil {
		return out
	}
	weeks, scenes := map[string]bool{}, map[string]bool{}
	visited := map[string]bool{}
	seenQuotes := map[string]bool{}
	scan := func(item *entry.Entry) {
		if item == nil || visited[item.ID] {
			return
		}
		visited[item.ID] = true
		contributed := false
		for _, ev := range st.EntryEvidence(item) {
			hint := st.QuoteHint(ev.Ref)
			if !entry.IsVerifiedOwnerEvidenceResolved(ev, hint, "", true) {
				continue
			}
			contributed = true
			if strings.EqualFold(item.Type, "correction") && !strings.EqualFold(strings.TrimSpace(ev.Era), entry.EraHistory) {
				if d := dayPrefix(ev.Day); d > out.latestCorrectionDay {
					out.latestCorrectionDay = d
				}
			}
			qh := entry.QuoteNormHash(norm.Q(st.QuoteOf(ev)))
			key := quoteDedupKey(ev.Day, ev.Ref, qh)
			if key == "" || !seenQuotes[key] {
				if key != "" {
					seenQuotes[key] = true
				}
				out.quotes++
				qid := item.ID
				if ev.QuoteRef != "" {
					qid = ev.QuoteRef
				}
				if len(out.quoteIDs) < MaxPromotionQuoteIDs && !slices.Contains(out.quoteIDs, qid) {
					out.quoteIDs = append(out.quoteIDs, qid)
				}
			}
			if w := entry.ISOWeekOfDay(ev.Day); w != "" {
				weeks[w] = true
			}
			if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" {
				scenes[sc] = true
			}
			if d := dayPrefix(ev.Day); d > out.latestDay {
				out.latestDay = d
			}
		}
		if contributed {
			out.leaves++
		}
	}
	for _, root := range batch.backingEntries(r, st) {
		if root == nil || (root.Grain == entry.Class && !root.Live()) {
			continue
		}
		for _, item := range expandEntryForHydration(st, root) {
			scan(item)
		}
		// Class roots have no own evidence; their direct members hold the quotes. Abstract expansion above already
		// covers members, but the same lookup is harmless for both shapes and keeps cold leaves verifiable.
		if root.Grain == entry.Class && len(root.Members) > 0 {
			for _, mid := range root.Members {
				m := st.Entries[mid]
				if m == nil && st.ColdStore() != nil {
					m, _, _ = st.ColdStore().LookupEntry(mid)
				}
				if m != nil && m.Live() && m.Grain != entry.Abstract {
					scan(m)
				}
			}
		}
	}
	for w := range weeks {
		out.weeks = append(out.weeks, w)
	}
	for sc := range scenes {
		out.scenes = append(out.scenes, sc)
	}
	sort.Strings(out.weeks)
	sort.Strings(out.scenes)
	return out
}

func directRuleProvenanceFor(r *LedgerRule, st *store.State, batch *exportBatchCtx) directRuleProvenance {
	if batch == nil || batch.idxOnly || batch.st != st {
		return directRuleProvenanceWith(r, st, batch)
	}
	if p, ok := batch.directByRule[r]; ok {
		return p
	}
	p := directRuleProvenanceWith(r, st, batch)
	if batch.directByRule == nil {
		batch.directByRule = map[*LedgerRule]directRuleProvenance{}
	}
	batch.directByRule[r] = p
	return p
}

func decisionRuleProvenanceWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) RuleProvenance {
	p := collectRuleProvenanceWith(r, st, batch)
	if st == nil {
		return p
	}
	d := directRuleProvenanceFor(r, st, batch)
	p.UserWeeks, p.SceneTypes, p.QuoteIDs = d.weeks, d.scenes, d.quoteIDs
	p.NonS6UserQuotes = d.quotes
	return p
}
