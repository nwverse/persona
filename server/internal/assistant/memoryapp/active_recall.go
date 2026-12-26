package memoryapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ActiveRecallEntries converts accepted active memory.recall items into
// proto.AssistantEntry records carrying the extension ID prefix and owning
// extension name (when available) so decisions_query rendering and
// JournalMemory stay consistent with legacy extension recalls.
func ActiveRecallEntries(items []memrecall.ActiveRecallItem, extNames func() []string) []proto.AssistantEntry {
	if len(items) == 0 {
		return nil
	}
	ext := ""
	if extNames != nil {
		if names := extNames(); len(names) > 0 {
			ext = strings.TrimSpace(names[0])
		}
	}
	out := make([]proto.AssistantEntry, 0, len(items))
	for _, it := range items {
		id := it.ID()
		if id != "" && !strings.HasPrefix(id, ExtensionEntryIDPrefix) {
			id = ExtensionEntryIDPrefix + id
		}
		out = append(out, proto.AssistantEntry{
			ID:              proto.AssistantEntryID(id),
			Text:            it.Text(),
			MemoryExtension: ext,
		})
	}
	return out
}

// EntrySessions collects distinct non-empty source session IDs across entries,
// plus the subset whose entries carry no explicit categories yet.
func EntrySessions(entries []proto.AssistantEntry) (sessions, untagged []string) {
	seen, seenUntagged := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		sid := e.Source.Session
		if sid == "" {
			continue
		}
		if !seen[sid] {
			seen[sid] = true
			sessions = append(sessions, sid)
		}
		if len(e.Category) == 0 && !seenUntagged[sid] {
			seenUntagged[sid] = true
			untagged = append(untagged, sid)
		}
	}
	return sessions, untagged
}

// RenderInboxContext renders selected memory-extension entries into the single
// prompts.ExtensionContext block consumed by the Inbox helper.
func RenderInboxContext(entries []proto.AssistantEntry, names []string) []prompts.ExtensionContext {
	if len(entries) == 0 {
		return nil
	}
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, "- "+textfmt.OneLine(prompts.ContextBody(e.Text)))
	}
	return []prompts.ExtensionContext{{
		Name: textfmt.OneLine(strings.Join(names, ", ")),
		Text: strings.Join(lines, "\n"),
	}}
}
