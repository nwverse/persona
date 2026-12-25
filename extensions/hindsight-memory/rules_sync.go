package main

import (
	"context"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

type ledgerCall func(context.Context, string, any, any) error

type ruleEdit struct {
	Book     string `json:"rulebook"`
	Key      string `json:"key"`
	Content  string `json:"content,omitempty"`
	Priority int    `json:"priority"`
	Disable  bool   `json:"disable,omitempty"`
	Target   string `json:"model,omitempty"`
	Confirm  string `json:"confirm,omitempty"`
}

type ruleCheckpoint struct {
	Token     string
	Request   string
	Before    string
	ID        string
	Head      string
	Submitted bool
	Done      bool
}

type ruleView struct {
	Source      map[string]directive  `json:"directives"`
	Effective   map[string]activeRule `json:"effective,omitempty"`
	Differences map[string]string     `json:"differences"`
	Change      string                `json:"change,omitempty"`
	Proposed    *directive            `json:"proposed,omitempty"`
	Bytes       int                   `json:"rendered_bytes"`
	Confirm     string                `json:"confirm,omitempty"`
}

type activeRule struct {
	ID       string `json:"id"`
	Content  string `json:"content"`
	Priority int    `json:"priority"`
	Group    string `json:"group"`
}

func (call ledgerCall) rules(ctx context.Context, book string) (map[string]activeRule, error) {
	q := wire.AssistantEntriesParams{Type: "rule", Status: "active", Tag: "rulebook:" + book, Limit: 200}
	rows := map[string]activeRule{}
	seen := map[string]bool{}
	for {
		var page wire.AssistantEntriesResult
		if err := call(ctx, "assistant.entries.list", q, &page); err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			r := e.Rule
			if e.Type != "rule" || e.Status != "active" || r == nil || r.Rulebook != book || e.ID == "" || rows[r.Key].ID != "" {
				return nil, errConflict
			}
			content := strings.TrimSpace(r.CompactText)
			if content == "" {
				content = e.Text
			}
			rows[r.Key] = activeRule{e.ID, content, r.Priority, r.Group}
		}
		if !page.HasMore {
			return rows, nil
		}
		if page.After == "" || seen[page.After] {
			return nil, errConflict
		}
		seen[page.After] = true
		q.After = page.After
	}
}

// Match the hub's active Markdown headings and bullets. Sorting within
// groups cannot change their byte count.
func renderedBytes(c wire.AssistantRulebookConfig, rows map[string]activeRule) int {
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	n := len("# " + line(c.Title) + "\n")
	if h := strings.TrimSpace(c.HeaderNotice); h != "" {
		n += len(h) + 2
	}
	groups := map[string]bool{}
	for _, r := range rows {
		g := r.Group
		if !groups[g] {
			groups[g] = true
			if g == "" {
				g = "Other"
			}
			n += len("\n## " + line(g) + "\n\n")
		}
		n += len("- " + line(r.Content) + "\n")
	}
	return n
}

func (call ledgerCall) budget(ctx context.Context, p ruleEdit, rows map[string]activeRule) (int, error) {
	var list wire.AssistantRulebooksListResult
	if err := call(ctx, "assistant.rulebooks.list", wire.AssistantRulebooksListParams{}, &list); err != nil {
		return 0, err
	}
	n, found := 0, false
	for _, c := range list.Rulebooks {
		if c.Slug == p.Book {
			found = true
			n += renderedBytes(c, rows)
		} else if p.Book == "shared-work" && c.Slug == "main-work" || p.Book == "main-work" && c.Slug == "shared-work" {
			other, err := call.rules(ctx, c.Slug)
			if err != nil {
				return 0, err
			}
			n += renderedBytes(c, other)
		}
	}
	if !found {
		return 0, errDenied
	}
	return n, nil
}

