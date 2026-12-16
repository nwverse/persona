package memoryapp

import (
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func standingLine(e proto.AssistantEntry) string {
	return "[" + strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix) + "] " + textfmt.OneLine(prompts.ContextBody(e.Text))
}

// Standing charges the localized heading and stable row IDs before delivery
// accounting. Skipped rows remain available to dynamic recall.
func Standing(entries []proto.AssistantEntry, lang string, limit int) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang, Entries: []prompts.MemoryEntry{{Text: "x"}}}
	left := limit - len(prompts.RenderStandingMemory(d)) + len("x") + len("\n  - ")
	var kept []proto.AssistantEntry
	for i := len(entries) - 1; i >= 0; i-- {
		cost := len(standingLine(entries[i])) + len("\n  - ")
		if cost <= left {
			kept = append(kept, entries[i])
			left -= cost
		}
	}
	slices.Reverse(kept)
	d.Entries = nil
	for _, e := range kept {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: standingLine(e)})
	}
	return prompts.RenderStandingMemory(d), kept
}

// Pins remembers the selected text and order, never authorization. Each turn
// must still find an active entry from the same source under current policy.
type Pins struct {
	mu       sync.Mutex
	sessions map[[2]string][]pinned
	order    [][2]string
}
type pinned struct {
	id, source, text, domain string
	unverified               bool
}

func (p *Pins) Reset(machine, session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := [2]string{machine, session}
	delete(p.sessions, key)
	if i := slices.Index(p.order, key); i >= 0 {
		p.order = slices.Delete(p.order, i, i+1)
	}
}

// Select applies a previously pinned version to current records. Scope,
// attribution and expiry are deliberately taken from the current record.
func (p *Pins) Select(machine, session string, entries []Entry) []Entry {
	if session == "" {
		return entries
	}
	key := [2]string{machine, session}
	p.mu.Lock()
	version, ok := p.sessions[key]
	p.mu.Unlock()
	if !ok {
		return entries
	}
	wanted := make(map[string]int, len(version))
	for i, v := range version {
		wanted[v.id] = i
	}
	current := make([]Entry, len(version))
	for _, e := range entries {
		if i, ok := wanted[e.ID]; ok {
			current[i] = e
		}
	}
	var out []Entry
	for i, v := range version {
		if e := current[i]; e.ID != "" && e.Source == v.source && e.domain() == v.domain {
			if v.unverified {
				no := false
				e.SpeakerVerified = &no
			}
			e.Text, e.Standing = v.text, true
			out = append(out, e)
		}
	}
	return out
}

func (p *Pins) Remember(machine, session string, entries []Entry, selected []proto.AssistantEntry) {
	if session == "" || len(entries) == 0 {
		return
	}
	key := [2]string{machine, session}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.sessions[key]; ok {
		return
	}
	if p.sessions == nil {
		p.sessions = map[[2]string][]pinned{}
	}
	if len(p.order) >= 1024 {
		delete(p.sessions, p.order[0])
		p.order = p.order[1:]
	}
	p.order = append(p.order, key)
	chosen := map[string]bool{}
	for _, e := range selected {
		chosen[strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix)] = true
	}
	var v []pinned
	for _, e := range entries {
		if chosen[e.ID] {
			v = append(v, pinned{id: e.ID, source: e.Source, text: e.Text, domain: e.domain(), unverified: e.SpeakerVerified != nil && !*e.SpeakerVerified})
		}
	}
	p.sessions[key] = v
}
