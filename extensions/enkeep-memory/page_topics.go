package main

// page_topics.go is the Topics tab overview: clickable facet cards whose total is
// exactly what opening a card lists. There is no chart: the cards carry the numbers.

import (
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// topicsOverview links to individual topics and the collaboration summary.
func (a *app) topicsOverview(t tr, st *store.State, s page) []wire.Section {
	return []wire.Section{
		{Items: []wire.Component{secondary(a.curationStatus(t, st))}},
		facetCardsSection(t, facetCounts(st)), profileCard(t),
	}
}

// facetCardsSection is the exact-number navigation grid.
func facetCardsSection(t tr, counts map[entry.Facet]facetCount) wire.Section {
	tiles := make([]wire.Tile, 0, len(facetsShown))
	for _, f := range facetsShown {
		c := counts[f]
		sub := t.f("已确定 %d · 观察中 %d", "Established %d · Learning %d", c.Settled, c.Watching)
		if other := c.Listed - c.Settled - c.Watching; other > 0 {
			sub += t.f(" · 另有 %d 条具体行动、失效或其他状态", " · %d more actions, invalid or other entries", other)
		}
		if c.Listed == 0 {
			sub = t.s("还没有记录", "No entries yet")
		}
		name := t.facetLabel(f)
		tiles = append(tiles, wire.Tile{
			Title:    name,
			Subtitle: sub,
			Value:    fmt.Sprint(c.Listed),
			Action: ext.Open("open:facet:"+string(f), "",
				page{Tab: tabFacets, Facet: string(f)}, name),
		})
	}
	return wire.Section{Title: t.s("按分类查看", "Browse by topic"),
		Footer: t.s("点击分类卡片查看具体记忆。",
			"Select a topic card to see its entries."),
		Items: []wire.Component{{Type: wire.ComponentGrid, MaxColumns: 3, Tiles: tiles}}}
}
