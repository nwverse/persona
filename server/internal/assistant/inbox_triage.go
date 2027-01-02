package assistant

import (
	"context"
	"encoding/json"
	"time"

	"sync"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	inboxdraft "github.com/nwverse/persona/server/internal/assistant/inbox/assist/draft"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	inboxtriage "github.com/nwverse/persona/server/internal/assistant/inbox/assist/triage"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/replyflow"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// sentDraft is the model's draft a reply sends: its message card's, else one POST /draft handed (ReplyDraft, #28305),
// with the tone card it was written with: a card's draft is the item's reply suggestion's while it is the same text.
func (s *Service) sentDraft(ctx context.Context, id, card, text string) *outboundvoice.SentDraft {
	var body MessageCard
	if card != "" {
		if c, err := s.feedItem(ctx, card); err != nil || c == nil || c.Ref != id || json.Unmarshal(c.Body, &body) != nil {
			return nil
		}
	}
	return outboundvoice.ReplyDraft(card != "", body.Draft, s.inbox.ModelDrafts(id), text)
}

// inboxReply is the per-item send coordinator. Its mutex and repeat/ledger state
// live in inboxsend.Lease (I2b); this alias keeps the root registry, request and
// white-box tests on one strongly typed coordinator without a second state model.
type inboxReply = inboxsend.Lease

type inboxReplyReq = replyflow.Request

// replyInDoubt: the reply may have gone out though no answer said so: the link to the hub dropped while it was out,
// the time ran out, or the hub says a send under its id was cut off before (assistantwire.CodeAssistantInDoubt). The
// classification lives in inboxsend; this root helper keeps the many existing call sites and tests.
func replyInDoubt(err error) bool { return inboxsend.Doubt(err) }

// replyInboxFrom sends text as the user's reply to the item's source — in the Feishu chat, a document's comments, a
// Moments (company feed) post (the plugin that took Feishu over), a reply to the newest mail of the thread, a GitHub
// comment… (the hub sends it) — and files the item as done, unless something new came into it while the reply was
// out. clientID is the app's own id for the send (client_id): a retry of the same request is sent once; empty, one is
// derived from the item and the text. fromCard: it is "Send" on a message card (sendFromCard), which does not reply to an
// item filed since (record.ErrItemDone). Checked with the copy for the reply, so an item filed after sendFromCard
// looked is not answered and keeps its mark (#4871).
func (s *Service) replyInboxFrom(ctx context.Context, id, text, clientID string, fromCard bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxFromVersion(ctx, id, text, clientID, fromCard, 0, changes...)
}

// replyInboxFromVersion carries the suggestion version rendered on a Workbench card. Zero is an old unversioned card;
// it remains valid only outside reply-policy scope.
func (s *Service) replyInboxFromVersion(ctx context.Context, id, text, clientID string, fromCard bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, true, false, expectedVersion, changes...)
}

// replyInboxDo is replyInboxFrom; file false keeps the item open (a confirmed suggestion's reply: the event waits for
// the other side), a repeat of the reply still being answered as sent.
func (s *Service) replyInboxDo(ctx context.Context, id, text, clientID string, fromCard, file bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, nil, changes...)
}

// replyInboxDoMentions is replyInboxDo with explicit bound mentions forwarded to the connector.
func (s *Service) replyInboxDoMentions(ctx context.Context, id, text, clientID string, fromCard, file bool, mentions []connector.InboxMention, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, mentions, changes...)
}

// replyInboxDoMode adds the direct /reply route's waiting mode without changing the shared send-once path used by
// handed-off suggestions. followDirect is true only for POST /api/v1/inbox/{id}/reply.
func (s *Service) replyInboxDoMode(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
}

func (s *Service) replyInboxDoModeVersion(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	if out, rerouted, err := s.inbox.replyFlow.RouteLegacy(ctx, id, text, clientID, fromCard, followDirect, true, nil, nil, expectedVersion, changes); rerouted {
		return out, err
	}
	return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, changes...)
}

func (s *Service) replyInboxDoModeDirect(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, nil, changes...)
}

