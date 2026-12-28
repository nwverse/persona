package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Request returns a copy so automatic layer selection never excludes unlayered
// records in the full pool. Explicit queries use only the requested layers.
func (s Scene) Request(auto bool) wire.MemoryEntriesParams {
	p := s.params
	p.Projects = slices.Clone(p.Projects)
	p.Layers = slices.Clone(p.Layers)
	if auto {
		p.Layers = []string{"domain_principle", "stance"}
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
		seen[e.record.ID] = true
	}
	for _, e := range pool {
		if !seen[e.record.ID] {
			scene = append(scene, e)
		}
	}
	return scene
}

func (e Entry) subjects() []string {
	if e.record.Topic == "" || slices.Contains(e.record.Subjects, e.record.Topic) {
		return e.record.Subjects
	}
	return append(slices.Clone(e.record.Subjects), e.record.Topic)
}

// ProjectHits uses normalized source text for deduplication and the validated
// subjects for the existing project matcher.
func ProjectHits(entries []Entry, slug, name string, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	return memrecall.SelectProjectEntries(entries, slug, name, dedup, func(e Entry) (string, string, []string, int) {
		return ExtensionEntryIDPrefix + e.record.ID, norm(e.record.Text), e.record.Subjects, e.record.Rank
	})
}

// matches uses the same visibility-filtered pool for topic and entity hits.
// Text overlap can recover untagged entries from providers predating scenes.
func (s Scene) matches(entries []Entry, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	q := strings.ToLower(s.params.Query)
	candidates := make([]memrecall.EntityEntry, 0, len(entries))
	var out []Entry
	seen := map[string]bool{}
	for i, e := range entries {
		if e.sceneMatched && q != "" && s.InSpace() && (e.record.Layer == "stance" || e.record.Layer == "domain_principle") {
			out = append(out, e)
			seen[e.record.ID] = true
			continue
		}
		candidates = append(candidates, memrecall.NewEntityEntry(ExtensionEntryIDPrefix+e.record.ID, e.record.Text, e.subjects(), e.record.Rank, i))
	}
	byRank := func(a, b Entry) int { return b.record.Rank - a.record.Rank }
	slices.SortStableFunc(out, byRank)
	for _, m := range memrecall.MatchEntityEntries(q, candidates, dedup, norm) {
		e := entries[m.Entry().Order()]
		seen[e.record.ID] = true
		out = append(out, e)
	}
	if s.params.Space == "" {
		return out
	}
	terms := sceneTerms(s.params.Query)
	var extra []Entry
	for _, e := range entries {
		if seen[e.record.ID] || dedup.Has(ExtensionEntryIDPrefix+e.record.ID, norm(e.record.Text)) {
			continue
		}
		if bodyMatch(terms, e) {
			extra = append(extra, e)
		}
	}
	slices.SortStableFunc(extra, byRank)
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
	for _, e := range s.matches(entries, dedup, norm) {
		id := ExtensionEntryIDPrefix + e.record.ID
		if !dedup.Has(id, norm(e.record.Text)) && add(e.Guarded(lang)+tail(e)) {
			dedup.Add(id, norm(e.record.Text))
			delivered = append(delivered, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
		}
	}
	if limit > 0 && s.params.Space == "" {
		for _, style := range styles() {
			add(style)
		}
	}
	return prompts.RenderEntityMemory(d), delivered
}

// TurnEntityQuery returns the owner-authored text used for entity, topic and style
// matching. Leading Feishu/channel bot context and supervision system envelopes are
// removed so tool names and supervision instructions cannot trigger entity rules.
// Automated or non-owner turns return an empty query and take no entity memory.
func TurnEntityQuery(query string) string {
	query = strings.TrimSpace(query)
	if query == "" || prompts.DeliveredSource(query) != nil {
		return ""
	}
	userAuthored := prompts.UserAuthoredContext(query)
	if !userAuthored && nonOwnerTurnText(query) {
		return ""
	}
	if blocks, end := compat.FindLeadingContextBlocks(query); len(blocks) > 0 {
		query = strings.TrimSpace(query[end:])
		if query == "" {
			return ""
		}
		if !userAuthored && nonOwnerTurnText(query) {
			return ""
		}
	}
	if !userAuthored && hasUnclosedLeadingContext(query) {
		return ""
	}
	return strings.TrimSpace(query)
}

func nonOwnerTurnText(query string) bool {
	if prompts.ParseInjected(query) != nil {
		return true
	}
	if isSupervisionSystemText(query) {
		return true
	}
	return isAutomatedDeliveryText(query) || prompts.IsSideConversation(query)
}

// isAutomatedDeliveryText covers the hub's older notice envelopes that predate
// structured message provenance. It reads only fixed system prefixes, never the
// owner's words.
func isAutomatedDeliveryText(query string) bool {
	head := strings.TrimSpace(query)
	switch {
	case strings.HasPrefix(head, "<persona-untrusted-inbox-event>"),
		strings.HasPrefix(head, "[Persona wait_until — automated hub notification"),
		strings.HasPrefix(head, "[Persona PR Event — automated hub notification"),
		strings.HasPrefix(head, "[Node recovery]"):
		return true
	default:
		return false
	}
}

func isSupervisionSystemText(query string) bool {
	head := strings.TrimSpace(query)
	if head == "" {
		return false
	}
	if prompts.IsWorkerSupervise(head) {
		return true
	}
	switch {
	case strings.HasPrefix(head, "<!-- persona-supervision-policy:"):
		return true
	case strings.HasPrefix(head, "<persona-supervision"):
		return true
	case strings.HasPrefix(head, "This is Persona's progress run, not the owner's message."):
		return true
	case strings.HasPrefix(head, "（这是 Persona 发的，不是用户发的。）"): // i18n-ignore: exact hub-rendered supervision notice
		return true
	case (strings.HasPrefix(head, "Card (") || strings.HasPrefix(head, "Non-owner card (")) &&
		strings.Contains(head, ") routed to you for a decision."):
		return true
	default:
		return false
	}
}

func hasUnclosedLeadingContext(s string) bool {
	trimmed := strings.TrimSpace(s)
	for _, name := range compat.ContextNames() {
		prefix := "<" + name
		if !strings.HasPrefix(trimmed, prefix) || len(trimmed) == len(prefix) {
			continue
		}
		next := trimmed[len(prefix)]
		if next == '>' || next == ' ' || next == '\t' || next == '\n' || next == '\r' {
			return true
		}
	}
	return false
}

// BatchOf validates and orders one source. A missing classification is
// trusted only when every page promises to supply it.
func BatchOf(pages []wire.MemoryEntriesResult) (entries []Entry, tagged bool, standingBytes int, drops map[string]int) {
	tagged = len(pages) > 0
	seen := map[string]bool{}
	for _, p := range pages {
		tagged = tagged && p.Tagged
		standingBytes = max(standingBytes, p.StandingBytes)
		for _, w := range p.Entries {
			e, ok, entryDrops := FromWire(w)
			drops = MergeDrops(drops, entryDrops)
			if !ok || seen[e.record.ID] {
				continue
			}
			seen[e.record.ID] = true
			entries = append(entries, e)
		}
	}
	memrecall.OrderForAssembly(entries, func(e Entry) bool { return e.record.Standing }, func(e Entry) int { return e.record.Rank })
	return entries, tagged, standingBytes, drops
}

// RecallCandidates uses the source text for relevance, and the guarded text
// for delivery. Attribution warnings must not turn into search hits.
func RecallCandidates(pool []Entry, visible []proto.AssistantEntry) []memrecall.RecallEntry {
	byID := make(map[string]Entry, len(pool))
	for _, orig := range pool {
		byID[ExtensionEntryIDPrefix+orig.record.ID] = orig
	}
	candidates := make([]memrecall.RecallEntry, 0, len(visible))
	for idx, e := range visible {
		orig := byID[string(e.ID)]
		candidates = append(candidates, memrecall.NewRecallEntry(
			string(e.ID), orig.record.ID, e.Text, orig.record.Facet, orig.subjects(), orig.record.Categories, e.MemoryExtension, orig.record.Rank, idx,
		).WithMatchText(orig.record.Text).WithOrigin(orig.record.OriginSpace).WithSceneMatch(orig.sceneMatched))
	}
	return candidates
}
