package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type ledgerCall func(context.Context, string, any, any) error

// Init's lifetime context ends with the extension. Wait for the host handshake
// before the first callback and never overlap two passes.
func (e *engine) runRuleSync(ctx context.Context) {
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			e.syncFailed.Store(e.syncRules(ctx) != nil)
			timer.Reset(5 * time.Minute)
		}
	}
}

// Finish every page before changing any remote directive. A failed read must
// never look like an empty rulebook.
func (call ledgerCall) activeRules(ctx context.Context) (map[string]directive, error) {
	var list wire.AssistantRulebooksListResult
	if err := call(ctx, "assistant.rulebooks.list", wire.AssistantRulebooksListParams{}, &list); err != nil {
		return nil, err
	}
	if list.Rulebooks == nil {
		return nil, errConflict
	}
	rows := map[string]directive{}
	for _, c := range list.Rulebooks {
		book := c.Slug
		if !bookSlug.MatchString(book) {
			continue
		}
		q := wire.AssistantEntriesParams{Type: "rule", Status: "active", Tag: "rulebook:" + book, Limit: 200}
		seen := map[string]bool{}
		for {
			var page wire.AssistantEntriesResult
			if err := call(ctx, "assistant.entries.list", q, &page); err != nil {
				return nil, err
			}
			if page.Entries == nil {
				return nil, errConflict
			}
			for _, entry := range page.Entries {
				r := entry.Rule
				if entry.Type != "rule" || entry.Status != "active" || r == nil || r.Rulebook != book || entry.ID == "" || !ruleKey.MatchString(r.Key) || r.Priority < 0 || r.Priority > 100 {
					return nil, errConflict
				}
				if entry.Scope.Personal || entry.OriginSpace != "" || len(entry.Category) > 0 {
					continue
				}
				slot := book + "/" + r.Key
				text := strings.TrimSpace(r.CompactText)
				if text == "" {
					text = strings.TrimSpace(entry.Text)
				}
				if _, found := rows[slot]; found || text == "" {
					return nil, errConflict
				}
				rows[slot] = directive{Name: book + "." + r.Key, Content: text, Priority: r.Priority, Active: true, Tags: ruleTags(book, r.Key)}
			}
			if !page.HasMore {
				break
			}
			if page.After == "" || seen[page.After] || len(page.Entries) == 0 {
				return nil, errConflict
			}
			seen[page.After] = true
			q.After = page.After
		}
	}
	return rows, nil
}

func (e *engine) syncRules(ctx context.Context) error {
	if !e.cfg.Enabled || !e.cfg.AllowWrites || e.ledger == nil {
		return errDenied
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	desired, err := e.ledger.activeRules(ctx)
	if err != nil {
		return err
	}
	// Bound lock contention with foreground reads. A later pass picks up any
	// remaining changes by comparing fresh provider state, even after a lost reply.
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	b, err := e.openBank(ctx, e.configuredPartition("main"), true)
	if err != nil {
		return err
	}
	defer b.close()
	if !b.state.Created || b.state.Rebuild || b.state.Intent != nil {
		return errNotReady
	}
	// The common no-change check must not hold up foreground recall.
	b.release()
	existing, err := b.directives(ctx)
	if err != nil {
		return err
	}
	for slot, d := range existing {
		if _, ok := desired[slot]; !ok && d.Active {
			d.Active = false
			desired[slot] = d
		}
	}
	for _, slot := range slices.Sorted(maps.Keys(desired)) {
		want, old := desired[slot], existing[slot]
		want.ID = old.ID
		if sameDirective(old, want) {
			continue
		}
		if err := b.update(ctx, func() error {
			if !b.state.Created || b.state.Rebuild || b.state.Intent != nil {
				return errNotReady
			}
			current, err := b.directives(ctx)
			if err != nil {
				return err
			}
			if !sameDirective(current[slot], old) {
				return errConflict
			}
			_, err = b.putDirective(ctx, slot, want)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
