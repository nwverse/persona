package ledger

import (
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// directRuleProvenance is computed only from per-message verified owner evidence. It deliberately does not read
// HydratedWeeks/HydratedSceneTypes, EntryObservedProvenance, or member-summary aggregates.
type directRuleProvenance struct {
	quotes     int
	weeks      []string
	scenes     []string
	quoteIDs   []string
	latestDay  string
}

func directRuleProvenanceWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) directRuleProvenance {
	var out directRuleProvenance
	if r == nil || st == nil {
		return out
	}
	weeks, scenes := map[string]bool{}, map[string]bool{}
	visited := map[string]bool{}
	scan := func(item *entry.Entry) {
		if item == nil || visited[item.ID] {
			return
		}
		visited[item.ID] = true
		for _, ev := range st.EntryEvidence(item) {
			hint := st.QuoteHint(ev.Ref)
			if !entry.IsVerifiedOwnerEvidenceResolved(ev, hint, "", true) {
				continue
			}
			out.quotes++
			if w := entry.ISOWeekOfDay(ev.Day); w != "" {
				weeks[w] = true
			}
			if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" {
				scenes[sc] = true
			}
			if d := dayPrefix(ev.Day); d > out.latestDay {
				out.latestDay = d
			}
			qid := item.ID
			if ev.QuoteRef != "" {
				qid = ev.QuoteRef
			}
			if len(out.quoteIDs) < MaxPromotionQuoteIDs && !slices.Contains(out.quoteIDs, qid) {
				out.quoteIDs = append(out.quoteIDs, qid)
			}
		}
	}
	for _, root := range batch.backingEntries(r, st) {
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
