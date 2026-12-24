package rulebooks

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// mainRulebooksMaxBytes bounds the main conversation's whole rulebook section, headings and notes included. Unlike a
// leader's rulebook, no priority goes past it: the section sits in the owner's everyday conversation.
const mainRulebooksMaxBytes = 8192

// mainRule is one rule that may enter the main conversation's section, with the index of its rulebook.
type mainRule struct {
	book  int
	entry proto.AssistantEntry
}

// DirectSection is the rulebook section of a leader's or the main conversation's context: the direction's rulebooks for a
// leader (LeaderSection, ownersPersonal) and, under the direct prompt profile (direct), the general ones for the main
// conversation (MainSection, ownersOnly).
func (c *Component) DirectSection(ctx context.Context, direct bool, machine, session string, dedup *memrecall.TurnDedup,
	ownersPersonal, ownersOnly func(ctx context.Context, machine, session string) bool, normalizeMemoryLine func(string) string) string {
	if text := c.LeaderSection(ctx, machine, session, dedup, ownersPersonal, normalizeMemoryLine); text != "" || !direct {
		return text
	}
	return c.MainSection(ctx, machine, session, dedup, ownersOnly, normalizeMemoryLine)
}

// MainSection is the snapshot section of the general rulebooks the direct main conversation session on machine reads:
// the local working rules followed by rulebooks whose audience names main, asks for the snapshot and is for no
// project. Both sources work without a memory extension. ownersOnly gates both reads. Ledger rules go in by priority
// within the remaining section space and each rulebook's snapshot_max_bytes. Rules left out are counted, and rules
// kept from the ledger go into dedup as LeaderSection's do.
func (c *Component) MainSection(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup,
	ownersOnly func(ctx context.Context, machine, session string) bool, normalizeMemoryLine func(string) string) string {
	if session == "" || session != c.host.MainConversation(ctx) || !ownersOnly(ctx, machine, session) {
		return ""
	}
	local := c.localMainRules()
	budget := mainRulebooksMaxBytes
	if local != "" {
		budget -= len(local) + 1 // leave a newline between the local rules and the ledger
	}
	now := time.Now()
	var books []assistantwire.RulebookConfig
	var rules []mainRule
	for _, cfg := range c.LoadRulebooks(ctx) {
		if !cfg.Audience.InjectSnapshot || cfg.Audience.Project != "" || !slices.Contains(cfg.Audience.Roles, "main") {
			continue
		}
		entries, err := c.Entries(ctx, cfg.Slug, true)
		if err != nil {
			c.host.Logf("rulebooks: %s left out of the main conversation's context: %v", cfg.Slug, err)
			continue
		}
		for _, e := range entries {
			if Active(e, now) && generalRule(e, machine) {
				rules = append(rules, mainRule{len(books), e})
			}
		}
		books = append(books, cfg)
	}
	slices.SortStableFunc(rules, func(a, b mainRule) int {
		return cmp.Or(cmp.Compare(b.entry.Rule.Priority, a.entry.Rule.Priority), cmp.Compare(a.book, b.book),
			cmp.Compare(a.entry.Rule.Key, b.entry.Rule.Key), cmp.Compare(a.entry.ID, b.entry.ID))
	})
	kept, total := make([][]proto.AssistantEntry, len(books)), make([]int, len(books))
	for _, r := range rules {
		total[r.book]++
	}
	section := func() string {
		d := prompts.LeaderRulebooks{Language: answerlang.Of(c.host.Hello(ctx).Locale), Main: true}
		for i, cfg := range books {
			if len(kept[i]) > 0 {
				d.Books = append(d.Books, prompts.LeaderRulebook{Slug: cfg.Slug,
					Markdown: Render(cfg, kept[i], now).ActiveMarkdown, Omitted: total[i] - len(kept[i])})
			}
		}
		return prompts.RenderLeaderRulebooks(d)
	}
	text := ""
	for _, r := range rules {
		cfg, before := books[r.book], kept[r.book]
		kept[r.book] = append(slices.Clip(before), r.entry)
		if Render(cfg, kept[r.book], now).ActiveBytes <= cmp.Or(cfg.SnapshotMaxBytes, rulebookSnapshotMaxBytes) {
			if try := section(); len(try) <= budget {
				text = try
				dedup.Add(string(r.entry.ID), normalizeMemoryLine(r.entry.Text))
				if r.entry.Rule.CompactText != "" {
					dedup.Add("", normalizeMemoryLine(r.entry.Rule.CompactText))
				}
				continue
			}
		}
		kept[r.book] = before
	}
	for i, cfg := range books {
		if total[i] > 0 && len(kept[i]) == 0 {
			c.host.Logf("rulebooks: none of the %d rules of %s fit the main conversation's context", total[i], cfg.Slug)
		}
	}
	if text == "" {
		return local
	}
	if local != "" {
		return local + "\n" + text
	}
	return text
}

// generalRule says whether e may be shown in the main conversation on machine as a general rule: not one of another
// space, a project or another computer, and carrying no sensitive category.
func generalRule(e proto.AssistantEntry, machine string) bool {
	return e.OriginSpace == "" && len(e.Scope.Project) == 0 &&
		(len(e.Scope.Machine) == 0 || slices.Contains(e.Scope.Machine, machine)) &&
		!slices.ContainsFunc(e.Category, kbwire.IsSensitiveCategory)
}
