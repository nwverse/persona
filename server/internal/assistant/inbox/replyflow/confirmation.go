package replyflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func (f *Flow) ConfirmReply(ctx context.Context, id string, answer ledger.Response, in ConfirmRequest, judged *record.InboxReplyPolicySnapshot, judgeErr error) (record.InboxItem, bool, error) {
	clientID := inboxcontext.SuggestionConfirmClientID(in.ClientID(), id, in.Version(), in.AcknowledgeTarget(), validClientID, NamedClientID)
	approved := in.SelectedSender()
	existing := senders.FromContext(ctx)
	if approved == "" && existing != nil {
		approved = existing.Key()
	}
	c, out, err := f.book.ConfirmReply(ctx, id, answer, ledger.NewReplyRequest(clientID, in.Changes(), in.SelectedSender(), approved))
	if c == nil {
		return out, err != nil, err
	}
	if subject, ask := c.Subject(); ask && err == nil {
		if judged == nil && judgeErr == nil {
			judged, judgeErr = f.gates.GateSend(ctx, c.Policy(), subject, c.Text())
		}
		fresh, freshErr := f.host.FreshConfig(ctx)
		out, err = c.Authorize(ctx, judged, judgeErr, ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility), freshErr)
	}
	var sender *senders.Selection
	if to, chosen := c.Destination(); chosen && err == nil {
		var transport *record.ReplyTransport
		if sender, transport, err = f.PrepareSelected(ctx, c, to, in.SelectedSender()); err != nil {
			return c.Listed(), true, err
		}
		out, err = c.SendAs(ctx, transport)
	}
	if chat, since, look := c.Chat(); look && err == nil {
		facts, peers := f.host.SendFacts(ctx, chat, since)
		out, err = c.SentSince(ctx, record.NewSendFacts(facts, peers, f.book.TargetKey))
	}
	if err != nil {
		if c.Refused() {
			out, err = f.Settle(ctx, c, err)
		}
		return out, true, err
	}
	fresh, err := f.host.FreshConfig(ctx)
	if err != nil {
		err = &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	} else if err = c.StillAllowed(ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility)); err == nil {
		err = f.SendConfirmed(ctx, c, sender, existing, fresh.ReplyPolicy)
	}
	out, err = f.Settle(ctx, c, err)
	return out, true, err
}

// prepareSelectedReply renders the reply as the chosen sender puts it out. The transport is nil when that send was
// delivered before: only the item is still to be settled.

func (f *Flow) PrepareSelected(ctx context.Context, c *ledger.Confirmation, to record.ReplyDestination, key proto.SenderKey) (*senders.Selection, *record.ReplyTransport, error) {
	state, err := f.host.DirectSendState(ctx, ReplySendID(c.ID(), c.Text(), c.ClientID(), nil, c.Mentions()...))
	switch {
	case err != nil:
		return nil, nil, record.ErrReplyUnrecorded()
	case state == db.SendStateDelivered:
		return senders.NewSelection(key), nil, nil
	case state != "":
		return nil, nil, record.ErrReplyInDoubt()
	}
	msg, mentions, err := outboundtext.PrepareInboxOutboundPayload(c.Text(), c.Mentions())
	if err != nil {
		return nil, nil, record.ErrInvalidSender
	}
	chosen, err := f.senders.Resolve(ctx, to, c.Text(), mentions, key, senders.Expected(ctx))
	if err != nil {
		return nil, nil, err
	}
	send, err := outboundtext.InboxSendText(msg, chosen)
	if err != nil {
		return nil, nil, record.ErrInvalidSender
	}
	replyTo := to.ReplyTo()
	if chosen.Connector != to.Channel() {
		replyTo = ""
	}
	hash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, to.Channel(), cmp.Or(chosen.DispatchTarget, to.Target()), chosen.ResolvedTarget, replyTo, to.InThread(), send, mentions, visiblewrite.RendererVersionV1)
	return senders.NewResolvedSelection(key, to, chosen), record.NewReplyTransport(hash, send, send, mentions), nil
}

// sendConfirmedReply sends the stored attempt through the shared reply path, which leaves the item to the settlement.

