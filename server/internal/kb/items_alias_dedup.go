package kb

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Hollow alias duplicates: an early chat-link stub can keep the ID that a canonical item later lists as an alias.
// Canonical ingestion used to update only the record found by the incoming ID, leaving that stub beside the full
// item. The stub has no body, so bodyless completion kept fetching it. The helpers here merge only such hollow
// records (and records carrying the same canonical key) into one canonical survivor. A record with a body or a
// different non-empty canonical key is never removed.

const itemAliasReconcileInterval = 6 * time.Hour

const itemAliasLookupTTL = 5 * time.Minute

// itemAliasIndex maps every name of a stored canonical item to its ID. An empty target means that name is
// ambiguous (several canonical records); callers then do not suppress a legacy write. The index is only an
// optimization for link-stub ingestion; the final Item read verifies the mapping.
type itemAliasIndex struct {
	mu     sync.Mutex
	loaded map[string]time.Time
	names  map[string]map[string]string
}

func (s *Store) invalidateItemAliases(kind string) {
	if s == nil {
		return
	}
	s.itemAliases.mu.Lock()
	delete(s.itemAliases.loaded, kind)
	s.itemAliases.mu.Unlock()
}

func (s *Store) canonicalAliasTargets(kind string) map[string]string {
	s.itemAliases.mu.Lock()
	defer s.itemAliases.mu.Unlock()
	if at := s.itemAliases.loaded[kind]; !at.IsZero() && time.Since(at) < itemAliasLookupTTL {
		return s.itemAliases.names[kind]
	}
	idx := map[string]string{}
	for _, it := range s.Items(kind) {
		if it.CanonicalKey == "" {
			continue
		}
		for name := range itemNameSet(it) {
			if previous, exists := idx[name]; exists && previous != it.ID {
				idx[name] = "" // ambiguous: never choose one document on this name alone
			} else if !exists {
				idx[name] = it.ID
			}
		}
	}
	if s.itemAliases.loaded == nil {
		s.itemAliases.loaded = map[string]time.Time{}
	}
	if s.itemAliases.names == nil {
		s.itemAliases.names = map[string]map[string]string{}
	}
	s.itemAliases.loaded[kind] = time.Now()
	s.itemAliases.names[kind] = idx
	return idx
}

// canonicalItemByName resolves an old alias/link ID to one canonical item. A stale mapping is rebuilt once.
func (s *Store) canonicalItemByName(kind, id string) (*Item, bool) {
	name := SafeID(id)
	if s == nil || name == "" {
		return nil, false
	}
	for attempt := 0; attempt < 2; attempt++ {
		target := s.canonicalAliasTargets(kind)[name]
		if target == "" {
			return nil, false
		}
		it, ok := s.Item(kind, target)
		if ok && it.CanonicalKey != "" && itemNameSet(it)[name] {
			return it, true
		}
		s.invalidateItemAliases(kind)
	}
	return nil, false
}

// itemHasBody reports substantive stored text, not a fetch marker. A body hash, byte count or pending state can
// survive a failed or incomplete fetch while Content is empty; such a record is still a hollow shell and can be
// merged. The metadata-cache form knows whether its streamed Content had a non-whitespace decoded string.
func itemHasBody(it *Item) bool {
	if it == nil {
		return false
	}
	if it.contentOmitted {
		return it.contentNonBlank
	}
	return strings.TrimSpace(it.Content) != ""
}

func itemIsHollow(it *Item) bool { return !itemHasBody(it) }

func itemNameSet(it *Item) map[string]bool {
	out := map[string]bool{}
	for _, name := range itemLookupNames(it) {
		if name = SafeID(name); name != "" {
			out[name] = true
		}
	}
	return out
}

func itemNamesIntersect(a, b *Item) bool {
	names := itemNameSet(a)
	for name := range itemNameSet(b) {
		if names[name] {
			return true
		}
	}
	return false
}