// replyMail answers the newest mail of the thread from the account that received it (the hub sends it).
func (s *Service) replyMail(ctx context.Context, r inboxReplyReq) (bool, error) {
	m := r.Item().Mail
	if m == nil || len(m.UIDs) == 0 {
		return false, record.ErrCannotReply
	}
	if s.inbox.replyFlow.Repeated(ctx, r, r.Text()) {
		return true, nil
	}
	var sent assistantwire.InboxSent
	err := s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		err := s.appCall(ctx, AppInbox, inboxReplyMail, map[string]any{"account_id": m.AccountID, "uid": m.UIDs[len(m.UIDs)-1],
			"mailbox": m.Mailbox, "text": r.Text(), "send_id": r.SendID(), "draft": inboxDraftSent(ctx),
			"outbound_event_id": outboundvoice.NewOutboundEventID(), "inbox_item_id": r.ID()}, &sent)
		noteOutboundReadback(ctx, sent.Already)
		return err
	})
	s.inboxSent(sent, r.SendID())
	// A hub "already" can be the first answer this manager got after an in-doubt send: this manager still writes the
	// resulting item state. Only the local repeat check above may skip that write.
	return false, err
}

// inboxPromptOwner keeps the legacy default while naming the owner in new prompt languages.
func inboxPromptOwner(hello Hello) string {
	return inboxcontext.PromptOwner(hello.Owner, answerLanguage(hello.Locale))
}

// WaitInbox waits for s's background grouping, triage, admission and settle passes started so far: a test that drives
// the Inbox from outside the package (InboxCollected) reads what they did after it.
func WaitInbox(s *Service) {
	s.inbox.grouping.wg.Wait() // the batches being related, which may sort and save items too
	s.inbox.triage.Wait()
	for _, pass := range []*sync.Mutex{&s.inbox.admitting, &s.inbox.settling} {
		pass.Lock()
		pass.Unlock() //nolint:staticcheck // waiting for the pass
	}
}

// triageMemoryKey carries one source batch through a background sorting pass; memory_extension_source.go reads it.
type triageMemoryKey struct{}

// triageHost binds the sorting pass to the assistant's settings, model and memory facts. The pass itself, its lock and
// the model verdict live in inbox/assist/triage; this type only adapts root facilities.
type triageHost struct {
	platform.Base
	s *Service
}

func (h triageHost) TriageSettings(ctx context.Context) ([]string, string, triagepace.Settings) {
	cfg := h.s.settings(ctx)
	return cfg.OwnerAliases, h.s.inboxConfig(ctx).Rules, cfg.InboxPaceSettings
}

func (h triageHost) ExtensionContext(ctx context.Context) ([]prompts.ExtensionContext, []string) {
	return h.s.inboxExtensionContext(ctx)
}

func (h triageHost) MemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	return h.s.inboxMemoryContext(ctx, query)
}

func (h triageHost) ModelJSON(ctx context.Context, purpose, system, input string, maxTokens int, out any) error {
	return h.s.inboxModelJSON(ctx, purpose, system, input, maxTokens, out)
}

func (h triageHost) FolderPass(ctx context.Context) { h.s.inboxOrganizer().FileFoldersSoon(ctx) }
func (h triageHost) HandInbox(ctx context.Context)  { h.s.handInbox(ctx) }

func (h triageHost) PassContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, triageMemoryKey{}, h.s.extensionMemoryBatch(ctx))
}

var _ inboxtriage.Host = triageHost{}

// draftHost adapts the assistant's model, style, compose and context facilities to inbox/assist/draft.
type draftHost struct{ s *Service }