func (f *Flow) SendConfirmed(ctx context.Context, c *ledger.Confirmation, sender, existing *senders.Selection, policy *assistantwire.InboxReplyPolicyConfig) error {
	a := c.Attempt()
	ctx = WithConfirmation(ctx, c)
	ctx = WithPolicyBeforeSend(ctx, outboundvoice.CloneReplyPolicyConfig(policy))
	if sender != nil {
		surface := senders.SurfaceSuggestion
		if a.Conversation != nil {
			surface = senders.SurfaceHandoff
		} else if existing != nil && existing.Surface() != "" {
			surface = existing.Surface()
		}
		if frozen, destination, resolved := sender.Resolved(); resolved {
			ctx = senders.WithResolved(ctx, sender.Key(), surface, destination, *frozen)
		} else {
			ctx = senders.WithSelection(ctx, sender.Key(), surface)
		}
	}
	id := c.ID()
	if target := a.Proposal.MailTarget; target != nil {
		_, err := f.host.SendConfirmedMail(ctx, id, a.Text, a.ClientID, a.Proposal.Changes, &target.UID, &target.Version)
		return err
	}
	if c.Fixed() { // a suggestion stored before mail ones named their message: never guess what its text answered
		return record.ErrMailReplyTargetChanged
	}
	_, err := f.host.SendConfirmedMentions(ctx, id, a.Text, a.ClientID, a.Mentions, a.Proposal.Changes)
	return err
}

// settleSuggestionReply settles the attempt with what its send answered, and does what follows from a reply that went
// out.

func (f *Flow) Settle(ctx context.Context, c *ledger.Confirmation, err error) (record.InboxItem, error) {
	outcome := inboxsend.FinishOutcome(err, inboxsend.NewOutcomeSentinels(
		record.ErrSuggestionStale, record.ErrReplyTargetChanged, record.ErrMailReplyTargetChanged, record.ErrReplyPolicyBlocked,
		record.ErrCannotReply, record.ErrInvalidSender, f.senderChanged, outboundvoice.ErrApprovedTextMismatch),
		func(code string) (inboxsend.Failure, bool) { f, ok := f.failures[code]; return f, ok })
	retryAfter := 0
	// Retry-After is only decoded for a coded RPC failure, exactly as the table branch did.
	if outcome.Status() == inboxsend.AttemptFailed {
		var re *rpc.Error
		if errors.As(err, &re) {
			if _, coded := f.failures[re.Code]; coded {
				var data struct {
					RetryAfter int `json:"retry_after"`
				}
				if json.Unmarshal(re.Data, &data) == nil && data.RetryAfter > 0 {
					retryAfter = data.RetryAfter
				}
			}
		}
	}
	if outcome.Status() == inboxsend.AttemptUnknown {
		// An in-doubt/unclassified send is reported as the typed assistant_in_doubt error.
		err = record.ErrReplyInDoubt()
	}
	now, loc := time.Now().UTC(), f.host.Location(ctx)
	settled := c.Settle(ctx, ledger.NewReplyOutcome(outcome.Status(), outcome.Code(), outcome.Retryable(), retryAfter), now, loc)
	if settled.Applied() && err == nil {
		a, id := c.Attempt(), c.ID()
		f.host.MarkCardsSent(ctx, id, now, a.Text)
		if note := settled.HandoffNote(); note != nil {
			f.host.HandoffNote(ctx, id, textfmt.Clip(textfmt.OneLine(settled.Item().Title), 80), *a.Conversation, *note)
		}
		if settled.Tell() {
			f.host.TellSoon(ctx, c.Ref())
		}
		f.host.SettleTodos(ctx, id)
	}
	return settled.Item(), err
}

// ConfirmRequest carries the confirmation fields the send path reads. The root decodes the HTTP body and builds it
// with NewConfirmRequest; fields are exported only within this application input, not persisted records.
type ConfirmRequest struct {
	version           int
	clientID          string
	selectedSender    proto.SenderKey
	changes           *[]assistantwire.DocChange
	acknowledgeTarget string
}

// NewConfirmRequest builds the send-path view of one confirmation.
func NewConfirmRequest(version int, clientID string, sender proto.SenderKey, changes *[]assistantwire.DocChange, ack string) ConfirmRequest {
	return ConfirmRequest{version: version, clientID: clientID, selectedSender: sender, changes: changes, acknowledgeTarget: ack}
}

func (r ConfirmRequest) Version() int                        { return r.version }
func (r ConfirmRequest) ClientID() string                    { return r.clientID }
func (r ConfirmRequest) SelectedSender() proto.SenderKey     { return r.selectedSender }
func (r ConfirmRequest) Changes() *[]assistantwire.DocChange { return r.changes }
func (r ConfirmRequest) AcknowledgeTarget() string           { return r.acknowledgeTarget }