// canonicalPairCompatible is the identity gate. Two different canonical keys are independent documents even when
// a stale alias or link token makes them look related. With one canonical key and one legacy record, a shared ID,
// alias, link token or key token is required; a shared key alone suffices when both carry it.
func canonicalPairCompatible(a, b *Item) bool {
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	if a.CanonicalKey != "" && b.CanonicalKey != "" {
		return a.CanonicalKey == b.CanonicalKey
	}
	if a.CanonicalKey == "" && b.CanonicalKey == "" {
		return false
	}
	return itemNamesIntersect(a, b)
}

func preferCanonicalSurvivor(a, b *Item) bool {
	if itemHasBody(a) != itemHasBody(b) {
		return itemHasBody(a)
	}
	if a.Revision != b.Revision {
		return a.Revision > b.Revision
	}
	if a.BodyBytes != b.BodyBytes {
		return a.BodyBytes > b.BodyBytes
	}
	return a.ID < b.ID
}

func differentNonEmpty(a, b string) bool { return a != "" && b != "" && a != b }

// mergeHollowMetadata unions everything a stub can carry into the survivor. It returns safe=false without mutating
// dst when the two records hold different user-authored single-value fields that cannot both fit. Callers then
// leave both files alone.
func (e *Engine) mergeHollowMetadata(dst, src *Item) (changed, safe bool) {
	if dst == nil || src == nil {
		return false, false
	}
	if dst.CanonicalKey != "" && src.CanonicalKey != "" && dst.CanonicalKey != src.CanonicalKey {
		return false, false
	}
	if itemHasBody(src) {
		return false, false
	}
	if differentNonEmpty(dst.Note, src.Note) && !strings.HasPrefix(src.Note, "unreadable:") {
		return false, false
	}
	if differentNonEmpty(dst.Pinned, src.Pinned) || differentNonEmpty(dst.Summary, src.Summary) {
		return false, false
	}
	if dst.Writer != nil && src.Writer != nil && (dst.Writer.By != src.Writer.By || dst.Writer.Sum != src.Writer.Sum) {
		return false, false
	}

	before := cloneItemMetadata(*dst)
	if dst.Title == "" {
		dst.Title = src.Title
	}
	if dst.URL == "" {
		dst.URL = src.URL
	}
	if dst.Where == "" {
		dst.Where = src.Where
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.At.IsZero() {
		dst.At = src.At
	}
	if dst.Seen.IsZero() {
		dst.Seen = src.Seen
	}
	if dst.ModifiedAt.IsZero() {
		dst.ModifiedAt = src.ModifiedAt
	}
	if dst.Note == "" {
		dst.Note = src.Note
	}
	if dst.Summary == "" {
		dst.Summary = src.Summary
	}
	if dst.Writer == nil && src.Writer != nil {
		w := *src.Writer
		dst.Writer = &w
	}
	if dst.CanonicalKey == "" {
		dst.CanonicalKey = src.CanonicalKey
	}
	if dst.Category == "" && src.Category != "" {
		if sensitive, category := SensitivityOfItem(dst); !sensitive || category != "" {
			dst.Category = src.Category
		}
	}
	if !itemHasBody(dst) && dst.BodyState == "" && src.BodyState != "" && kbwire.ValidBodyState(src.BodyState) {
		dst.BodyState = src.BodyState
	}
	if dst.Importance == "" || importanceRank(src.Importance) < importanceRank(dst.Importance) {
		if src.Importance != "" {
			dst.Importance = src.Importance
		}
	}
	dst.Relevance = max(dst.Relevance, src.Relevance)
	if src.Pinned != "" {
		dst.Pinned = src.Pinned
	}
	dst.Locked = dst.Locked || src.Locked

	dst.Projects = addUnique(dst.Projects, src.Projects...)
	dst.Tags = addUnique(dst.Tags, src.Tags...)
	dst.LockedFields = addUnique(dst.LockedFields, src.LockedFields...)
	dst.Aliases = mergeAliases(dst.ID, dst.Aliases, append(slices.Clone(src.Aliases), src.ID))
	dst.Signals = kbwire.CanonicalSignals(append(slices.Clone(dst.Signals), src.Signals...))
	dst.Sources = larksyncwire.MergeSources(dst.Sources, e.hollowItemSources(src))
	if len(src.Provenance) > 0 {
		if dst.Provenance == nil {
			dst.Provenance = map[string]Provenance{}
		}
		for field, provenance := range src.Provenance {
			if _, exists := dst.Provenance[field]; !exists {
				dst.Provenance[field] = provenance
			}
		}
	}
	if len(src.Excluded) > 0 {
		if dst.Excluded == nil {
			dst.Excluded = map[string][]string{}
		}
		for list, ids := range src.Excluded {
			dst.Excluded[list] = addUnique(dst.Excluded[list], ids...)
		}
	}
	mergeItemSensitivity(dst, src)
	return !reflect.DeepEqual(before, *dst), true
}

func importanceRank(importance string) int {
	switch importance {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P2":
		return 2
	case "P3":
		return 3
	default:
		return 4
	}
}

func (e *Engine) hollowItemSources(it *Item) []kbwire.SourceRef {
	if len(it.Sources) > 0 {
		return it.Sources
	}
	owner := e.itemSource(it)
	if owner == "" {
		return nil
	}
	entry := sourceEntry
	if owner == gatewaySource {
		entry = larksyncwire.EntryGateway
	}
	return []kbwire.SourceRef{{Channel: owner, Entry: entry}}
}

// convergeHollowPair merges hollowID into canonicalID and removes the hollow file. extra carries an incoming
// connector value that has no file yet (the reverse arrival order). The metadata lock is held across the final
// reread, survivor write and stub removal, so a body or different key written concurrently prevents deletion.
// A nil result means the pair did not pass the safety gates and nothing was written.
func (e *Engine) convergeHollowPair(kind, canonicalID, hollowID string, extra ...*Item) (*Item, bool, error) {
	st := e.Store
	if st == nil || st.ReadOnly() {
		return nil, false, nil
	}
	type commit struct {
		next    *Item
		wrote   bool
		removed bool
	}
	res, err := func() (commit, error) {
		st.metaMu.Lock()
		defer st.metaMu.Unlock()

		canonical, ok := st.Item(kind, canonicalID)
		if !ok || canonical.CanonicalKey == "" {
			return commit{}, nil
		}
		var hollow *Item
		if hollowID != "" && hollowID != canonical.ID {
			hollow, ok = st.Item(canonical.Kind, hollowID)
			if !ok {
				hollow = nil // another writer removed it; only the incoming value remains to merge
			} else {
				if !canonicalPairCompatible(canonical, hollow) || itemHasBody(hollow) {
					return commit{}, nil
				}
			}
		}
		next := *canonical
		changed := false
		if hollow != nil {
			merged, safe := e.mergeHollowMetadata(&next, hollow)
			if !safe {
				return commit{}, nil
			}
			changed = merged
		}
		for _, incoming := range extra {
			if incoming == nil || incoming.ID == canonical.ID {
				continue
			}
			if !canonicalPairCompatible(canonical, incoming) && incoming.CanonicalKey == "" {
				// An incoming ID/alias is exactly how a legacy stub names the canonical item; its lookup already
				// established the relationship, so allow it when the caller found this survivor through that name.
				if !slices.Contains(incoming.Aliases, canonical.ID) && incoming.ID != hollowID {
					continue
				}
			}
			if incoming.CanonicalKey != "" && incoming.CanonicalKey != canonical.CanonicalKey {
				continue
			}
			if itemHasBody(incoming) {
				continue
			}
			merged, safe := e.mergeHollowMetadata(&next, incoming)
			if !safe {
				return commit{}, nil
			}
			changed = merged || changed
		}
		if hollow == nil && len(extra) == 0 {
			return commit{}, nil
		}

		path := st.entityPath(next.Kind, next.ID)
		current := map[string]json.RawMessage{}
		exists, err := readJSON(path, &current)
		if err != nil {
			return commit{}, err
		}
		if !exists {
			return commit{}, nil
		}
		incoming := protectedEntity(&next, &next.Tagging, current, false)
		before, _ := json.Marshal(current)
		after, _ := json.Marshal(incoming)
		wrote := !bytes.Equal(before, after)
		if wrote {
			if err := writeJSON(path, incoming); err != nil {
				return commit{}, err
			}
			st.itemMeta.drop(path)
			st.invalidateItemAliases(next.Kind)
		}
		restoreWrittenEntity(after, &next)
		removed := false
		if hollow != nil {
			pathHollow := st.entityPath(hollow.Kind, hollow.ID)
			if err := os.Remove(pathHollow); err != nil && !os.IsNotExist(err) {
				return commit{}, err
			}
			st.itemMeta.drop(pathHollow)
			removed = true
		}
		return commit{next: &next, wrote: wrote, removed: removed || hollow != nil}, nil
	}()
	if err != nil {
		return nil, false, err
	}
	if res.next == nil {
		return nil, false, nil
	}
	if res.wrote {
		st.notify(res.next.Kind, res.next.ID, "metadata")
		e.ensureProjectItemLinks(res.next)
	}
	if res.removed && hollowID != "" {
		st.notify(res.next.Kind, hollowID, "metadata")
		st.SearchIndexPurge()
		e.unindex(res.next.Kind, []string{hollowID})
		e.retargetMergedItemReferences(res.next.Kind, hollowID, res.next.ID)
	}
	return res.next, res.removed, nil
}

// convergeCanonicalNeighbors checks the IDs and aliases a just-written canonical item knows. These direct file
// lookups cover the usual duplicate without scanning the whole archive on every connector batch.
func (e *Engine) convergeCanonicalNeighbors(canonical *Item, extraNames []string) (*Item, int, error) {
	if canonical == nil || canonical.CanonicalKey == "" {
		return canonical, 0, nil
	}
	next := canonical
	removed := 0
	seen := map[string]bool{}
	names := append(slices.Clone(next.Aliases), extraNames...)
	for _, name := range names {
		id := SafeID(name)
		if id == "" || id == next.ID || seen[id] {
			continue
		}
		seen[id] = true
		hollow, ok := e.Store.Item(next.Kind, id)
		if !ok || itemHasBody(hollow) || !canonicalPairCompatible(next, hollow) {
			continue
		}
		merged, didRemove, err := e.convergeHollowPair(next.Kind, next.ID, hollow.ID)
		if err != nil {
			return next, removed, err
		}
		if merged != nil {
			next = merged
		}
		if didRemove {
			removed++
		}
	}
	return next, removed, nil
}

// ReconcileItemAliases scans the three item kinds once and merges every safely hollow alias duplicate it finds.
// It is the offline/stock path: Prune calls it at most once every few hours, and operators/tests can call it
// directly after restoring an archive. List reads never invoke it.
func (e *Engine) ReconcileItemAliases() (int, error) {
	st := e.Store
	if st == nil || st.ReadOnly() {
		return 0, ErrReadOnly
	}
	removed := 0
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		items := st.Items(kind)
		byKey := map[string][]*Item{}
		byName := map[string][]*Item{}
		for _, it := range items {
			if it.CanonicalKey == "" {
				continue
			}
			byKey[it.CanonicalKey] = append(byKey[it.CanonicalKey], it)
			for name := range itemNameSet(it) {
				byName[name] = append(byName[name], it)
			}
		}
		for _, hollow := range items {
			if !itemIsHollow(hollow) {
				continue
			}
			var matches []*Item
			if hollow.CanonicalKey != "" {
				matches = byKey[hollow.CanonicalKey]
			} else {
				seen := map[string]bool{}
				for name := range itemNameSet(hollow) {
					for _, canonical := range byName[name] {
						if !seen[canonical.ID] {
							seen[canonical.ID] = true
							matches = append(matches, canonical)
						}
					}
				}
			}
			var candidates []*Item
			keys := map[string]bool{}
			for _, canonical := range matches {
				if canonical.ID == hollow.ID || canonical.CanonicalKey == "" ||
					!canonicalPairCompatible(canonical, hollow) {
					continue
				}
				candidates = append(candidates, canonical)
				keys[canonical.CanonicalKey] = true
			}
			if len(candidates) == 0 || len(keys) != 1 {
				continue // no match, or an ambiguous alias pointing at different canonical entities
			}
			slices.SortStableFunc(candidates, func(a, b *Item) int {
				if preferCanonicalSurvivor(a, b) {
					return -1
				}
				if preferCanonicalSurvivor(b, a) {
					return 1
				}
				return 0
			})
			_, didRemove, err := e.convergeHollowPair(hollow.Kind, candidates[0].ID, hollow.ID)
			if err != nil {
				return removed, err
			}
			if didRemove {
				removed++
			}
		}
	}
	return removed, nil
}

