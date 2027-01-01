package replyflow

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SelectedDelivery is the frozen transport and approval payload the root's audited outbound adapter sends.
type SelectedDelivery struct {
	chosen         assistantwire.InboxOutboundOption
	spec           record.ReplyDestination
	dispatchTarget string
	sendText       string
	auditText      string
	sendReplyTo    string
	mentions       []connectorwire.OutboundMention
	approval       approvaldurable.OutboundApproval
}

func (d *SelectedDelivery) Chosen() assistantwire.InboxOutboundOption  { return d.chosen }
func (d *SelectedDelivery) Spec() record.ReplyDestination              { return d.spec }
func (d *SelectedDelivery) DispatchTarget() string                     { return d.dispatchTarget }
func (d *SelectedDelivery) SendText() string                           { return d.sendText }
func (d *SelectedDelivery) AuditText() string                          { return d.auditText }
func (d *SelectedDelivery) SendReplyTo() string                        { return d.sendReplyTo }
func (d *SelectedDelivery) Mentions() []connectorwire.OutboundMention  { return d.mentions }
func (d *SelectedDelivery) Approval() approvaldurable.OutboundApproval { return d.approval }

func (f *Flow) PrepareSelectedSender(ctx context.Context, r Request, sel *senders.Selection) (bool, *SelectedDelivery, error) {
	if len(r.Changes()) > 0 {
		return false, nil, record.ErrInvalidSender
	}
	inboxCfg, cfgErr := f.host.FreshConfig(ctx)
	if cfgErr != nil {
		return false, nil, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	}
	was, err := f.book.ReplyEvidence(r.ID(), inboxCfg.Visibility)
	if err != nil {
		return false, nil, err
	}
	liveCopy := was.Source()
	machine, session := was.Conversation()
	var draft, handed string // draft: the model's text the owner saw, against which the sent text tells an edit; handed: a draft the reply box was handed (#28305)
	var lintReport *proto.VoiceLintReport
	var card proto.ToneCardRef               // the tone card the model's text was written with (#28985)
	confirmation, _ := ConfirmationFrom(ctx) // a confirmation sends its suggestion as its attempt froze it:
	var confirmed *record.InboxSuggestionAttempt
	if confirmation != nil {
		confirmed = confirmation.Attempt()
	}
	confirmedOrEmpty := cmp.Or(confirmed, &record.InboxSuggestionAttempt{})
	frozen := confirmedOrEmpty.Proposal // a later one of the same text may carry another card
	approvedPayloadHash, approvedTransportHash := confirmedOrEmpty.Approved()
	draftPayloadHash, unresolvedEntityCount := confirmedOrEmpty.DraftSummary()
	sendText, auditText, wireMentions, rendererVersion, hasFrozenTransport := confirmedOrEmpty.FrozenTransport()
	switch sent := f.host.SentDraft(ctx); sel.Surface() {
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
			handed, card = outboundvoice.MadeFrom(was.Drafts(), r.Text()).TextCard()
		}
		draft = handed
	}
	replied, open := was.State()
	repeated := !SendOnly(ctx) && r.Once().Repeated(r.SendID(), replied, open)

	if was.Hidden() {
		return false, nil, record.ErrCannotReply
	}
	spec, ok := f.book.ReplyDestination(&liveCopy)
	if !ok {
		return false, nil, record.ErrInvalidSender
	}
	if _, destination, resolved := sel.Resolved(); resolved && spec != destination {
		return false, nil, record.ErrSuggestionStale
	}
	if repeated {
		return true, nil, nil
	}

	// Check existing persistent send receipt BEFORE running live prepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" if the selected sender later became unavailable.
	prevState, stateErr := f.host.DirectSendState(ctx, r.SendID())
	if stateErr != nil {
		return false, nil, record.ErrReplyUnrecorded()
	}
	switch prevState {
	case db.SendStateDelivered:
		// Return already=false so replyInboxDoFull still converges archival
		// (noteSent / it.done / saveReplied) after a crash between send
		// settlement and item archival; subsequent retries hit r.Once().repeated.
		r.Once().SetClientID(r.SendID())
		return false, nil, nil
	case "":
	default:
		return false, nil, record.ErrReplyInDoubt()
	}

	var msg outboundtext.Message
	if !hasFrozenTransport {
		var err error
		msg, wireMentions, err = outboundtext.PrepareInboxOutboundPayload(r.Text(), r.Mentions())
		if err != nil {
			return false, nil, record.ErrInvalidSender
		}
	}
	frozenOption, _, hasResolved := sel.Resolved()
	var chosen assistantwire.InboxOutboundOption
	if hasResolved {
		chosen = *frozenOption
		if spec.InThread() && chosen.Connector != spec.Channel() {
			return false, nil, record.ErrInvalidSender
		}
		if expected := senders.Expected(ctx); expected != "" && string(chosen.Identity) != expected {
			return false, nil, f.senderChanged
		}
	} else {
		var err error
		prepared, err := f.senders.Resolve(ctx, spec, r.Text(), wireMentions, sel.Key(), senders.Expected(ctx))
		if err != nil {
			return false, nil, err
		}
		chosen = prepared
	}

	if !hasFrozenTransport {
		var err error
		sendText, err = outboundtext.InboxSendText(msg, chosen)
		if err != nil {
			return false, nil, record.ErrInvalidSender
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
		InboxItemID:           r.ID(),
		SuggestionVersion:     confirmedOrEmpty.Version,
		ReplyTo:               sendReplyTo,
		ReplyInThread:         spec.InThread(),
		LintReport:            lintReport,
		EditedFrom:            outboundvoice.EditedDraft(draft, r.Text()),
		Draft:                 outboundvoice.HandedDraftSent(handed, r.Text(), auditText),
		ToneCard:              f.host.ToneCardFor(r.Text(), card), // a tone adaptation's text names its card
		DraftPayloadHash:      draftPayloadHash,
		ApprovedPayloadHash:   approvedPayloadHash,
		UnresolvedEntityCount: unresolvedEntityCount,
	}
	if confirmed != nil {
		sentHash := record.DispatchPayloadHash(&liveCopy, sel.Key(), r.Text(), r.Mentions(), r.Changes())
		if err := outboundvoice.VerifyApprovedPayloadHash(approvedPayloadHash, sentHash); err != nil {
			return false, nil, err
		}
		if _, _, resolved := sel.Resolved(); resolved || hasFrozenTransport || approvedTransportHash != "" {
			sentTransportHash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, spec.Channel(), dispatchTarget, chosen.ResolvedTarget, sendReplyTo, spec.InThread(), sendText, wireMentions, rendererVersion)
			if err := outboundvoice.VerifyApprovedPayloadHash(approvedTransportHash, sentTransportHash); err != nil {
				return false, nil, err
			}
			approval.RendererVersion = rendererVersion
			approval.ApprovedPayloadHash = approvedTransportHash
			approval.SentPayloadHash = sentTransportHash
		} else {
			approval.SentPayloadHash = sentHash
		}
	}
	return false, &SelectedDelivery{
		chosen: chosen, spec: spec, dispatchTarget: dispatchTarget, sendText: sendText, auditText: auditText,
		sendReplyTo: sendReplyTo, mentions: wireMentions, approval: approval,
	}, nil
}
