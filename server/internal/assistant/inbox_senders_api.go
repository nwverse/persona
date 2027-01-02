package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings/standing"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/replyflow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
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
// Recaller settlement parity. Called under r.Once().mu from replyInboxDoFull.
// replyInboxSelectedSender prepares the decision in replyflow and performs the audited outward send here.
func (s *Service) replyInboxSelectedSender(ctx context.Context, r inboxReplyReq, sel *senders.Selection) (bool, error) {
	already, delivery, err := s.inbox.replyFlow.PrepareSelectedSender(ctx, r, sel)
	if err != nil || delivery == nil {
		return already, err
	}
	return s.deliverSelectedSender(ctx, r, delivery)
}

func (s *Service) deliverSelectedSender(ctx context.Context, r inboxReplyReq, d *replyflow.SelectedDelivery) (bool, error) {
	approval := d.Approval()
	if err := s.deliverInboxReply(ctx, r, func(dctx context.Context) error {
		already, sendErr := s.auditedOutboundMessage(dctx, d.Chosen().Connector, d.DispatchTarget(), d.AuditText(), r.SendID(), approval, func() (outboundSendSettlement, error) {
			// Detach from request cancellation once transport starts so audit
			// and idempotency state stay consistent with external delivery.
			sendCtx, sendCancel := context.WithTimeout(context.WithoutCancel(dctx), inboxOutboundSendWait)
			defer sendCancel()
			var out assistantwire.InboxOutboundSendResult
			if callErr := s.appCall(sendCtx, AppInbox, assistantwire.InboxOutboundSend, assistantwire.InboxOutboundSendParams{
				Connector:      d.Chosen().Connector,
				OptionKey:      d.Chosen().OptionKey,
				RequestKey:     r.SendID(),
				Channel:        d.Spec().Channel(),
				Target:         d.DispatchTarget(),
				ResolvedTarget: d.Chosen().ResolvedTarget,
				Text:           d.SendText(),
				Mentions:       d.Mentions(),
				ReplyTo:        d.SendReplyTo(),
				ReplyInThread:  d.Spec().InThread(),
				AccountScope:   approval.AccountScope,
				ChatScope:      d.Chosen().ChatScope,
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
	r.Once().SetClientID(r.SendID())
	return false, nil
}
