package entrysources

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func formatLedgerUserDecision(e proto.AssistantEntry) string {
	text := oneLine(prompts.ContextBody(e.Text))
	quote := oneLine(prompts.ContextBody(e.Quote))
	switch {
	case text == "" && quote == "":
		return ""
	case quote == "":
		return text
	case text == "" || text == quote || strings.Contains(text, quote):
		if text != "" {
			return text
		}
		return quote
	default:
		return fmt.Sprintf("%s (quote: %q)", text, quote)
	}
}

func EntryTagValue(tags []string, prefix string) string {
	for _, tag := range tags {
		if v, ok := strings.CutPrefix(strings.TrimSpace(tag), prefix); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return ""
}

func ScopedUserDecisions(raw []proto.AssistantEntry, session, projectSlug string, main bool, now time.Time, lookupTodo func(string) (exists, closed, matches bool), isMain func(string) bool) []proto.AssistantEntry {
	var scoped []proto.AssistantEntry
	for _, e := range raw {
		if e.By != "user" || e.Status != "active" {
			continue
		}
		todoID := EntryTagValue(e.Tag, TodoTagPrefix)
		hasTodo, closed, matchesTodo := lookupTodo(todoID)
		if hasTodo && closed {
			continue
		}
		if !livesnapshot.RecentDecision(e, hasTodo, now) {
			continue
		}
		if main {
			scoped = append(scoped, e)
			continue
		}
		dirID := EntryTagValue(e.Tag, DirectionTagPrefix)
		matchesSession := e.Source.Session == session || slices.Contains(e.RelayedVia, session)
		matchesProject := projectSlug != "" && slices.Contains(e.Scope.Project, projectSlug)
		matchesDir := dirID != "" && dirID == session
		var inScope bool
		if len(e.Scope.Project) > 0 || todoID != "" || dirID != "" {
			inScope = matchesSession || matchesProject || matchesDir || matchesTodo
		} else {
			inScope = (e.Source.Card == "" || isMain(e.Source.Session)) || matchesSession
		}
		if inScope {
			scoped = append(scoped, e)
		}
	}
	return scoped
}

func DecisionSnapshot(visible []proto.AssistantEntry, maxBytes, maxCount int, normalizeMemoryLine func(string) string) []prompts.RecoveryEntry {
	left := maxBytes
	seen := map[string]bool{}
	var out []prompts.RecoveryEntry
	for i := len(visible) - 1; i >= 0; i-- {
		e := visible[i]
		line := formatLedgerUserDecision(e)
		if line == "" {
			continue
		}
		norm := normalizeMemoryLine(line)
		if seen[norm] {
			continue
		}
		if len(line) > left {
			continue
		}
		seen[norm] = true
		left -= len(line)
		src := fmt.Sprintf("entry/%s trust=%s", e.ID, e.Trust)
		if e.Source.Session != "" {
			src += " " + e.Source.Machine + "/" + e.Source.Session
		}
		if !e.At.IsZero() {
			src += " at=" + e.At.UTC().Format(time.RFC3339)
		}
		out = append(out, prompts.RecoveryEntry{Source: src, Text: line})
		if left == 0 || len(out) >= maxCount {
			break
		}
	}
	return out
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func ProjectRecoveryEntries(records []kb.LeaderKBMemoryEntry) []prompts.RecoveryEntry {
	out := make([]prompts.RecoveryEntry, 0, len(records))
	for _, record := range records {
		if text := oneLine(prompts.ContextBody(record.Text())); text != "" {
			out = append(out, prompts.RecoveryEntry{Source: record.Source(), Text: text})
		}
	}
	return out
}

func SupervisionTagsMatch(tags []string, task string, destinations ...string) bool {
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if id, ok := strings.CutPrefix(tag, TodoTagPrefix); ok && strings.TrimSpace(id) != task {
			return false
		}
		if id, ok := strings.CutPrefix(tag, DirectionTagPrefix); ok && !slices.Contains(destinations, strings.TrimSpace(id)) {
			return false
		}
	}
	return true
}

func SupervisionLedgerRows(rows []proto.AssistantEntry, task, to, origin, supervisor, direction string) []proto.AssistantEntry {
	return slices.DeleteFunc(rows, func(e proto.AssistantEntry) bool {
		return !SupervisionTagsMatch(e.Tag, task, to, supervisor, direction) ||
			e.Source.Card != "" && e.Source.Session != to && e.Source.Session != origin && EntryTagValue(e.Tag, TodoTagPrefix) != task
	})
}