func (call ledgerCall) commitRule(ctx context.Context, p ruleEdit, session string, c ruleCheckpoint, group string) error {
	head := wire.AssistantLedgerEntryID(c.Head)
	if p.Disable {
		var result wire.AssistantEntriesWithdrawResult
		return call(ctx, "assistant.entries.withdraw", wire.AssistantEntriesWithdrawParams{ID: head, ExpectedHeadID: head, CallerSession: session, IdempotencyKey: c.Token, Status: "superseded", Reason: "Retired by confirmed directive edit."}, &result)
	}
	entry := wire.AssistantLedgerEntry{Type: "rule", Text: p.Content, Supersedes: c.Head, Rule: &wire.AssistantEntryRule{Rulebook: p.Book, Key: p.Key, Priority: p.Priority, Group: group}}
	var result wire.AssistantEntriesWriteResult
	return call(ctx, "assistant.entries.write", wire.AssistantEntriesWriteParams{Entry: entry, ExpectedHeadID: head, CallerSession: session, IdempotencyKey: c.Token}, &result)
}

func (e *engine) syncRule(ctx context.Context, p ruleEdit, session string) (ruleView, error) {
	var v ruleView
	token := p.Confirm
	p.Confirm = ""
	if token != "" && !e.canSync || !bookSlug.MatchString(p.Book) || e.ledger == nil || !validCoordinate(session) || p.Target != "" && p.Book != "shared-work" {
		return v, errDenied
	}
	if p.Key != "" && (!ruleKey.MatchString(p.Key) || p.Priority < 0 || p.Priority > 100 || !p.Disable && (p.Content == "" || strings.TrimSpace(p.Content) != p.Content || strings.ContainsAny(p.Content, "\r\n") || len(p.Content) > 6144)) {
		return v, invalid("Invalid rule edit.")
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, e.configuredPartition("main"), token != "")
	if err != nil {
		return v, err
	}
	defer b.close()
	if !b.state.Created || b.state.Rebuild || b.state.Intent != nil {
		return v, errNotReady
	}
	v.Source, err = b.directives(ctx, p.Book, p.Target)
	if err != nil {
		return v, err
	}
	if p.Target == "" {
		v.Effective, err = e.ledger.rules(ctx, p.Book)
		if err != nil {
			return v, err
		}
	}
	v.Differences = map[string]string{}
	for key, d := range v.Source {
		r := v.Effective[key]
		if p.Target != "" {
			continue
		}
		switch {
		case r.ID == "" && d.Active:
			v.Differences[key] = "source_only"
		case r.ID != "" && !d.Active:
			v.Differences[key] = "inactive"
		case r.ID != "" && (r.Content != d.Content || r.Priority != d.Priority):
			v.Differences[key] = "modified"
		}
	}
	for key := range v.Effective {
		if _, ok := v.Source[key]; !ok {
			v.Differences[key] = "rebuild"
		}
	}
	if b.state.RuleSync == nil {
		b.state.RuleSync = map[string]ruleCheckpoint{}
	}
	prefix := p.Book + "/" + p.Target + "/"
	for k, c := range b.state.RuleSync {
		if !c.Done && strings.HasPrefix(k, prefix) {
			v.Differences[strings.TrimPrefix(k, prefix)] = "pending"
		}
	}
	if p.Key == "" {
		if token != "" {
			return v, errDenied
		}
		return v, nil
	}
	old, current := v.Effective[p.Key], v.Source[p.Key]
	want := directive{ID: current.ID, Name: p.Book + "." + p.Key, Content: p.Content, Priority: p.Priority, Active: true, Tags: ruleTags(p.Book, p.Key)}
	if p.Target != "" {
		want.Name = p.Target + "." + p.Key
		want.Tags, err = synthesisTags(p.Target)
		if err != nil {
			return v, err
		}
	}
	v.Change = "add"
	if current.ID != "" || old.ID != "" {
		v.Change = "modify"
	}
	if p.Disable {
		if current.ID == "" {
			return v, errConflict
		}
		v.Change = "disable"
		want = current
		want.Active = false
	}
	v.Proposed = &want
	if p.Target == "" {
		projected := map[string]activeRule{}
		for k, r := range v.Effective {
			projected[k] = r
		}
		if p.Disable {
			delete(projected, p.Key)
		} else {
			projected[p.Key] = activeRule{"", p.Content, p.Priority, old.Group}
		}
		v.Bytes, err = e.ledger.budget(ctx, p, projected)
		if err != nil {
			return v, err
		}
	}
	slot := prefix + p.Key
	c := b.state.RuleSync[slot]
	request := digest([]any{b.id, p, session})
	preview := digest([]any{request, current, old, v.Bytes, c.Token})
	if token == "" {
		v.Confirm = preview
		if c.Request == request && !c.Done && c.canResume(old, current, want, p.Disable) {
			v.Confirm = c.Token
		}
		return v, nil
	}
	if v.Bytes > 6*1024 && !p.Disable && (p.Book == "main-work" || p.Book == "shared-work") {
		return v, invalid("The combined main rulebooks exceed 6 KiB.")
	}
	save := func() error { b.state.RuleSync[slot] = c; return b.save() }
	if c.Token != token {
		if preview != token {
			return v, errConflict
		}
		c = ruleCheckpoint{Token: token, Request: request, Before: digest(current), ID: current.ID, Head: old.ID}
		if err := save(); err != nil {
			return v, err
		}
	} else if c.Request != request {
		return v, errConflict
	}
	if c.Done {
		v.Change = "already_applied"
		return v, nil
	}
	if err := b.resumeRule(ctx, e.ledger, p, session, &c, old, current, want, save); err != nil {
		return v, err
	}
	return ruleView{Change: "synced", Bytes: v.Bytes}, nil
}

