package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const inboxOutboundSendWait = 45 * time.Second

// inboxSenders is the sender-selection owner over the same ledger.
func (s *Service) inboxSenders() *senders.Senders {
	return senders.New(s.inbox.Book, senderHost{s})
}

func (s *Service) inboxSendersRoutes() {
	s.inboxSenders().Routes(s.handle, errAnswerOnly, errInboxUnavailable)
}

type senderHost struct{ s *Service }

func (h senderHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h senderHost) Up(w http.ResponseWriter, r *http.Request) bool { return h.s.inboxUp(w, r) }
func (h senderHost) Logf(format string, args ...any)                { h.s.logf(format, args...) }
func (h senderHost) Lang(ctx context.Context) i18n.Lang             { return h.s.lang(ctx) }
func (h senderHost) StoredItem(ctx context.Context, id string) (record.InboxItem, bool, error) {
	return h.s.inboxOrganizer().StoredItem(ctx, id)
}
func (h senderHost) Prepare(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, ownerIdentity string) ([]assistantwire.InboxOutboundOption, error) {
	return h.s.prepareInboxOutboundOptions(ctx, spec, text, mentions, ownerIdentity)
}
func (h senderHost) SenderChangedError() error { return errInboxSenderChanged }
func (h senderHost) Identity(ctx context.Context) (string, error) {
	return standing.Identity(ctx, h.s)
}

func (s *Service) prepareInboxOutboundOptions(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, ownerIdentity string) ([]assistantwire.InboxOutboundOption, error) {
	res, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{
		Channel:         spec.Channel(),
		Target:          spec.Target(),
		Text:            text,
		Mentions:        mentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         spec.ReplyTo(),
		ReplyInThread:   spec.InThread(),
		SourceAccount:   spec.SourceAccount(),
	})
	if err != nil {
		return nil, err
	}
	return res.Options, nil
}

