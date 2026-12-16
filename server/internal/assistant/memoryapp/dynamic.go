package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Request returns a copy so automatic layer selection never excludes unlayered
// records in the full pool. Explicit queries use only the requested layers.
func (s Scene) Request(auto bool) wire.MemoryEntriesParams {
	p := s.MemoryEntriesParams
	if auto {
		p.Layers = []string{"stance", "domain_principle", "interaction_rule", "portrait", "fact"}
	}
	return p
}

// Combine prefers a provider's current scene records. Keep the rest of the
// pool available for entity matches, including overflow from standing.
func Combine(scene, pool []Entry) []Entry {
	if len(scene) == 0 {
		return pool
	}
	seen := make(map[string]bool, len(scene))
	for _, e := range scene {
		seen[e.ID] = true
	}
	for _, e := range pool {
		if !seen[e.ID] {
			scene = append(scene, e)
		}
	}
	return scene
}

func (e Entry) Subjects() []string {
	if e.Topic == "" || slices.Contains(e.Tags, e.Topic) {
		return e.Tags
	}
	return append(slices.Clone(e.Tags), e.Topic)
}

// Matches uses the same visibility-filtered pool for topic and entity hits.
// Text overlap can recover untagged entries from providers predating scenes.
func (s Scene) Matches(entries []Entry, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	q := strings.ToLower(s.Query)
	candidates := make([]memrecall.EntityEntry, 0, len(entries))
	for i, e := range entries {
		candidates = append(candidates, memrecall.NewEntityEntry(ExtensionEntryIDPrefix+e.ID, e.Text, e.Subjects(), e.Rank, i))
	}
	var out []Entry
	seen := map[string]bool{}
	for _, m := range memrecall.MatchEntityEntries(q, candidates, dedup, norm) {
		e := entries[m.Entry().Order()]
		seen[e.ID] = true
		out = append(out, e)
	}
	if s.Space == "" {
		return out
	}
	terms := memoryTerms(q)
	var extra []Entry
	for _, e := range entries {
		if seen[e.ID] || dedup.Has(ExtensionEntryIDPrefix+e.ID, norm(e.Text)) {
			continue
		}
		for t := range memoryTerms(e.Text + " " + e.Topic) {
			if terms[t] && !memrecall.EntityStopwords[t] {
				extra = append(extra, e)
				break
			}
		}
	}
	slices.SortStableFunc(extra, func(a, b Entry) int { return b.Rank - a.Rank })
	return append(out, extra...)
}

// Dynamic keeps a single per-turn budget across topic, entity and style lines.
func (s Scene) Dynamic(entries []Entry, lang string, limit int, dedup *memrecall.TurnDedup, norm func(string) string, tail func(Entry) string, styles func() []string) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang}
	seen := map[string]bool{}
	add := func(raw string) bool {
		line := textfmt.OneLine(prompts.ContextBody(raw))
		key := norm(line)
		if key == "" || seen[key] || len(line) > limit {
			return false
		}
		seen[key] = true
		limit -= len(line)
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: line})
		return true
	}
	var delivered []proto.AssistantEntry
	for _, e := range s.Matches(entries, dedup, norm) {
		id := ExtensionEntryIDPrefix + e.ID
		if add(e.Guarded(lang) + tail(e)) {
			dedup.Add(id, norm(e.Text))
			delivered = append(delivered, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.Source})
		}
	}
	if limit > 0 && s.Space == "" {
		for _, style := range styles() {
			add(style)
		}
	}
	return prompts.RenderEntityMemory(d), delivered
}

// Batch is one source's batch. Tagged promises origin_space/categories were written on every entry; otherwise a missing field means nothing is known (an older extension).
type Batch struct {
	Entries       []Entry
	Tagged        bool
	Names         []string // extension names for the Inbox background block
	StandingBytes int      // stated standing budget; 0 none
	// Drops aggregates ignored dimensions by "source/dimension/reason"; counts only, never ids or text.
	Drops map[string]int
}

// BatchOf also returns one source's ignored-dimension counters.
func BatchOf(pages []wire.MemoryEntriesResult) (Batch, map[string]int) {
	b := Batch{Tagged: len(pages) > 0}
	var drops map[string]int
	seen := map[string]bool{}
	for _, p := range pages {
		b.Tagged = b.Tagged && p.Tagged
		b.StandingBytes = max(b.StandingBytes, p.StandingBytes)
		for _, w := range p.Entries {
			e, ok, entryDrops := FromWire(w)
			drops = MergeDrops(drops, entryDrops)
			if !ok || seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			b.Entries = append(b.Entries, e)
		}
	}
	memrecall.OrderForAssembly(b.Entries, func(e Entry) bool { return e.Standing }, func(e Entry) int { return e.Rank })
	return b, drops
}

// RecallCandidates uses the source text for relevance, and the guarded text
// for delivery. Attribution warnings must not turn into search hits.
func RecallCandidates(pool []Entry, visible []proto.AssistantEntry) []memrecall.RecallEntry {
	byID := make(map[string]Entry, len(pool))
	for _, orig := range pool {
		byID[ExtensionEntryIDPrefix+orig.ID] = orig
	}
	candidates := make([]memrecall.RecallEntry, 0, len(visible))
	for idx, e := range visible {
		orig := byID[string(e.ID)]
		candidates = append(candidates, memrecall.NewRecallEntry(
			string(e.ID), orig.ID, e.Text, orig.Facet, orig.Subjects(), orig.Categories, e.MemoryExtension, orig.Rank, idx,
		).WithMatchText(orig.Text).WithOrigin(orig.OriginSpace))
	}
	return candidates
}