func (h draftHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h draftHost) CurrentGlobalSeq(ctx context.Context) (int64, error) {
	return h.s.Durable().CurrentGlobalSeq(ctx)
}
func (h draftHost) MemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	return h.s.inboxMemoryContext(ctx, query)
}
func (h draftHost) Notes(ctx context.Context) string { return h.s.notes(ctx) }
func (h draftHost) ModelComplete(ctx context.Context, purpose, system, input string, maxTokens int) (string, error) {
	return h.s.inboxModelComplete(ctx, purpose, system, input, maxTokens)
}
func (h draftHost) Hello(ctx context.Context) assistantwire.Hello { return h.s.hello(ctx) }
func (h draftHost) Logf(format string, args ...any)               { h.s.logf(format, args...) }
func (h draftHost) DraftContextBundle(ctx context.Context, owner, language, instruction string, styleTarget ownerstyle.Target, snap inboxcontext.ItemSnapshot, vis *assistantwire.InboxVisibilityConfig) ([]prompts.ExtensionContext, []string, ownerstyle.Guidance, []string, *prompts.InboxDraftContext) {
	extContext, neverQuote := h.s.inboxExtensionContext(ctx)
	style := h.s.ownerstyle().GuidanceWithVisibility(ctx, styleTarget, vis)
	styleSamples := inboxcontext.FilterOwnerStyleSamples(style.Samples)
	bg := inboxDraftContext(ctx, h.s, snap, styleTarget, owner, language, instruction, h.s.location(ctx), time.Now(), false, len(styleSamples) == 0)
	return extContext, neverQuote, style, styleSamples, bg
}
func (h draftHost) RichSnapshot(it *record.InboxItem, chatID string) inboxcontext.ItemSnapshot {
	return h.s.inbox.richContextSnapshotLocked(it, chatID)
}
func (h draftHost) ComposeMode(ctx context.Context) outboundcompose.Mode {
	return outboundComposeMode(h.s, ctx)
}
func (h draftHost) VoiceGateMode(ctx context.Context) proto.OutboundVoiceGateMode {
	return outboundVoiceGateMode(h.s, ctx)
}
func (h draftHost) SnapshotShadow(it *record.InboxItem, owner string, from *SessionRef, version int, draft, ask string) outboundcomposeadapt.InboxShadowSnapshot {
	return h.s.snapshotInboxShadow(it, owner, from, version, draft, ask)
}
func (h draftHost) EnforceCompose(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot) (outboundcomposeadapt.FrozenPublishResult, bool) {
	return h.s.enforceComposeInboxReply(ctx, snap)
}
func (h draftHost) ShadowCompose(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot) {
	h.s.shadowComposeInboxReply(ctx, snap)
}
func (h draftHost) Composers() inboxdraft.Composers { return h.s.outboundComposers() }
func (h draftHost) SaveHook() func()                { return h.s.inbox.onDemandDraftSaveHook }

// draftReply writes a reply in the owner's voice (optionally following their instruction).
func (s *Service) draftReply(ctx context.Context, id, instruction string) (string, error) {
	return s.draftReplyVersion(ctx, id, instruction, 0)
}

// draftReplyVersion binds Workbench redraft generation to the suggestion version rendered on that card.
func (s *Service) draftReplyVersion(ctx context.Context, id, instruction string, expectedVersion int) (string, error) {
	return s.draftReplyVersionMode(ctx, id, instruction, expectedVersion, expectedVersion > 0, nil)
}

func (s *Service) draftReplyVersionMode(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool, publishedVersion *int) (string, error) {
	return s.inbox.drafts.Generate(ctx, id, instruction, expectedVersion, strictVersion, publishedVersion)
}

func (s *Service) finishOnDemandDraft(ctx context.Context, id, text string, authorization inboxdraft.Authorization, publishedVersion *int) (string, error) {
	return s.inbox.drafts.Finish(ctx, id, text, authorization, publishedVersion)
}

// inboxDraftPolicyInit is the handoff flow's entry to the same fresh-policy initialization drafts use.
func inboxDraftPolicyInit(s *Service, ctx context.Context, id string) (assistantwire.InboxConfig, record.ReplyPolicySpec, error) {
	return s.inbox.drafts.PolicyInit(ctx, id)
}

