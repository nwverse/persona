package kbtools

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const semanticSearchTimeout = 1500 * time.Millisecond
const semanticSearchMaxBytes = 3072

type memoryPersonalKey struct{}

func WithMemoryPersonal(ctx context.Context, allowed bool) context.Context {
	return context.WithValue(ctx, memoryPersonalKey{}, allowed)
}

func memoryPersonal(ctx context.Context) bool {
	allowed, ok := ctx.Value(memoryPersonalKey{}).(bool)
	return !ok || allowed
}

type memorySearchReader interface {
	PrimaryMemoryConfigured() bool
	PrimaryMemorySceneReads(ctx context.Context, bounds extmgr.MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []extmgr.MemorySourceRead
}

func (c *Component) searchRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool, limit int) []assistantwire.KBSemanticMatch {
	if c.host.OutwardReader(ctx) || !memoryPersonal(ctx) {
		return nil
	}
	caller := kbrel.CallerFromContext(ctx)
	if caller != nil && (!caller.Known || caller.Guest) {
		return nil
	}
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() || limit <= 0 {
		return nil
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	space := ""
	if caller != nil {
		space = caller.Space
	}
	// The private read requires an explicit personal-memory grant and a known caller.
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	includeAssistantOnly := personal && caller != nil && (space == "" || space == "main")
	readCtx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
	defer cancel()
	reads := reader.PrimaryMemorySceneReads(readCtx, extmgr.DefaultMemoryReadBounds(), wire.MemoryEntriesParams{Query: query, Space: space}, includeAssistantOnly)
	if readCtx.Err() != nil {
		return nil
	}
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, read := range reads {
		sources = append(sources, memoryapp.ReadSource(read.Extension, read.Contribution, read.Dataset, read.Name, read.Pages, read.Drops, read.SceneMatched, read.Err != nil))
	}
	merged := memoryapp.MergeSearchSources(sources)
	remaining := semanticSearchMaxBytes - 1 // brackets, with one separator charged per match below
	seen := make(map[string]bool)
	var chatSources map[kbwire.SourceID]string
	var out []assistantwire.KBSemanticMatch
	for _, entry := range merged.Entries() {
		picked := entry.Assistant("")
		ref := entry.SourceRef()
		if picked.OriginSpace != space || len(picked.Category) != 0 || !searchSourceMatches(ref, kind, space, messages) {
			continue
		}
		if isHexDigest(ref) {
			if chatSources == nil {
				chatSources = searchChatSources(readCtx, e)
			}
			if !searchChatSourceNotSensitive(e, chatSources[kbwire.SourceID(ref)], ref) {
				continue
			}
		} else if !searchSourceNotSensitive(e, ref) {
			continue
		}
		match := assistantwire.KBSemanticMatch{Engine: picked.MemoryExtension, ID: picked.ID, Text: picked.Text}
		key := normalizeSearchText(match.Text)
		if seen[key] {
			continue
		}
		encoded, err := json.Marshal(match)
		if err != nil || len(encoded)+1 > remaining {
			continue
		}
		remaining -= len(encoded) + 1
		seen[key] = true
		out = append(out, match)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func searchSourceMatches(ref, kind, space string, messages bool) bool {
	if sourceKind, _, ok := kb.SummarySourceEntity(ref); ok {
		return space == "" && (kind == "" || kind == sourceKind)
	}
	if isHexDigest(ref) {
		return space == "" && messages && (kind == "" || kind == kb.KindChat)
	}
	if kb.SearchPathMatches(ref, kind, messages) {
		return true
	}
	// Hindsight cites durable documents instead of the KB archive path. Keep opaque refs bounded and
	// conservative because they cannot prove a requested kind or message scope on their own.
	return hindsightSourceMatches(ref, kind, messages)
}

func hindsightSourceMatches(ref, kind string, messages bool) bool {
	switch {
	case strings.HasPrefix(ref, "doc-"):
		return kind == "" && messages && isHexDigest(ref[len("doc-"):])
	case strings.HasPrefix(ref, "legacy-md:"):
		return kind == "" && messages && safeOpaqueSegment(ref[len("legacy-md:"):])
	case strings.HasPrefix(ref, "remember-"):
		return (kind == "" || kind == kb.KindDoc) && safeOpaqueSegment(ref[len("remember-"):])
	}
	sourceKind, _, ok := backfillSourceEntity(ref)
	return ok && (kind == "" || sourceKind == kind) && (messages || sourceKind != kb.KindChat)
}

func searchChatSources(ctx context.Context, e *kb.Engine) map[kbwire.SourceID]string {
	bySource := make(map[kbwire.SourceID]string)
	if e == nil || e.Store == nil {
		return bySource
	}
	chats, err := e.Store.ChatsContext(ctx)
	if err != nil {
		return bySource
	}
	for _, chat := range chats {
		if chat.Source != "" && chat.SourceID != "" {
			bySource[kb.ChatRetainSourceID(chat)] = chat.ID
		}
	}
	return bySource
}

func searchChatSourceNotSensitive(e *kb.Engine, id, ref string) bool {
	if id == "" {
		return false
	}
	chat, found, err := e.Store.ChatStrict(id)
	return err == nil && found && string(kb.ChatRetainSourceID(chat)) == ref && len(chat.SensitiveCategories) == 0
}

func backfillSourceEntity(ref string) (kind, id string, ok bool) {
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] != "kb-backfill" || !assistantwire.KBEntityKind(parts[1]).Valid() || !safeOpaqueSegment(parts[2]) {
		return "", "", false
	}
	id, _, _ = strings.Cut(parts[2], ":") // The optional suffix identifies a backfill chunk.
	return parts[1], id, id != ""
}

func safeOpaqueSegment(value string) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed != "" && trimmed == value && !strings.ContainsAny(trimmed, `/\`) && !strings.Contains(trimmed, "..")
}

func isHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func normalizeSearchText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

func searchSourceNotSensitive(e *kb.Engine, ref string) bool {
	if e == nil {
		return false
	}
	if kind, id, ok := kb.SummarySourceEntity(ref); ok {
		sensitive, category, exists := e.EntitySensitivity(kind, id)
		return exists && !kb.DocSensitive(sensitive, category)
	}
	if kind, id, ok := backfillSourceEntity(ref); ok {
		sensitive, category, _ := e.EntitySensitivity(kind, id)
		return !kb.DocSensitive(sensitive, category)
	}
	if docID, ok := strings.CutPrefix(ref, "remember-"); ok && safeOpaqueSegment(docID) {
		sensitive, category, _ := e.EntitySensitivity(kb.KindDoc, docID)
		if kb.DocSensitive(sensitive, category) {
			return false
		}
	}
	sensitive, category, _ := e.EntitySensitivityFromRel(ref)
	return !kb.DocSensitive(sensitive, category)
}
