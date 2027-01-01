package assist

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ReplyPolicyHost is what the reply-policy gates ask of the assistant around them: the classifier call, the fresh
// visibility check before content reaches a model, the owner's prompt identity and the diagnostic log.
type ReplyPolicyHost interface {
	Complete(ctx context.Context, system, input string, maxTokens int) (string, error)
	ItemAllowed(ctx context.Context, id string) (bool, error)
	Hello(ctx context.Context) assistantwire.Hello
	Logf(format string, args ...any)
}

// ReplyGates classifies owner drafts and enforces the three reply-policy gates over the same ledger.
type ReplyGates struct {
	book *ledger.Book
	host ReplyPolicyHost
}

// NewReplyGates binds the gates to the ledger and the assistant's model, visibility and identity facilities.
func NewReplyGates(book *ledger.Book, host ReplyPolicyHost) *ReplyGates {
	return &ReplyGates{book: book, host: host}
}

// Edit is the owner-introduced text of a suggestion confirmation. Its fields stay private so callers construct one
// through NewEdit; the gates only read them.
type Edit struct {
	version int
	action  string
	text    *string
}

// NewEdit names the suggestion confirmation whose text the edited-reply veto rechecks.
func NewEdit(version int, action string, text *string) Edit {
	return Edit{version: version, action: action, text: text}
}

const confirmEdit = "confirm"

// Server-side reply policy gates for Inbox owner drafts. The legacy Task 2 schema and the upstream compiled schema
// share the same fresh visibility boundary, but each interprets only its own explicit configuration fields.

// classifyReplyPolicyInput returns only a category. The server, not the model, maps it to a route. Independent review
// is a second invocation that must reach the same category without seeing the first answer. An owner edit includes the
// original conversation: words such as "yes, go ahead" derive their authority from that context, not from the edit alone.
func (g *ReplyGates) ClassifyInput(ctx context.Context, inputCfg any, in prompts.InboxReplyPolicyInput) (string, error) {
	cfg := inboxsend.ReplyPolicyConfigOf(inputCfg)
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		data := record.NewReplyPolicySubject("reply-policy-test", in.Context)
		snap, err := g.classify(ctx, record.CompileReplyPolicy(cfg), data, in.ReplyText)
		if snap == nil {
			return "", err
		}
		return snap.Category, err
	}
	if cfg == nil {
		return "unknown", errors.New("missing reply policy config")
	}
	if !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return "unknown", errors.New("invalid reply policy config")
	}
	if strings.TrimSpace(in.Text) == "" {
		return "unknown", errors.New("empty reply policy input")
	}
	input := prompts.RenderInboxReplyPolicyInput(in)
	classify := func(system string) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		raw, err := g.host.Complete(cctx, prompts.RenderJSONOnly(system), input, 1024)
		if err != nil {
			return "", err
		}
		category, err := inboxsend.StrictReplyPolicyCategory(raw)
		if err != nil {
			return "", err
		}
		if !inboxsend.LegacyReplyPolicyCategories[category] {
			return "", errors.New("invalid reply policy category")
		}
		return category, nil
	}
	category, err := classify(prompts.RenderInboxReplyPolicy())
	if err != nil {
		return "unknown", err
	}
	if cfg.RequireIndependentReview {
		reviewed, err := classify(prompts.RenderInboxReplyPolicyReview())
		if err != nil {
			return "unknown", err
		}
		if reviewed != category {
			return "unknown", errors.New("reply policy review disagreed")
		}
	}
	return category, nil
}

func (g *ReplyGates) classifyText(ctx context.Context, cfg *assistantwire.InboxReplyPolicyConfig, text string) (string, error) {
	return g.ClassifyInput(ctx, cfg, prompts.InboxReplyPolicyInput{Text: text})
}

