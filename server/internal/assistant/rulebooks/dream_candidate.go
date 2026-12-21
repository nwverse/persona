package rulebooks

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// WriteDreamRuleCandidate applies an owner-confirmed memory-dream rule_candidate proposal. The proposal itself was
// shown and approved in the app, so this is an owner write: it stamps user/user_verbatim and reuses the same managed
// entry transaction (one active entry per rule key, supersede chain, change event) as the owner screen. It never
// performs induction itself. The caller only needs success; the ledger result and change events are internal.
func (c *Component) WriteDreamRuleCandidate(
	ctx context.Context,
	candidate assistantwire.MemoryDreamRuleCandidate,
	now time.Time,
	idempotencyKey string,
) error {
	slug := strings.TrimSpace(candidate.RulebookSlug)
	key := strings.TrimSpace(candidate.Key)
	compact := strings.TrimSpace(candidate.CompactText)
	if slug == "" || key == "" || compact == "" {
		return errors.New("rule candidate is missing rulebook, key or text")
	}
	cfg, ok := c.rulebook(ctx, slug)
	if !ok {
		return errors.New("rulebook " + slug + " is not set up")
	}
	st := c.managedEntriesDB()
	if st == nil {
		return errors.New("entries require the manager database")
	}
	priority := candidate.Priority
	if priority < 0 {
		priority = 0
	}
	if priority > dreamCandidateMaxPriority {
		priority = dreamCandidateMaxPriority
	}
	text := compact
	if full := strings.TrimSpace(candidate.FullText); full != "" && full != compact {
		text = compact + "\n" + full
	}
	entry := proto.AssistantEntry{
		Type:   proto.AssistantEntryTypeRule,
		Text:   text,
		Quote:  strings.TrimSpace(candidate.SourceQuote),
		Trust:  "user_verbatim",
		By:     "user",
		Status: "active",
		Source: proto.AssistantEntrySource{
			UI:      "memory_dream",
			Machine: "",
			Session: strings.TrimSpace(candidate.SourceSession),
			Message: strings.TrimSpace(candidate.SourceMessageID),
		},
		Rule: &proto.AssistantEntryRule{
			Rulebook:    slug,
			Key:         key,
			Group:       strings.TrimSpace(candidate.Group),
			Priority:    priority,
			CompactText: compact,
		},
	}
	entry.Scope = rulebookScope(cfg, entry.Scope)
	// The idempotency key is the approval run id: one approval retried stays the same entry, while a later approval of
	// the same rule key (new wording) gets a fresh id and supersedes the current active rule.
	entry.ID = proto.AssistantEntryID(rulebookRecordID("dream-candidate", "memory_dream", strings.TrimSpace(idempotencyKey)))
	if err := validManagedEntry(entry); err != nil {
		return err
	}
	// An approved candidate that repeats the same stable key replaces the current active rule for that key, keeping
	// the ledger's supersede chain instead of conflicting on the one-active-entry constraint.
	replace, err := c.activeRuleID(ctx, st, slug, key)
	if err != nil {
		return err
	}
	var replaceIDs []string
	if replace != "" {
		replaceIDs = []string{replace}
		entry.Supersedes = replace
	}
	out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{
		Entry:      entry,
		ReplaceIDs: replaceIDs,
	})
	if err != nil {
		return err
	}
	if !out.Deduplicated {
		c.rulebookChanged(string(out.Entry.ID), string(out.Entry.ID), "active", slug, out.Entry.Scope.Personal)
		for _, replaced := range out.ReplacedIDs {
			c.rulebookChanged(replaced, db.RetirementID(string(out.Entry.ID), replaced), "superseded", slug, out.Entry.Scope.Personal)
		}
	}
	return nil
}

// activeRuleID returns the current active entry id for one rulebook key, "" when none. The managed store's
// one-active-key guard already enforces uniqueness; this read only supplies the supersede target.
func (c *Component) activeRuleID(ctx context.Context, st managedEntriesStore, slug, key string) (string, error) {
	entries, err := c.Entries(ctx, slug, true)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	for _, e := range entries {
		if e.Rule != nil && e.Rule.Key == key && Active(e, now) {
			return string(e.ID), nil
		}
	}
	return "", nil
}

// dreamCandidateMaxPriority keeps induced candidates below the rulebook hard-snapshot threshold (rulebookHardPriority
// in leader_rulebooks.go): a learned rule is never force-injected as a ≥90 hard rule without the owner editing it.
const dreamCandidateMaxPriority = 89

// RulebookSlugs reports the configured rulebook slugs, for the component to validate a candidate target before it is
// enqueued.
func (c *Component) RulebookSlugs(ctx context.Context) []string {
	books := c.LoadRulebooks(ctx)
	out := make([]string, 0, len(books))
	for _, b := range books {
		out = append(out, b.Slug)
	}
	return out
}
