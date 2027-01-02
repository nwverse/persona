package convpins

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// DirectionContextIDs selects the direction IDs whose notes/context accompany a new Agent.
// When lead names an active bound direction, only that direction is returned (bound=true) so sibling directions in
// the same project never contaminate it. When no direction is bound, eachCandidate yields candidate directions and
// active noted directions filed under slugs are returned in stable sorted ID order (bound=false).
func DirectionContextIDs(lead string, leadActive bool, slugs []string, eachCandidate func(yield func(id, project string, ended, hasNotes bool))) (ids []string, bound bool) {
	if lead != "" && leadActive {
		return []string{lead}, true
	}
	if len(slugs) == 0 || eachCandidate == nil {
		return nil, false
	}
	eachCandidate(func(id, project string, ended, hasNotes bool) {
		if !ended && hasNotes && project != "" && slices.Contains(slugs, project) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	})
	slices.Sort(ids)
	return ids, false
}

// ResolveTodoDirection picks the effective bound direction for a todo handoff: an active supervision direction wins;
// otherwise an explicit non-empty direction_id that is currently active wins; otherwise fallback is returned.
func ResolveTodoDirection(fallback, supervisionDir string, hasSupervision bool, explicitDir string, active func(string) bool) string {
	if hasSupervision {
		return supervisionDir
	}
	if id := strings.TrimSpace(explicitDir); id != "" && active != nil && active(id) {
		return id
	}
	return fallback
}

// GroupExtensionBlocks indexes extension prompt-context blocks by the key extracted with keyOf.
func GroupExtensionBlocks(blocks []assistantwire.ExtensionContextBlock, keyOf func(assistantwire.ExtensionContextBlock) string, oneLine func(string) string) map[string][]prompts.ExtensionContext {
	out := map[string][]prompts.ExtensionContext{}
	for _, b := range blocks {
		if k := keyOf(b); k != "" {
			out[k] = append(out[k], prompts.ExtensionContext{Name: oneLine(b.Name), Text: b.Text})
		}
	}
	return out
}

// RenderLeaderDirectionSection renders a leader's declarative direction_context entries; empty when none.
func RenderLeaderDirectionSection(directionName string, entries []prompts.RecoveryEntry) string {
	if len(entries) == 0 {
		return ""
	}
	d := prompts.LeaderDirectionContext{Direction: directionName, Entries: make([]prompts.MemoryEntry, len(entries))}
	for i, e := range entries {
		d.Entries[i] = prompts.MemoryEntry{Text: e.Text}
	}
	return prompts.RenderLeaderDirectionContext(d)
}

// RenderLeaderProjectSection renders a leader's project memory or KB memory entries with fn; empty when none.
func RenderLeaderProjectSection(lang, projectName string, entries []prompts.RecoveryEntry, fn func(prompts.LeaderProjectMemory) string) string {
	if len(entries) == 0 {
		return ""
	}
	d := prompts.LeaderProjectMemory{Language: lang, Project: projectName, Entries: make([]prompts.MemoryEntry, len(entries))}
	for i, e := range entries {
		d.Entries[i] = prompts.MemoryEntry{Text: e.Text}
	}
	return fn(d)
}

// RenderLeaderDecisionsSection renders a leader's scoped user decision entries; empty when none.
func RenderLeaderDecisionsSection(lang string, entries []prompts.RecoveryEntry) string {
	if len(entries) == 0 {
		return ""
	}
	d := prompts.StandingMemory{Language: lang, Entries: make([]prompts.MemoryEntry, len(entries))}
	for i, e := range entries {
		d.Entries[i] = prompts.MemoryEntry{Text: e.Text}
	}
	return prompts.RenderLeaderDecisions(d)
}