// inboxDraftContextBundle is the handoff flow's entry to the draft context assembly.
func inboxDraftContextBundle(s *Service, ctx context.Context, owner, language, instruction string, styleTarget ownerstyle.Target, snap inboxcontext.ItemSnapshot, vis *assistantwire.InboxVisibilityConfig) ([]prompts.ExtensionContext, []string, ownerstyle.Guidance, []string, *prompts.InboxDraftContext) {
	return draftHost{s}.DraftContextBundle(ctx, owner, language, instruction, styleTarget, snap, vis)
}

// replyFlowHost adapts transport sends and the post-send effects to inbox/replyflow.
type replyFlowHost struct {
	platform.Base
	s *Service
}

func (h replyFlowHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h replyFlowHost) Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	return h.s.inboxAccess().Providers(cfg)
}
func (h replyFlowHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h replyFlowHost) TellSoon(ctx context.Context, r ledger.Ref)  { h.s.tellSoon(ctx, r) }
func (h replyFlowHost) MarkCardsSent(ctx context.Context, id string, at time.Time, text string) {
	h.s.markCardsSent(ctx, id, at, text, true)
}
func (h replyFlowHost) SettleTodos(ctx context.Context, id string) {
	settleInboxSpawnedTodos(ctx, h.s, id, inboxcontext.TriggerReplied)
}
func (h replyFlowHost) SendSelected(ctx context.Context, r replyflow.Request, sel *senders.Selection) (bool, error) {
	return h.s.replyInboxSelectedSender(ctx, r, sel)
}
func (h replyFlowHost) SendMigrated(ctx context.Context, r replyflow.Request) (bool, error) {
	return h.s.replyMigrated(ctx, r)
}
func (h replyFlowHost) SendConnector(ctx context.Context, r replyflow.Request) (bool, error) {
	return h.s.replyConnectorItem(ctx, r)
}
func (h replyFlowHost) SendMail(ctx context.Context, r replyflow.Request) (bool, error) {
	return h.s.replyMail(ctx, r)
}

func (s *Service) replyInboxDoFull(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, mentions []connector.InboxMention, changes ...DocChange) (record.InboxItem, error) {
	return s.inbox.replyFlow.Do(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, mentions, changes...)
}

func (h replyFlowHost) DirectSendState(ctx context.Context, sendID string) (string, error) {
	return h.s.userDirectSendState(ctx, sendID)
}
func (h replyFlowHost) SendFacts(ctx context.Context, chat record.TargetKey, since int64) ([]approvaldurable.SendFact, []approvaldurable.TargetKey) {
	return h.s.Durable().QueryConfirmSendFacts(ctx, chat, since)
}
func (h replyFlowHost) SendConfirmedMail(ctx context.Context, id, text, clientID string, changes []DocChange, uid *uint32, version *string) (record.InboxItem, error) {
	return h.s.replyInboxCheckedDo(ctx, id, text, clientID, false, false, uid, version, changes...)
}
func (h replyFlowHost) SendConfirmedMentions(ctx context.Context, id, text, clientID string, mentions []connector.InboxMention, changes []DocChange) (record.InboxItem, error) {
	return h.s.replyInboxDoMentions(ctx, id, text, clientID, false, false, mentions, changes...)
}
func (h replyFlowHost) HandoffNote(ctx context.Context, id, title string, to SessionRef, note record.InboxNote) {
	h.s.tellHandoff(ctx, id, title, to, note)
}

func (h replyFlowHost) ActSuggestion(ctx context.Context, id string, version int, text, clientID string, changes []DocChange, sender proto.SenderKey, full bool) (record.InboxItem, error) {
	return h.s.actOnSuggestion(ctx, id, suggestionReq{Version: version, Action: suggestConfirm, Text: &text, ClientID: clientID, Changes: &changes, SelectedSender: sender}, full)
}

func (h replyFlowHost) ToneCardFor(text string, card proto.ToneCardRef) proto.ToneCardRef {
	return h.s.ownerstyle().ToneCardFor(text, card)
}
func (h replyFlowHost) SentDraft(ctx context.Context) *outboundvoice.SentDraft {
	d, _ := ctx.Value(sentDraftKey{}).(*outboundvoice.SentDraft)
	return d
}
