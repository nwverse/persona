// Package draft owns on-demand reply-draft generation and its publication as a reply suggestion. The model call,
// grounding, quote and policy checks, version fence and compose annotations run here; the assistant supplies the
// ledger, sorter, gates and the few model/style/compose facilities through Host.
//
//persona:layer application
package draft

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const modelWait = 2 * time.Minute

const purposeDraft = "inbox.draft"

func cloneReplyPolicyForSend(cfg *assistantwire.InboxReplyPolicyConfig) *assistantwire.InboxReplyPolicyConfig {
	return outboundvoice.CloneReplyPolicyConfig(cfg)
}

// Composers is the frozen-render bookkeeping the draft reports to.
type Composers interface {
	RecordFrozenRenderAborted(res *outboundcomposeadapt.FrozenPublishResult)
	RecordFrozenRendered(res *outboundcomposeadapt.FrozenPublishResult, renderedText string)
}

// Host supplies the assistant facts and side effects the generation cannot own.
type Host interface {
	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	CurrentGlobalSeq(ctx context.Context) (int64, error)
	MemoryContext(ctx context.Context, query string) []prompts.ExtensionContext
	Notes(ctx context.Context) string
	ModelComplete(ctx context.Context, purpose, system, input string, maxTokens int) (string, error)
	Hello(ctx context.Context) assistantwire.Hello
	Logf(format string, args ...any)
	DraftContextBundle(ctx context.Context, owner, language, instruction string, styleTarget ownerstyle.Target,
		snap inboxcontext.ItemSnapshot, vis *assistantwire.InboxVisibilityConfig) ([]prompts.ExtensionContext, []string, ownerstyle.Guidance, []string, *prompts.InboxDraftContext)
	RichSnapshot(it *record.InboxItem, chatID string) inboxcontext.ItemSnapshot
	ComposeMode(ctx context.Context) outboundcompose.Mode
	VoiceGateMode(ctx context.Context) proto.OutboundVoiceGateMode
	SnapshotShadow(it *record.InboxItem, owner string, from *SessionRef, version int, draft, ask string) outboundcomposeadapt.InboxShadowSnapshot
	EnforceCompose(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot) (outboundcomposeadapt.FrozenPublishResult, bool)
	ShadowCompose(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot)
	Composers() Composers
	// SaveHook returns the current test synchronization hook, if any.
	SaveHook() func()
}

// SessionRef is the session identity a compose snapshot may carry; generation passes none today.
type SessionRef = assistantwire.SessionRef

// Draft generates and publishes reply drafts over the ledger.
type Draft struct {
	book   *ledger.Book
	desk   *source.Desk
	sorter *assist.Sorter
	access *access.Access
	gates  *assist.ReplyGates
	host   Host
}

// New binds generation to the ledger, sorter, visibility boundary, policy gates and root facilities.
func New(book *ledger.Book, desk *source.Desk, sorter *assist.Sorter, boundary *access.Access, gates *assist.ReplyGates, host Host) *Draft {
	return &Draft{book: book, desk: desk, sorter: sorter, access: boundary, gates: gates, host: host}
}

// PolicyInit reads fresh policy configuration and classifies a legacy policy item.
func (d *Draft) PolicyInit(ctx context.Context, id string) (assistantwire.InboxConfig, record.ReplyPolicySpec, error) {
	cfg, err := d.host.FreshConfig(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, record.ReplyPolicySpec{}, record.ErrReplyPolicyDenied
	}
	if inboxsend.IsLegacyReplyPolicyConfig(cfg.ReplyPolicy) {
		if err := d.gates.ClassifyItem(ctx, cfg.ReplyPolicy, id); err != nil {
			return assistantwire.InboxConfig{}, record.ReplyPolicySpec{}, record.ErrReplyPolicyDenied
		}
	}
	return cfg, record.CompileReplyPolicy(cfg.ReplyPolicy), nil
}

type Authorization struct {
	before         []byte
	policy         *assistantwire.InboxReplyPolicyConfig
	policyState    []byte
	applied        bool
	instruction    string
	conversation   string
	textAuthorized bool
	textPolicy     *record.InboxReplyPolicySnapshot
	card           proto.ToneCardRef // the tone card the draft is written with (#28985)
	compose        *outboundcomposeadapt.FrozenPublishResult
	composeApplied bool
	composeMode    outboundcompose.Mode
	draftSeq       int64
	draftSeqKnown  bool
}

// draftReply writes a reply to an inbox item in the user's voice (optionally following their instruction).

// WithToneCard returns the authorization carrying tone card ref (tests use a fixed card).
func (a Authorization) WithToneCard(ref proto.ToneCardRef) Authorization { a.card = ref; return a }

