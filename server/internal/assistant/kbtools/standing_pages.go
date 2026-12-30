package kbtools

import (
	"context"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
)

// ReadStandingPages asks the primary for standing entries without a query.
func ReadStandingPages(ctx context.Context, reader interface {
	PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead
}, scene memoryapp.Scene) []memoryapp.Entry {
	p := scene.WithQuery("").Request(false)
	if p.Space != "" || len(p.Projects) > 1 || (p.CallerScene != wire.MemoryCallerSceneOwnerMain && p.CallerScene != wire.MemoryCallerSceneOwnerLeader) {
		return nil
	}
	p.Layers = []string{"interaction_rule", "domain_principle"}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TimeoutScope = extwire.MemoryTimeoutScopeMain
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, p, true)
	if ctx.Err() != nil || len(reads) != 1 || reads[0].Err != nil || len(reads[0].Pages) != 1 {
		return nil
	}
	page := reads[0].Pages[0]
	if !page.Tagged || len(page.Entries) == 0 || len(page.Entries) > 2 {
		return nil
	}
	var result []memoryapp.Entry
	for _, w := range page.Entries {
		if !w.Standing || !safeMemoryText(w.Text) || rememberMarkup.MatchString(w.Text) || len(w.Categories) != 0 {
			continue
		}

		switch w.Layer {
		case "interaction_rule":
			if len(w.Subjects) != 0 {
				continue
			}
		case "domain_principle":
			if len(p.Projects) != 1 || !slices.Equal(w.Subjects, []string{"project:" + p.Projects[0]}) {
				continue
			}
		default:
			continue
		}
		entry, ok, _ := memoryapp.FromSessionPage(w)
		if !ok || !scene.Includes(entry) {
			continue
		}
		result = append(result, entry.AtSource(reads[0].Extension, true, false))
	}
	return result
}