// The bank lock spans the source read, hub CAS and activation. Persist the
// submission boundary before the RPC so a lost reply reuses the same key.
func (b *bank) resumeRule(ctx context.Context, call ledgerCall, p ruleEdit, session string, c *ruleCheckpoint, old activeRule, current, want directive, save func() error) error {
	if !c.canResume(old, current, want, p.Disable) {
		return errConflict
	}
	staged := directiveWithActivity(want, false)
	matched := matchesRule(old, want, p.Disable)
	if p.Target == "" {
		if !p.Disable && !c.Submitted && !sameDirective(current, staged) && !(matched && sameDirective(current, want)) {
			if digest(current) != c.Before {
				return errConflict
			}
			var err error
			current, err = b.putDirective(ctx, p, staged)
			if err != nil {
				return err
			}
			want.ID = current.ID
		}
		if !matched {
			if !p.Disable && !sameDirective(current, directiveWithActivity(want, false)) {
				return errConflict
			}
			c.ID = current.ID
			c.Submitted = true
			if err := save(); err != nil {
				return err
			}
			if err := call.commitRule(ctx, p, session, *c, old.Group); err != nil {
				return err
			}
			rows, err := call.rules(ctx, p.Book)
			if err != nil {
				return err
			}
			r := rows[p.Key]
			if !matchesRule(r, want, p.Disable) {
				return errConflict
			}
		}
	}
	if !sameDirective(current, want) {
		// The editor may have changed the source while the hub was committing.
		rows, err := b.directives(ctx, p.Book, p.Target)
		if err != nil {
			return err
		}
		if !sameDirective(rows[p.Key], current) {
			return errConflict
		}
		if _, err := b.putDirective(ctx, p, want); err != nil {
			return err
		}
	}
	c.Done = true
	return save()
}

func directiveWithActivity(d directive, active bool) directive { d.Active = active; return d }

func matchesRule(old activeRule, want directive, disable bool) bool {
	if disable {
		return old.ID == ""
	}
	return old.ID != "" && old.Content == want.Content && old.Priority == want.Priority
}

func (c ruleCheckpoint) canResume(old activeRule, current, want directive, disable bool) bool {
	if c.ID != "" && current.ID != c.ID {
		return false
	}
	if old.ID != c.Head && (!c.Submitted || !matchesRule(old, want, disable)) {
		return false
	}
	if disable {
		return digest(current) == c.Before || old.ID == "" && !current.Active && digest(directiveWithActivity(current, true)) == c.Before
	}
	return digest(current) == c.Before || sameDirective(current, directiveWithActivity(want, false)) || sameDirective(current, want)
}
