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

const mainFactTimeout = 1200 * time.Millisecond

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
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	local, ok := reader.(interface{ LocalPrimaryMemory() bool })
	if screen != nil && (!ok || !local.LocalPrimaryMemory()) && (!screen(ctx, query) || ctx.Err() != nil) {
		return nil
	}
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		return nil
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, params, true)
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
		text := entry.Assistant("").Text
		if privateFactText(text) || kb.AutomatedStatus(text) {
			continue
		}
		if entry.AllSources(func(src string) bool {
			if kb.SearchPathMatches(src, "", true) {
				if _, _, exists := e.EntitySensitivityFromRel(src); !exists {
					return false
				}
			}
			return searchSourceMatches(src, "", "", true) && visibleRecallEntry(ctx, e, src, text, &chats)
		}) {
			out = append(out, entry)
			if len(out) == 3 {
				break
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}
