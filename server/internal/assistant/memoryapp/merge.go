package memoryapp

import (
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
)

// SourceRead is a detached result from one shared memory provider.
type SourceRead struct {
	extension, namespace, name string
	pages                      []wire.MemoryEntriesResult
	drops                      map[string]int
	sceneMatched, failed       bool
}

func ReadSource(extension, contribution, dataset, name string, pages []wire.MemoryEntriesResult, drops map[string]int, matched, failed bool) SourceRead {
	namespace := ""
	if dataset != "" {
		namespace = extension + "/" + contribution + "/" + dataset + "/"
	}
	return SourceRead{extension, namespace, name, pages, drops, matched, failed}
}

// Merged retains source diagnostics while deduplicating provider-local identifiers.
type Merged struct {
	entries         []Entry
	tagged          bool
	names           []string
	standingBytes   int
	drops, semantic map[string]int
	failed          bool
}

func (m Merged) Entries() []Entry              { return m.entries }
func (m Merged) Tagged() bool                  { return m.tagged }
func (m Merged) Names() []string               { return m.names }
func (m Merged) Budget() int                   { return m.standingBytes }
func (m Merged) Drops() map[string]int         { return m.drops }
func (m Merged) SemanticDrops() map[string]int { return m.semantic }
func (m Merged) Failed() bool                  { return m.failed }

// CachedPool restores the entries and diagnostics retained by the host's cache.
func CachedPool(entries []Entry, tagged bool, names []string, budget int, drops map[string]int) Merged {
	return Merged{entries: entries, tagged: tagged, names: names, standingBytes: budget, drops: drops}
}

// MergeSources preserves the first occurrence of each validated id and keeps failed sources out of the pool.
func MergeSources(reads []SourceRead) Merged {
	if slices.ContainsFunc(reads, func(r SourceRead) bool { return r.namespace != "" }) {
		// Assembly spends from the end. Configured providers arrive highest priority first.
		reads = slices.Clone(reads)
		slices.Reverse(reads)
	}
	out := Merged{tagged: true}
	var semantic map[string]int
	failed := false
	seen := map[string]bool{}
	for _, r := range reads {
		if r.failed {
			failed = true
			continue
		}
		entries, tagged, budget, drops := BatchOf(r.pages)
		out.drops = MergeDrops(out.drops, PrefixDrops(r.extension, r.drops))
		sourceDrops := PrefixDrops(r.extension, drops)
		semantic = MergeDrops(semantic, sourceDrops)
		out.drops = MergeDrops(out.drops, sourceDrops)
		out.standingBytes = max(out.standingBytes, budget)
		added := false
		for _, e := range entries {
			if r.namespace != "" {
				e.id = r.namespace + e.record.ID
			}
			if seen[e.ID()] {
				continue
			}
			seen[e.ID()] = true
			out.entries = append(out.entries, e.AtSource(r.extension, tagged, r.sceneMatched))
			added = true
		}
		if added && r.name != "" {
			out.names = append(out.names, r.name)
		}
	}
	out.failed, out.semantic = failed, semantic
	return out
}

// MergeScene uses the completed scene reads and, for legacy readers, their
// cached pool. An explicitly configured scene is authoritative even on failure.
// The second result reports whether usable scene pages arrived.
func (pool Merged) MergeScene(reads []SourceRead, configured bool) (Merged, bool) {
	if configured {
		pool = Merged{}
	}
	if !slices.ContainsFunc(reads, func(r SourceRead) bool { return !r.failed && len(r.pages) > 0 }) {
		return pool, false
	}
	out := MergeSources(reads)
	// A cold cache has no trust decision yet.
	if pool.entries == nil && pool.names == nil && pool.drops == nil && pool.standingBytes == 0 {
		return out, true
	}
	out.tagged = out.tagged && pool.tagged
	out.entries = Combine(out.entries, pool.entries)
	out.standingBytes = max(out.standingBytes, pool.standingBytes)
	out.drops = MergeDrops(out.drops, pool.drops)
	for _, name := range pool.names {
		if !slices.Contains(out.names, name) {
			out.names = append(out.names, name)
		}
	}
	return out, true
}