// classifyInboxReplyPolicies classifies actionable items before their queue pass under the legacy schema (the compiled
// schema classifies in gateReplyPolicyQueue). Failures are persisted as unknown / owner_only for this exact content and
// policy revision, so a model outage cannot turn into a draft on a later gate.
func (g *ReplyGates) ClassifyPending(ctx context.Context, input any) {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) || !cfg.Enabled || !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return
	}
	for _, id := range g.book.UnjudgedReplies(cfg) {
		if err := g.ClassifyItem(ctx, cfg, id); err != nil {
			g.host.Logf("inbox: reply policy classification for %s: %v", id, err)
		}
	}
}

// classifyInboxReplyPolicyItem classifies one current item under the legacy schema and persists the exact content/policy
// snapshot. An explicitly requested on-demand draft gets the same classification fence as a queue pass this way, also
// for an open FYI item without a TwinFirst rule or an earlier handling session. Model failures become the durable
// unknown/owner_only result; only a failed persistence write is returned.
func (g *ReplyGates) ClassifyItem(ctx context.Context, input any, id string) error {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) || !cfg.Enabled || !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return nil
	}
	j := g.book.JudgeReply(id, cfg)
	if j == nil {
		return nil
	}
	allowed, err := g.host.ItemAllowed(ctx, id)
	if err == nil && !allowed {
		return nil
	}
	category := "unknown"
	if err == nil {
		if j.Truncated() {
			err = errors.New("merged reply context was truncated")
		} else {
			category, err = g.classifyText(ctx, cfg, j.Text())
		}
	}
	if err != nil {
		category = "unknown"
	}
	return j.Keep(ctx, category, err == nil && cfg.RequireIndependentReview, "its reply policy classification")
}

// vetoEditedReply rechecks owner-introduced text before confirmation can reserve a send. Unedited text already carries
// the item's trusted classification; an edited text must independently classify as an owner-draft route.
// VetoEdited rechecks owner-introduced text before confirmation can reserve a send.
func (g *ReplyGates) VetoEdited(ctx context.Context, id string, in Edit, cfg *assistantwire.InboxReplyPolicyConfig) error {
	if in.action != confirmEdit || in.text == nil || strings.TrimSpace(*in.text) == "" {
		return nil
	}
	text := strings.TrimSpace(*in.text)
	conversation, edited := g.book.EditedReply(id, in.version, text, cfg)
	if !edited {
		return nil
	}
	category, err := g.ClassifyInput(ctx, cfg, prompts.InboxReplyPolicyInput{Text: text, Original: conversation, Edit: true})
	if err != nil || record.ReplyRoute(category, cfg) != record.ReplyRouteOwnerDraft {
		// This veto was required by the enabled policy under which classification just ran. A later disable can restore
		// legacy behavior for a new attempt, but it cannot retroactively turn this rejected edit into an authorized send.
		return record.ErrReplyPolicyDenied
	}
	return nil
}

