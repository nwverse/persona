package assistant

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

const memorySearchSceneTimeout = 350 * time.Millisecond

// searchMemoryRecall runs the selected primary engine through the same scene,
// applicability and sensitivity filters used by decisions_query. The caller
// keeps lexical KB hits when this returns nil.
func (s *Service) searchMemoryRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool, limit int) []assistantwire.KBSemanticMatch {
	caller, hasCaller := ctx.Value(toolCallerKey{}).(toolCaller)
	if hasCaller && (caller.machine == "" || caller.conversation == "" || !s.canReadPersonalMemory(ctx, caller.machine, caller.conversation)) {
		return nil
	}
	cache, ok := s.memoryExtension.(*memoryExtensionCache)
	if !ok {
		return nil
	}
	primary, ok := cache.r.(interface{ PrimaryMemoryConfigured() bool })
	if !ok || !primary.PrimaryMemoryConfigured() || limit <= 0 {
		return nil
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	searchCtx, cancel := context.WithTimeout(ctx, memorySearchSceneTimeout)
	defer cancel()
	var f assembleFor
	if hasCaller {
		f = s.assembleForConversation(searchCtx, caller.conversation, memoryapp.RoleRecall)
		f.Query = query
		f.Scene = f.Scene.WithQuery(query)
	} else {
		f = assembleFor{Role: memoryapp.RoleRecall, Query: query, SpaceKnown: true, MemoryCheck: true, MemoryMain: true, MemoryRole: "main", MemoryLang: answerLanguage(s.hello(searchCtx).Locale)}
		f.Scene = memoryapp.NewScene("", "", nil, "").WithQuery(query)
	}
	pool := s.memoryExtensionEntries(searchCtx, true)
	pool = s.sceneBatch(searchCtx, f.Scene, false, pool)
	if searchCtx.Err() != nil || len(pool.Entries) == 0 {
		return nil
	}
	a := s.assembleExtension(searchCtx, f, pool)
	if len(a.Entries) == 0 {
		return nil
	}
	candidates := memoryapp.RecallCandidates(pool.Entries, a.Entries)
	selected := memrecall.Automatic(query).InSpace(f.Space, f.SpaceKnown, candidates).Select(
		memrecall.RecallSNREnabled(os.Getenv), candidates, "", "", &s.live.turnRecall, caller.conversation, memoryRecallMax, normalizeMemoryLine)
	byID := make(map[string]memoryExtensionEntry, len(pool.Entries))
	for _, entry := range pool.Entries {
		byID[memoryExtensionIDPrefix+entry.ID()] = entry
	}

	remaining := memoryRecallMax
	var out []assistantwire.KBSemanticMatch
	seen := make(map[string]bool)
	for _, picked := range selected {
		entry, ok := byID[picked.ID()]
		if !ok {
			continue
		}
		ref := entry.SourceRef()
		if !kb.SearchPathMatches(ref, kind, messages) || !searchSourceNotSensitive(e, ref) {
			continue
		}
		match := assistantwire.KBSemanticMatch{Engine: picked.Extension(), ID: proto.AssistantEntryID(picked.ID()), Text: picked.Text()}
		key := strings.ToLower(strings.Join(strings.Fields(match.Text), " "))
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
	if searchCtx.Err() != nil {
		return nil
	}
	return out
}

func searchSourceNotSensitive(e *kb.Engine, ref string) bool {
	if e == nil {
		return false
	}
	sensitive, category, _ := e.EntitySensitivityFromRel(ref)
	return !kb.DocSensitive(sensitive, category)
}