// replyInboxSelectedSender dispatches an inbox reply or confirmed suggestion
// strictly through InboxOutboundSend to the owner-chosen sender option, with
// live whitelist verification, zero cross-connector fallback, and SentAsUser +
// Recaller settlement parity. Called under r.once.mu from replyInboxDoFull.
func (s *Service) replyInboxSelectedSender(ctx context.Context, r inboxReplyReq, sel *senders.Selection) (bool, error) {
	if len(r.changes) > 0 {
		return false, record.ErrInvalidSender
	}
	inboxCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return false, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	}
	was, err := s.inbox.ReplyEvidence(r.id, inboxCfg.Visibility)
	if err != nil {
		return false, err
	}
	liveCopy := was.Source()
	machine, session := was.Conversation()
	var draft, handed string // draft: the model's text the owner saw, against which the sent text tells an edit; handed: a draft the reply box was handed (#28305)
	var lintReport *proto.VoiceLintReport
	var card proto.ToneCardRef                                                 // the tone card the model's text was written with (#28985)
	confirmation, _ := ctx.Value(suggestionReplyOnly{}).(*ledger.Confirmation) // a confirmation sends its suggestion as its attempt froze it:
	var confirmed *record.InboxSuggestionAttempt
	if confirmation != nil {
		confirmed = confirmation.Attempt()
	}
	confirmedOrEmpty := cmp.Or(confirmed, &record.InboxSuggestionAttempt{})
	frozen := confirmedOrEmpty.Proposal // a later one of the same text may carry another card
	approvedPayloadHash, approvedTransportHash := confirmedOrEmpty.Approved()
	draftPayloadHash, unresolvedEntityCount := confirmedOrEmpty.DraftSummary()
	sendText, auditText, wireMentions, rendererVersion, hasFrozenTransport := confirmedOrEmpty.FrozenTransport()
	switch sent, _ := ctx.Value(sentDraftKey{}).(*outboundvoice.SentDraft); sel.Surface() {
	case senders.SurfaceSuggestion, senders.SurfaceHandoff: // a handoff card's is its conversation's suggestion
		if g := cmp.Or(frozen, was.Suggestion()); g != nil {
			lintReport, draft, card = outboundvoice.TelemetryLintReportForCard(g.TelemetryLintReport, g.LintReport, g.ComposeAnnotated), g.Text, g.ToneCard
		}
	case senders.SurfaceTaskDraft:
		draft, card = sent.Text(), sent.Card() // the message card's (sentDraft)
	case senders.SurfaceReply: // a confirmed suggestion names its draft; else only enough shared text says one was used
		if frozen != nil {
			handed, card = frozen.Text, frozen.ToneCard
		} else {
			handed, card = outboundvoice.MadeFrom(was.Drafts(), r.text).TextCard()
		}
		draft = handed
	}
	replied, open := was.State()
	repeated := !suggestionSendOnly(ctx) && r.once.Repeated(r.sendID, replied, open)

	if was.Hidden() {
		return false, record.ErrCannotReply
	}
	spec, ok := s.inbox.ReplyDestination(&liveCopy)
	if !ok {
		return false, record.ErrInvalidSender
	}
	if _, destination, resolved := sel.Resolved(); resolved && spec != destination {
		return false, record.ErrSuggestionStale
	}
	if repeated {
		return true, nil
	}

	// Check existing persistent send receipt BEFORE running live prepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" if the selected sender later became unavailable.
	prevState, stateErr := s.userDirectSendState(ctx, r.sendID)
	if stateErr != nil {
		return false, record.ErrReplyUnrecorded()
	}
	switch prevState {
	case db.SendStateDelivered:
		// Return already=false so replyInboxDoFull still converges archival
		// (noteSent / it.done / saveReplied) after a crash between send
		// settlement and item archival; subsequent retries hit r.once.repeated.
		r.once.SetClientID(r.sendID)
		return false, nil
	case "":
	default:
		return false, record.ErrReplyInDoubt()
	}

	var msg outboundtext.Message
	if !hasFrozenTransport {
		var err error
		msg, wireMentions, err = outboundtext.PrepareInboxOutboundPayload(r.text, r.mentions)
		if err != nil {
			return false, record.ErrInvalidSender
		}
	}
	frozenOption, _, hasResolved := sel.Resolved()
	var chosen assistantwire.InboxOutboundOption
	if hasResolved {
		chosen = *frozenOption
		if spec.InThread() && chosen.Connector != spec.Channel() {
			return false, record.ErrInvalidSender
		}
		if expected := senders.Expected(ctx); expected != "" && string(chosen.Identity) != expected {
			return false, errInboxSenderChanged
		}
	} else {
		var err error
		prepared, err := s.inboxSenders().Resolve(ctx, spec, r.text, wireMentions, sel.Key(), senders.Expected(ctx))
		if err != nil {
			return false, err
		}
		chosen = prepared
	}

	if !hasFrozenTransport {
		var err error
		sendText, err = outboundtext.InboxSendText(msg, chosen)
		if err != nil {
			return false, record.ErrInvalidSender
		}
		auditText = sendText
	}
	dispatchTarget := cmp.Or(chosen.DispatchTarget, spec.Target())
	surface := sel.Surface()
	if surface == "" {
		surface = senders.SurfaceReply
	}
	sendReplyTo := spec.ReplyTo()
	if chosen.Connector != spec.Channel() {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in extmgr if ever reached.
		sendReplyTo = ""
	}
	accountScope := approvaldurable.ResolveOptionAccountScope(spec.SourceAccount(), chosen.OptionKey)
	targetKind, _ := connectorwire.TargetKindFromChatScope(chosen.ChatScope)
	approval := approvaldurable.OutboundApproval{
		EventID:               outboundvoice.NewOutboundEventID(),
		Kind:                  "user_direct",
		Surface:               surface,
		Scenario:              "inbox_reply",
		Identity:              string(chosen.Identity),
		Machine:               machine,
		Session:               session,
		Thread:                spec.Thread(),
		SelectedSender:        string(chosen.Key),
		AccountScope:          accountScope,
		TargetKind:            targetKind,
		ResolvedTarget:        chosen.ResolvedTarget,
		InboxItemID:           r.id,
		SuggestionVersion:     confirmedOrEmpty.Version,
		ReplyTo:               sendReplyTo,
		ReplyInThread:         spec.InThread(),
		LintReport:            lintReport,
		EditedFrom:            outboundvoice.EditedDraft(draft, r.text),
		Draft:                 outboundvoice.HandedDraftSent(handed, r.text, auditText),
		ToneCard:              s.ownerstyle().ToneCardFor(r.text, card), // a tone adaptation's text names its card
		DraftPayloadHash:      draftPayloadHash,
		ApprovedPayloadHash:   approvedPayloadHash,
		UnresolvedEntityCount: unresolvedEntityCount,
	}
	if confirmed != nil {
		sentHash := record.DispatchPayloadHash(&liveCopy, sel.Key(), r.text, r.mentions, r.changes)
		if err := outboundvoice.VerifyApprovedPayloadHash(approvedPayloadHash, sentHash); err != nil {
			return false, err
		}
		if _, _, resolved := sel.Resolved(); resolved || hasFrozenTransport || approvedTransportHash != "" {
			sentTransportHash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, spec.Channel(), dispatchTarget, chosen.ResolvedTarget, sendReplyTo, spec.InThread(), sendText, wireMentions, rendererVersion)
			if err := outboundvoice.VerifyApprovedPayloadHash(approvedTransportHash, sentTransportHash); err != nil {
				return false, err
			}
			approval.RendererVersion = rendererVersion
			approval.ApprovedPayloadHash = approvedTransportHash
			approval.SentPayloadHash = sentTransportHash
		} else {
			approval.SentPayloadHash = sentHash
		}
	}
	if err := s.deliverInboxReply(ctx, r, func(dctx context.Context) error {
		already, sendErr := s.auditedOutboundMessage(dctx, chosen.Connector, dispatchTarget, auditText, r.sendID, approval, func() (outboundSendSettlement, error) {
			// Detach from request cancellation once transport starts so audit
			// and idempotency state stay consistent with external delivery.
			sendCtx, sendCancel := context.WithTimeout(context.WithoutCancel(dctx), inboxOutboundSendWait)
			defer sendCancel()
			var out assistantwire.InboxOutboundSendResult
			if callErr := s.appCall(sendCtx, AppInbox, assistantwire.InboxOutboundSend, assistantwire.InboxOutboundSendParams{
				Connector:      chosen.Connector,
				OptionKey:      chosen.OptionKey,
				RequestKey:     r.sendID,
				Channel:        spec.Channel(),
				Target:         dispatchTarget,
				ResolvedTarget: chosen.ResolvedTarget,
				Text:           sendText,
				Mentions:       wireMentions,
				ReplyTo:        sendReplyTo,
				ReplyInThread:  spec.InThread(),
				AccountScope:   approval.AccountScope,
				ChatScope:      chosen.ChatScope,
			}, &out); callErr != nil {
				return outboundSendSettlement{}, record.ErrReplyInDoubt()
			}
			settled, failedMsg, uncertain := approvaldurable.MapInboxOutboundSendResult(out)
			res := outboundSendSettlement{already: settled.Already(), messageRef: settled.MessageRef(), recallAction: settled.RecallAction(), target: settled.Target(), auditOutcome: settled.AuditOutcome(), releaseSendClaim: settled.ReleaseSendClaim()}
			if failedMsg != "" {
				return res, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: failedMsg}
			}
			if uncertain {
				return outboundSendSettlement{}, record.ErrReplyInDoubt()
			}
			return res, nil
		})
		if errors.Is(sendErr, errOutboundAuditUnrecorded) {
			return record.ErrReplyUnrecorded()
		}
		noteOutboundReadback(dctx, already)
		return sendErr
	}); err != nil {
		return false, err
	}
	r.once.SetClientID(r.sendID)
	return false, nil
}