// ToneCard is the tone card the generated draft was written with.
func (a Authorization) ToneCard() proto.ToneCardRef { return a.card }

// NewAuthorization binds a publication attempt to the item state and policy under which generation began.
func NewAuthorization(before []byte, policy *assistantwire.InboxReplyPolicyConfig, applied bool) Authorization {
	return Authorization{before: before, policy: policy, applied: applied}
}

func (d *Draft) Generate(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool, publishedVersion *int) (string, error) {
	hello := d.host.Hello(ctx)
	language := answerlang.Of(hello.Locale)
	composeMode := d.host.ComposeMode(ctx)
	initialCfg, policy, err := d.PolicyInit(ctx, id)
	if err != nil {
		return "", err
	}
	policyCfg := initialCfg.ReplyPolicy
	b := d.book
	first, ok := b.ItemCopy(id)
	if !ok {
		return "", ledger.ErrNoItem
	}
	allowed, err := d.access.ItemAllowed(ctx, &first)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", record.ErrCannotReply
	}
	preDraftSeq, preDraftSeqErr := d.host.CurrentGlobalSeq(ctx)
	current, ok := b.ItemCopy(id)
	if !ok {
		return "", ledger.ErrNoItem
	}
	it := &current
	var item prompts.InboxItem
	var styleTarget ownerstyle.Target
	var draftSnap inboxcontext.ItemSnapshot
	var authorization Authorization
	var policyItem record.ReplyPolicySubject
	var existingSnap *record.InboxReplyPolicySnapshot
	var composeSnapBase outboundcomposeadapt.InboxShadowSnapshot
	if expectedVersion > 0 {
		g := record.CurrentSuggestion(it)
		var gv int
		var gk string
		var handback bool
		if g != nil {
			gv, gk, handback = g.Version, g.Kind, g.Handback
		}
		v := inboxsend.CheckDraftVersion(inboxsend.NewDraftVersion(
			g != nil, gv, gk, handback, expectedVersion, false).WithHandbackAllowed())
		if v.Stale() {
			return "", record.ErrSuggestionStale
		}
	}
	authorization.before = record.StateOf(it)
	authorization.draftSeq, authorization.draftSeqKnown = preDraftSeq, preDraftSeqErr == nil
	authorization.composeMode = composeMode
	authorization.policy = cloneReplyPolicyForSend(policyCfg)
	authorization.policyState, _ = json.Marshal(policyCfg)
	authorization.applied = record.ReplyPolicyApplies(policyCfg, it)
	authorization.instruction = strings.TrimSpace(instruction)
	authorization.conversation = it.Context
	if authorization.applied {
		if strictVersion && expectedVersion <= 0 {
			// An old Workbench redraft cannot prove which suggestion it rewrites. Ordinary new drafts remain unversioned,
			// but a policy-scoped replacement must start from the exact current card rather than supersede a newer one.
			return "", record.ErrSuggestionStale
		}
		if inboxsend.IsLegacyReplyPolicyConfig(policyCfg) {
			if err := record.ReplyPolicySuggestionGate(it, record.SuggestReply, policyCfg); err != nil {
				return "", err
			}
		}
	}
	item = d.sorter.PromptItemIn(it, language)
	styleTarget = access.TargetLocked(d.desk, it)
	styleTarget.TargetLang = outboundvoice.InferTargetLang(it.Context, it.Summary, it.Title, instruction)
	draftSnap = d.host.RichSnapshot(it, styleTarget.KbChat)
	if policy.Enabled() {
		policyItem = record.ReplyPolicySubjectOf(it)
		existingSnap = record.CloneReplyPolicySnapshot(it.ReplyPolicy)
	}
	if composeMode == outboundcompose.ModeEnforce {
		legacySeq := 0
		if record.LegacySuggestion(it) != nil {
			legacySeq = 1
		}
		composeSnapBase = d.host.SnapshotShadow(it, hello.Owner, nil, max(it.SuggestSeq, legacySeq)+1, "draft", strings.TrimSpace(instruction))
	}
	if policy.Enabled() {
		if _, err := d.gates.GateSuggestion(ctx, policy, policyItem, existingSnap, instruction); err != nil {
			return "", record.ErrReplyPolicyBlocked
		}
	}
	trimmedInstruction := strings.TrimSpace(instruction)
	freshCfg, freshErr := d.host.FreshConfig(ctx)
	if freshErr != nil {
		return "", record.ErrReplyPolicyDenied
	}
	if _, ok := b.ItemCopy(id); !ok {
		return "", ledger.ErrNoItem
	}
	if source, allowed := b.ModelVisibilityFacts(it, freshCfg.Visibility); !allowed || !d.access.ProviderAllowed(freshCfg.Visibility, source) {
		d.access.Quarantine(ctx, freshCfg.Visibility)
		return "", record.ErrCannotReply
	}
	extContext, neverQuote, style, styleSamples, bg := d.host.DraftContextBundle(ctx, hello.Owner, language, trimmedInstruction, styleTarget, draftSnap, freshCfg.Visibility)
	authorization.card = style.Tone
	// About me as the user last edited it in the app, else the config file's (notes), as the main chat has it.
	draftInput := prompts.InboxDraft{Owner: hello.Owner, Notes: d.host.Notes(ctx), Language: language, Context: extContext, ToneCard: style.Card}
	input, memoryQuery := inboxcontext.RenderDraftInputWithStyle(&draftInput, item, bg, language, trimmedInstruction, styleSamples, style.Profile, ownerstyle.NewTag, ownerstyle.NewProfileTag)
	draftInput.Context = append(draftInput.Context, d.host.MemoryContext(ctx, memoryQuery)...) // memory_extension_source.go
	cctx, cancel := context.WithTimeout(ctx, modelWait)
	defer cancel()
	// A draft that repeats a sentence an extension marked never to quote (what it keeps about people: evaluations,
	// guesses) is written again once, told so; if that one repeats one too, there is no draft (extension_context.go).
	for {
		text, err := inboxcontext.CompleteOrFallbackDraft(ctx, trimmedInstruction, draftInput.Rewrite, func() (string, error) {
			return d.host.ModelComplete(cctx, purposeDraft, prompts.RenderInboxDraft(draftInput), input, 4096)
		}, ai.IsNotConfigured)
		if err != nil {
			return "", err
		}
		text = strings.TrimSpace(text)
		hit := inboxcontext.QuotesAny(text, neverQuote)
		if hit == "" {
			defer func() { d.host.Composers().RecordFrozenRenderAborted(authorization.compose) }()
			if composeMode == outboundcompose.ModeEnforce {
				if res, ran := d.host.EnforceCompose(cctx, composeSnapBase.WithDraft(text)); ran {
					if res.PendingActionID() != "" || res.EventID() != "" {
						authorization.compose = &res
					}
					if res.Composed() && strings.TrimSpace(res.FinalText()) != "" && res.FinalText() != text && inboxcontext.QuotesAny(res.FinalText(), neverQuote) == "" {
						text, authorization.composeApplied = res.FinalText(), true
					}
				}
			}
			if inboxsend.IsLegacyReplyPolicyConfig(authorization.policy) && authorization.applied && authorization.instruction != "" {
				// An instruction is owner-introduced text just like an edit on a suggestion card. Classify the generated
				// result with that instruction and the original conversation; the item's old category alone cannot authorize it.
				category, err := d.gates.ClassifyInput(cctx, authorization.policy, prompts.InboxReplyPolicyInput{
					Text: text, Original: authorization.conversation + "\n\nOwner draft instruction:\n" + authorization.instruction, Edit: true,
				})
				if err != nil || record.ReplyRoute(category, authorization.policy) != record.ReplyRouteOwnerDraft {
					return "", record.ErrReplyPolicyDenied
				}
				authorization.textAuthorized = true
			}
			liveCfg, liveErr := d.host.FreshConfig(cctx)
			if liveErr != nil {
				return "", record.ErrReplyPolicyDenied
			}
			if livePolicy := record.CompileReplyPolicy(liveCfg.ReplyPolicy); livePolicy.Enabled() {
				live, ok := b.ItemCopy(id)
				if !ok {
					return "", ledger.ErrNoItem
				}
				if _, allowed := b.ModelVisibilityFacts(&live, liveCfg.Visibility); !allowed {
					return "", record.ErrCannotReply
				}
				unchanged := bytes.Equal(authorization.before, record.StateOf(&live))
				currentApplies := livePolicy.AppliesTo(&live)
				liveCV := record.ReplyPolicyContentVersion(&live)
				// Compiled policies reject a transition before spending another classifier call. Legacy policies use the
				// raw-configuration comparison in finishOnDemandDraft, which also catches cross-schema transitions.
				policyChanged := policy.Enabled() && (authorization.applied != currentApplies ||
					authorization.applied && !reflect.DeepEqual(policyCfg, liveCfg.ReplyPolicy))
				if unchanged && (authorization.applied || currentApplies) && policyChanged {
					return "", record.ErrReplyPolicyBlocked
				}
				if policy.Enabled() && liveCV == policyItem.ContentVersion() {
					classifierItem := policyItem
					if instruction = strings.TrimSpace(instruction); instruction != "" {
						classifierItem = classifierItem.WithInstruction(&record.InboxChainEntry{Detail: instruction})
					}
					snap, err := d.gates.GateSend(ctx, policy, classifierItem, text)
					if err != nil {
						return "", record.ErrReplyPolicyBlocked
					}
					authorization.textPolicy = snap
				}
			}
			out, fErr := d.Finish(cctx, id, text, authorization, publishedVersion)
			if fErr == nil {
				d.host.Composers().RecordFrozenRendered(authorization.compose, out)
			}
			return out, fErr
		}
		if draftInput.Rewrite {
			d.host.Logf("inbox: draft for %s withheld: the rewrite still repeats a sentence an extension marked never to quote", id)
			return "", inboxsend.ErrDraftWithheld
		}
		d.host.Logf("inbox: draft for %s repeats a sentence an extension marked never to quote; writing it again", id)
		draftInput.Rewrite = true
	}
}