func (e *Engine) reconcileHollowItemsDue(now time.Time) int {
	if e.Store == nil || e.Store.ReadOnly() {
		return 0
	}
	e.itemAliasScanMu.Lock()
	if now.Before(e.itemAliasScanNext) {
		e.itemAliasScanMu.Unlock()
		return 0
	}
	e.itemAliasScanNext = now.Add(itemAliasReconcileInterval)
	e.itemAliasScanMu.Unlock()

	removed, err := e.ReconcileItemAliases()
	if err != nil {
		e.logf("canonical alias reconciliation: %v", err)
		e.itemAliasScanMu.Lock()
		e.itemAliasScanNext = time.Time{}
		e.itemAliasScanMu.Unlock()
		return 0
	}
	return removed
}

// ensureProjectItemLinks restores the kind/id link on every project the survivor is linked to. Explicit user
// exclusions stay off the list.
func (e *Engine) ensureProjectItemLinks(it *Item) {
	if it == nil || len(it.Projects) == 0 {
		return
	}
	key := it.Kind + "/" + SafeID(it.ID)
	for _, slug := range it.Projects {
		if taggingExcludes(&it.Tagging, "projects", slug) {
			continue
		}
		p, ok := e.Store.Project(slug)
		if !ok || slices.Contains(p.Items, key) || taggingExcludes(&p.Tagging, "items", key) {
			continue
		}
		p.Items = addUnique(p.Items, key)
		_ = e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false)
	}
}

// retargetMergedItemReferences replaces the removed stub's kind/id project links with the survivor. A user
// exclusion recorded under the stub moves to the survivor key so the merge cannot silently re-add that link.
func (e *Engine) retargetMergedItemReferences(kind, removedID, survivorID string) {
	fromKey := kind + "/" + SafeID(removedID)
	toKey := kind + "/" + SafeID(survivorID)
	for _, p := range e.Store.Projects() {
		changed := false
		if slices.Contains(p.Items, fromKey) {
			p.Items = slices.DeleteFunc(slices.Clone(p.Items), func(key string) bool { return key == fromKey })
			if !taggingExcludes(&p.Tagging, "items", fromKey) && !taggingExcludes(&p.Tagging, "items", toKey) {
				p.Items = addUnique(p.Items, toKey)
			}
			changed = true
		}
		if ids := p.Excluded["items"]; slices.Contains(ids, fromKey) {
			ids = removeStrings(ids, []string{fromKey})
			ids = addUnique(ids, toKey)
			if len(ids) == 0 {
				delete(p.Excluded, "items")
			} else {
				p.Excluded["items"] = ids
			}
			changed = true
		}
		if changed {
			_ = e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false)
		}
	}
}