// classifyReplyPolicy invokes the small-task classifier model to obtain a category name and maps it to a route
// strictly on the server. A model-supplied route field is rejected and never used. Errors, timeouts, unknown
// categories, and invalid routes fail closed.
func (g *ReplyGates) classify(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, replyText string) (*record.InboxReplyPolicySnapshot, error) {
	now := time.Now().UTC()
	snap := &record.InboxReplyPolicySnapshot{
		ContentVersion: item.ContentVersion(),
		PolicyRevision: policy.Revision(),
		At:             now,
	}
	if !policy.Enabled() {
		return nil, nil
	}
	if item.Truncated() {
		// A partial input cannot authorize an owner draft. Persist a current, definitive owner-only result without
		// asking the model to infer the missing suffix.
		snap.Category, snap.Route, snap.Error = "unknown", policy.FailedRoute(), "reply context was truncated"
		return snap, fmt.Errorf("%w: reply context was truncated", record.ErrReplyPolicyBlocked)
	}
	categories, rules := policy.Offered()
	if len(categories) == 0 {
		snap.Error = "no categories configured"
		return snap, record.ErrReplyPolicyUnknownCategory
	}
	hello := g.host.Hello(ctx)
	language := answerlang.Of(hello.Locale)
	system := prompts.RenderInboxReplyPolicy(prompts.InboxReplyPolicy{
		Language:   language,
		Owner:      inboxcontext.PromptOwner(hello.Owner, language),
		Categories: categories,
		Rules:      rules,
	})
	input := prompts.RenderInboxReplyPolicyInput(item.Input(language, replyText))
	cctx, cancel := context.WithTimeout(ctx, policy.Timeout())
	raw, err := g.host.Complete(cctx, prompts.RenderJSONOnly(system), input, 1024)
	timedOut := errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	fail := func(message string, cause error) (*record.InboxReplyPolicySnapshot, error) {
		// Persist a definitive non-draft route with the exact content/policy snapshot. Error remains non-empty so a
		// later queue pass may retry, but no current or restarted gate can interpret the response as authorization.
		snap.Category, snap.Route, snap.Error = "unknown", policy.FailedRoute(), message
		if cause != nil {
			return snap, fmt.Errorf("%w: %s: %v", record.ErrReplyPolicyBlocked, message, cause)
		}
		return snap, fmt.Errorf("%w: %s", record.ErrReplyPolicyBlocked, message)
	}
	if err != nil {
		if timedOut {
			return fail("classification timed out", nil)
		}
		return fail("classification failed", nil)
	}
	category, reason, err := inboxsend.StrictReplyPolicyClassifierOutput(raw)
	if err != nil {
		if category != "" {
			// A route-only schema violation still has a useful diagnostic category. Preserve its server-resolved route in
			// the durable failed attempt while Error keeps every authorization gate closed; all other malformed or
			// ambiguous responses retain the generic unknown/owner-only snapshot.
			normCat, route, resolveErr := policy.Resolve(category)
			if resolveErr == nil && category == normCat {
				snap.Category, snap.Route, snap.Reason = normCat, route, textfmt.Clip(textfmt.OneLine(reason), 80)
				snap.Error = "invalid classifier JSON"
				return snap, fmt.Errorf("%w: invalid classifier JSON: %v", record.ErrReplyPolicyBlocked, err)
			}
		}
		return fail("invalid classifier JSON", err)
	}
	normCat, route, err := policy.Resolve(category)
	if err == nil && category != normCat {
		err = record.ErrReplyPolicyUnknownCategory
	}
	if err != nil {
		return fail("invalid classifier category", err)
	}
	snap.Category = normCat
	snap.Reason = textfmt.Clip(textfmt.OneLine(reason), 80)
	snap.Route = route
	if policy.Reviewed() {
		reviewCtx, reviewCancel := context.WithTimeout(ctx, policy.Timeout())
		reviewRaw, reviewErr := g.host.Complete(reviewCtx,
			prompts.RenderJSONOnly(system), input, 1024)
		reviewCancel()
		if reviewErr != nil {
			return fail("independent review failed", nil)
		}
		reviewedCategory, _, parseErr := inboxsend.StrictReplyPolicyClassifierOutput(reviewRaw)
		if parseErr != nil {
			return fail("invalid independent review JSON", parseErr)
		}
		reviewedNorm, _, resolveErr := policy.Resolve(reviewedCategory)
		if resolveErr != nil || reviewedCategory != reviewedNorm {
			return fail("invalid independent review category", resolveErr)
		}
		if reviewedNorm != normCat {
			return fail("independent review disagreed", nil)
		}
		snap.Reviewed = true
	}
	return snap, nil
}

// ---- Gate 1: Queue gate (before AI handling) ----

// replyPolicyVisibilityFailSnapshot builds a durable fail-closed snapshot when visibility authorization cannot be read.
func replyPolicyVisibilityFailSnapshot(policy record.ReplyPolicySpec, contentVersion string, err error) *record.InboxReplyPolicySnapshot {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == "" {
		msg = "visibility configuration unavailable"
	}
	return &record.InboxReplyPolicySnapshot{
		ContentVersion: contentVersion,
		PolicyRevision: policy.Revision(),
		At:             time.Now().UTC(),
		Category:       "unknown",
		Route:          assistantwire.ReplyRouteOwnerOnly,
		Error:          msg,
	}
}