// sentDraft is the model's draft a reply sends: its message card's, else one POST /draft handed (ReplyDraft, #28305),
// with the tone card it was written with: a card's draft is the item's reply suggestion's while it is the same text.

func (d *Draft) Finish(ctx context.Context, id, text string, authorization Authorization, publishedVersion *int) (string, error) {
	cfg, err := d.host.FreshConfig(ctx)
	if err != nil {
		return "", record.ErrReplyPolicyDenied
	}
	b, l := d.book, d.book.UserLang()
	publish, _, publishedBy := inboxcontext.DraftPublish(ctx)
	name, owner := d.access.ExtensionName(publishedBy, l), d.host.Hello(ctx).Owner
	basis := ledger.NewDraftBasis(authorization.before, authorization.policy, authorization.applied, authorization.instruction != "", authorization.textAuthorized, authorization.textPolicy)
	for {
		was, ok := b.ItemCopy(id)
		if !ok {
			return "", ledger.ErrNoItem
		}
		g := &record.InboxSuggestion{Kind: record.SuggestReply, Text: text}
		g.SetDraftAttribution(publish, publishedBy, name)
		chain := inboxcontext.SuggestedReplyChainText(l, publishedBy, name)
		downgraded, hText, hNote, hLinks, coverage, reason, ungrounded := cardpolicy.EvaluateInboxReplyGrounding(l, was.Connector, was.Title, was.Preview, was.Context, text, authorization.instruction, nil)
		if downgraded {
			g.Text, g.Note, g.Links, g.Handback = hText, hNote, hLinks, true
			chain = i18n.T(l, "assistant-inbox_chain.suggested_handback")
		} else {
			g.ToneCard, g.DraftSeq, g.DraftSeqKnown = authorization.card, authorization.draftSeq, authorization.draftSeqKnown
			g.LintReport, g.TelemetryLintReport = outboundvoice.LintInboxReplyReports(d.host.VoiceGateMode(ctx), text, was.Context, authorization.instruction)
			if c := authorization.compose; c != nil {
				missing, dialect := c.EffectiveAnnotations(authorization.composeApplied)
				g.LintReport, g.Note = outboundvoice.AttachComposeInboxAnnotations(l, g.LintReport, "", authorization.composeApplied, text, c.BaselineText(), missing, dialect)
				g.ComposeAnnotated = authorization.composeApplied || missing || dialect
			}
		}
		p, err := b.OfferDraft(ctx, id, ledger.NewDraftOffer(g, was, basis, d.access.ProviderAllowed(cfg.Visibility, was.Source), publish, chain, textfmt.Clip(g.Text, 600)),
			ledger.NewReplyRules(cfg.ReplyPolicy, cfg.Visibility))
		if errors.Is(err, ledger.ErrDraftMoved) {
			continue // checked against text the item no longer has
		}
		if errors.Is(err, ledger.ErrDraftHidden) {
			d.access.Quarantine(ctx, cfg.Visibility)
			return "", record.ErrCannotReply
		}
		if downgraded {
			d.host.Logf("inbox: grounding_downgrade item=%s coverage=%s reason=%s ungrounded=%d", id, coverage, reason, ungrounded)
		}
		if errors.Is(err, ledger.ErrDraftUngrounded) {
			return "", inboxsend.ErrDraftUngrounded
		}
		if err != nil {
			return "", err
		}
		if p.Pending() {
			if hook := d.host.SaveHook(); hook != nil {
				hook()
			}
			if err := p.Commit(ctx); err != nil {
				return "", err
			}
			if authorization.composeMode == outboundcompose.ModeShadow {
				if snap := d.host.SnapshotShadow(&was, owner, nil, p.Version(), text, authorization.instruction); snap.Valid() {
					d.host.ShadowCompose(ctx, snap)
				}
			}
		}
		if v := p.Version(); v != 0 && publishedVersion != nil {
			*publishedVersion = v
		}
		return g.Text, nil
	}
}

// inboxReply is the per-item send coordinator. Its mutex and repeat/ledger state
// live in inboxsend.Lease (I2b); this alias keeps the root registry, request and
// white-box tests on one strongly typed coordinator without a second state model.
