package kbtools

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const mainFactTimeout = 1500 * time.Millisecond

func privateFactText(text string) bool {
	return kb.PrivateProfileLine(text) || outboundtext.PrivacySignal(text)
}

// MainFacts is only for an authenticated owner turn in the main conversation.
// Keep this read separate from shared scene reads and the standing cache.
func (c *Component) MainFacts(ctx context.Context, query string, screen func(context.Context, string) bool) []memoryapp.Entry {
	reader, ok := c.memorySource.(memorySearchReader)
	query = strings.TrimSpace(query)
	if !ok || !reader.PrimaryMemoryConfigured() || c.host.OutwardReader(ctx) || ctx.Err() != nil {
		return nil
	}
	if len(query) > 2048 || !utf8.ValidString(query) || strings.ContainsAny(query, "<\x00") || privateFactText(query) {
		return nil
	}
	matches := memoryapp.MainFactMatcher(query)
	if matches == nil {
		return nil
	}
	// Leave time for the rest of the snapshot before the warm 2.5s fallback.
	// Never send a rejected or low-signal query even to the classifier.
	if screen != nil {
		turn, stop := context.WithTimeout(ctx, 2100*time.Millisecond)
		defer stop()
		if !screen(turn, query) || turn.Err() != nil {
			return nil
		}
		ctx = turn
	}
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		return nil
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	// Assistant-only entries require an explicit KB search.
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, params, false)
	if ctx.Err() != nil {
		return nil
	}
	var sources []memoryapp.SourceRead
	for _, r := range reads {
		if r.Err == nil && r.SceneMatched && len(r.Drops) == 0 {
			sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, nil, true, false))
		}
	}
	merged := memoryapp.MergeSearchSources(sources)
	if !merged.Tagged() || len(merged.SemanticDrops()) != 0 {
		return nil
	}
	var chats map[kbwire.SourceID]string
	var out []memoryapp.Entry
	for _, entry := range merged.Entries() {
		if ctx.Err() != nil {
			return nil
		}
		if !matches(entry) {
			continue
		}
		ref, text := entry.SourceRef(), entry.Assistant("").Text
		if privateFactText(text) || !searchSourceMatches(ref, "", "", true) {
			continue
		}
		if kb.SearchPathMatches(ref, "", true) {
			if _, _, exists := e.EntitySensitivityFromRel(ref); !exists {
				continue
			}
		}
		if visibleRecallEntry(ctx, e, ref, text, &chats) {
			out = append(out, entry)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}