// gateReplyPolicyQueue classifies open items eligible for AI handling (and already-queued items without a session)
// whose reply-policy snapshot is missing, errored, or stale for the current content version or policy revision.
// Called before escalateWithPolicy and startInboxAgents in handPass.
func (g *ReplyGates) GateQueue(ctx context.Context, policy record.ReplyPolicySpec, since time.Time, only ...source.Move) {
	if !policy.Enabled() {
		return
	}
	var among func(id, last string) bool
	if len(only) > 0 {
		among = func(id, last string) bool { return slices.Contains(only, source.NewMove(id, last)) }
	}
	var writes []*ledger.Write
	for _, j := range g.book.UnjudgedQueue(policy, since, among) {
		allowed, visibilityErr := g.host.ItemAllowed(ctx, j.Subject().ID())
		if visibilityErr == nil && !allowed {
			continue
		}
		var snap *record.InboxReplyPolicySnapshot
		if visibilityErr != nil {
			snap = replyPolicyVisibilityFailSnapshot(policy, j.Subject().ContentVersion(), visibilityErr)
		} else {
			snap, _ = g.classify(ctx, policy, j.Subject(), "")
		}
		if ctx.Err() != nil {
			return
		}
		if w := g.book.KeepQueueJudgement(j, snap); w != nil {
			writes = append(writes, w)
		}
	}
	g.book.SaveWrites(ctx, writes, "its reply policy classification")
}

// ---- Gate 2: Suggestion gate (when accepting an owner reply suggestion) ----

// gateReplyPolicySuggestion enforces inbox.reply_policy before accepting a reply suggestion (inbox_suggest /
// inbox_draft). Fails closed on any non-owner_draft category, unknown category, invalid route, classification
// failure/timeout, or stale snapshot.
func (g *ReplyGates) GateSuggestion(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, existing *record.InboxReplyPolicySnapshot, replyText string) (*record.InboxReplyPolicySnapshot, error) {
	if !policy.Enabled() {
		return nil, nil
	}
	if existing == nil && policy.Scoped() && item.Merged() {
		// A policy that newly applies through retained member text needs an item classification first; a generated-text
		// response must not silently double as authorization for content whose source scope just changed.
		return nil, record.ErrReplyPolicyMissingSnapshot
	}
	// If the incoming item already has a fresh non-error classification that disallows owner drafts, fail closed at once.
	if existing != nil && existing.Error == "" &&
		existing.ContentVersion == item.ContentVersion() && existing.PolicyRevision == policy.Revision() {
		if err := policy.AllowsOwnerDraft(existing, item.ContentVersion()); err != nil {
			return existing, err
		}
	}
	// Always classify the item together with the proposed reply text under the live policy so neither an unchecked
	// incoming item (e.g. handed-off or pre-policy session) nor an unsafe proposed reply can create an owner draft.
	snap, err := g.classify(ctx, policy, item, replyText)
	if err != nil {
		return snap, err
	}
	if err := policy.AllowsOwnerDraft(snap, item.ContentVersion()); err != nil {
		return snap, err
	}
	return snap, nil
}

// ---- Gate 3: Send gate (immediately before the confirmed sender call) ----

// gateReplyPolicySend performs Gate 3's final-text veto immediately before confirmation proceeds to sending.
// It classifies the actual final text (original or owner-edited) under the live policy and fails closed on any
// non-owner_draft route, unknown category, invalid route, error, or timeout.
func (g *ReplyGates) GateSend(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, finalText string) (*record.InboxReplyPolicySnapshot, error) {
	if !policy.Enabled() {
		return nil, nil
	}
	snap, err := g.classify(ctx, policy, item, finalText)
	if err != nil {
		return snap, err
	}
	if err := policy.AllowsOwnerDraft(snap, item.ContentVersion()); err != nil {
		return snap, err
	}
	return snap, nil
}
