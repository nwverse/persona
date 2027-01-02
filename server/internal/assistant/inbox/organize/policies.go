package organize

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Policies (docs/assistant/inbox.md "Policies", #5747): the user says, for a chat, a sender or a repository, how its items are
// handled: the tier they get (always Needs you, FYI, noise) and what the AI twin does with them (takes them first, never
// touches them). A policy matches what a mute matches (record.MutesOf: the same tags, read off the item, the same for every
// source) and is decided here, in code, not by a model: the tier is set after triage (the model's or the rules'), so
// the summary and the title stay; the twin's part is read when the inbox escalates and queues. A mute wins over a
// policy (the item is filed); among policies the most specific tag wins (sender, then chat, then repository).

// SetPolicy adds a policy or, when one for the same target is there (set by id or by target), changes its tier and
// twin to p's; a policy that then sets neither is removed. It persists before memory changes (a failed save changes
// nothing, a retry is idempotent), applies the tiers to the open items and returns the policy and how many it changed.
// When some of those items' rows fail, they keep their old tier and it returns ledger.ErrNotPersisted: the policy stays
// kept, and setting it again (the same target, idempotent) applies it to them.
func (s *Organizer) SetPolicy(ctx context.Context, p ledger.InboxPolicy) (ledger.InboxPolicy, int, error) {
	saved, applied, kept, err := s.book.SetPolicy(ctx, p)
	if !kept {
		return saved, 0, err
	}
	s.host.ReconcileStarts(ctx)
	if saved.Twin == ledger.TwinFirst {
		s.host.Resume(ctx) // what it covers may be the twin's now; the kept policy's twin part holds either way
	}
	return saved, applied, err
}

// ListedPolicies are the policies with their source's name.
func (s *Organizer) ListedPolicies() []ledger.InboxPolicy {
	policies := s.book.ListedPolicies()
	for i := range policies {
		policies[i].SourceName = s.book.SourceName(policies[i].Source)
	}
	return policies
}

var errNoPolicyOption = i18n.ErrEnglish("inbox-errors.cannot_policy")

func validatePolicyFields(tier, twin, autoAgent string) error {
	if key := inboxautoagent.ValidatePolicyFields(tier, twin, autoAgent); key != "" {
		return i18n.ErrEnglish(key)
	}
	return nil
}

func (s *Organizer) registerPolicies(handle func(string, http.HandlerFunc)) {
	savePolicy := func(ctx context.Context, p ledger.InboxPolicy) (any, error) {
		saved, applied, err := s.SetPolicy(ctx, p)
		if err != nil {
			return nil, err
		}
		saved.SourceName, saved.CreatedByExtension = s.book.SourceName(saved.Source), inboxcontext.ShownCreator(ctx, saved.CreatedByExtension)
		return map[string]any{"policy": saved, "applied": applied}, nil
	}
	handle("GET /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(s.gate, w, r, "policies", s.ListedPolicies, s.book.VisibleGroupChats,
			func(p *ledger.InboxPolicy) (string, string, string) { return p.Source, p.Tag, p.Value },
			func(p *ledger.InboxPolicy) *string { return &p.CreatedByExtension })
	})
	handle("POST /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		type policyIn struct {
			ItemID    string `json:"item_id"`
			Tag       string `json:"tag"`
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxItemRule(s.gate, w, r,
			func(in policyIn) string { return in.ItemID },
			func(in policyIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(in policyIn) (string, record.MuteOption, bool, bool) {
				return s.book.MuteOptionFor(in.ItemID, in.Tag)
			},
			func(opt record.MuteOption) string { return opt.Tag }, errNoPolicyOption,
			func(ctx context.Context, in policyIn, src string, opt record.MuteOption) (any, error) {
				return savePolicy(ctx, ledger.InboxPolicy{
					Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name,
					Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent,
					CreatedByExtension: inboxcontext.RuleCreator(ctx),
				})
			})
	})
	handle("PATCH /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		type patchIn struct {
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxPolicyPatch(s.gate, w, r,
			func(in patchIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) bool {
				return s.book.PolicyPatchAllowed(id, ext, visCfg, allowed)
			},
			ledger.ErrNoPolicy,
			func(ctx context.Context, id string, in patchIn) (any, error) {
				return savePolicy(ctx, ledger.InboxPolicy{ID: id, Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
			})
	})
	handle("DELETE /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleDelete(s.gate, w, r,
			func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
				removed, err := s.book.RemoveVisiblePolicy(ctx, id, visCfg, allowed, ext)
				if err == nil && removed {
					s.host.ReconcileStarts(ctx)
				}
				return err
			})
	})
}
