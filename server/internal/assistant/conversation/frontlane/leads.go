package frontlane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A message handed to a lead has one hand-over and one receipt, both named after the message.
const (
	handoverPrefix = "handover_front_"
	receiptPrefix  = "feed_front_"
)

// queue is the relay queue (relay.Ledger): a message waits in it once, whoever puts it in, until it surely went in.
type queue interface {
	EnqueueOnce(to string, msg relay.Message) (saved, added bool)
	Withdraw(to, handover string) bool
}

// Leads hands the owner's messages to direction leads: through the relay queue that conversation_send uses, as the
// verified quote it carries, under one id for all tries. The hand-over's state is the receipt's.
type Leads struct {
	handovers *relayfold.HandoverBook
	relays    queue
	title     func(ctx context.Context, conversation string) string
	keep      func(ctx context.Context, from string, q quoteverify.Request)
	waits     func(ctx context.Context, lead string) string
	deliver   func(ctx context.Context, lead string)
}

// NewLeads are the leads behind a hand-over book and a relay queue. title names a conversation, keep saves a quote that
// the receiver's tasks can cite, waits says why a lead takes no message now (assistantwire.FrontLaneBusy or
// FrontLaneOffline, "" when it can), and deliver has its queue looked at.
func NewLeads(handovers *relayfold.HandoverBook, relays queue, title func(ctx context.Context, conversation string) string,
	keep func(ctx context.Context, from string, q quoteverify.Request), waits func(ctx context.Context, lead string) string,
	deliver func(ctx context.Context, lead string)) Leads {
	return Leads{handovers: handovers, relays: relays, title: title, keep: keep, waits: waits, deliver: deliver}
}

// carries reports whether a lead can be given text whole: a verified quote has a limit.
func carries(text string) bool { return utf8.RuneCountInString(text) <= briefs.RequestMax }

// open starts the hand-over of c. What its message does from now on shows in the receipt.
func (l Leads) open(ctx context.Context, c db.FrontLaneClaim) error {
	if !l.handovers.Open(handoverPrefix+key(c), c.Conversation, c.Lead, l.title(ctx, c.Lead), c.Conversation, c.ClientMsgID) {
		return errors.New("front lane: the hand-over could not be read")
	}
	return nil
}

// hand puts c's message into its lead's queue once. again: an earlier try, or an earlier manager, may have done so, and
// the lead may have it. Then its transcript is read before anything is sent.
func (l Leads) hand(ctx context.Context, c db.FrontLaneClaim, again bool) error {
	id := handoverPrefix + key(c)
	if e, ok := l.handovers.Entry(id); ok && e.State != relayfold.HandoverQueued {
		return nil // it went in, or ended
	}
	q := quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: c.Said, At: c.At, Conversation: c.Conversation, MessageID: c.ClientMsgID, Via: []string{c.Conversation}}}
	l.keep(ctx, c.Conversation, q)
	msg := relay.Message{OnceID: id, Handover: id, From: c.Conversation, FromTitle: l.title(ctx, c.Conversation), Tool: "conversation_send",
		Text: strings.TrimSpace(prompts.RenderFrontLaneLead()), Hop: 1, At: c.At, Quote: &q}
	if again {
		msg.TriedAt = c.At
	}
	saved, added := l.relays.EnqueueOnce(c.Lead, msg)
	if !saved {
		return errors.New("front lane: the message could not be queued for the lead")
	}
	if added {
		l.deliver(ctx, c.Lead)
	}
	return nil
}

// back takes c's message from its lead and gives it to the conversation with give. false: the lead has it, or may have.
func (l Leads) back(ctx context.Context, c db.FrontLaneClaim, give func() (bool, error)) (bool, error) {
	id := handoverPrefix + key(c)
	if !l.relays.Withdraw(c.Lead, id) {
		return false, nil
	}
	if given, err := give(); err != nil || !given {
		return false, errors.Join(err, l.hand(ctx, c, true)) // it is still the lead's
	}
	l.handovers.Ended(id, relayfold.HandoverTakenBack)
	return true, nil
}

// receipt is the lead of c with the state of its hand-over.
func (l Leads) receipt(ctx context.Context, c db.FrontLaneClaim) *assistantwire.FrontLaneLead {
	return l.now(ctx, handoverPrefix+key(c), assistantwire.FrontLaneLead{ID: wireids.ConversationID(c.Lead), Title: l.title(ctx, c.Lead)})
}

func (l Leads) now(ctx context.Context, id string, lead assistantwire.FrontLaneLead) *assistantwire.FrontLaneLead {
	e, _ := l.handovers.Entry(id)
	lead.Waits = ""
	switch e.State {
	case relayfold.HandoverQueued:
		lead.State, lead.Waits = assistantwire.FrontLaneWaiting, l.waits(ctx, string(lead.ID))
	case relayfold.HandoverDelivered:
		lead.State = assistantwire.FrontLaneHanded
	case relayfold.HandoverAnswered:
		lead.State = assistantwire.FrontLaneAnswered
	case relayfold.HandoverNotDelivered:
		if lead.State = assistantwire.FrontLaneRefused; e.Code == relayfold.HandoverTakenBack {
			lead.State = assistantwire.FrontLaneReturned
		}
	default:
		lead.State = ""
	}
	return &lead
}

// Present is a notice of the feed with its receipt as it stands now. Any other body comes back as it is.
func (l Leads) Present(ctx context.Context, feedID string, body json.RawMessage) json.RawMessage {
	id, ours := strings.CutPrefix(feedID, receiptPrefix)
	if !ours || !bytes.Contains(body, []byte(`"lead"`)) {
		return body
	}
	var notice assistantwire.FeedNoticeBody
	if json.Unmarshal(body, &notice) != nil || notice.FrontLane == nil || notice.FrontLane.Lead == nil {
		return body
	}
	notice.FrontLane.Lead = l.now(ctx, handoverPrefix+id, *notice.FrontLane.Lead)
	if raw, err := json.Marshal(notice); err == nil {
		return raw
	}
	return body
}

// ReceiptOf is the feed item that shows hand-over id, "" for one that the front lane did not make.
func ReceiptOf(id string) string {
	if rest, ours := strings.CutPrefix(id, handoverPrefix); ours {
		return receiptPrefix + rest
	}
	return ""
}

// Words are the owner's own words in a message the front lane handed to a lead, whole, "" for any other message. The
// conversation they were written to never read them.
func Words(msg relay.Message) string {
	if msg.Quote == nil || ReceiptOf(msg.Handover) == "" {
		return ""
	}
	return msg.Quote.Text
}

// Plain is what an app that does not know the front lane shows for a.
func Plain(lang i18n.Lang, a assistantwire.FrontLaneAnswer) string {
	if a.Lead != nil {
		return i18n.T(lang, "assistant-front_lane.handed", i18n.Args{"said": a.Said, "lead": a.Lead.Title})
	}
	return i18n.T(lang, "assistant-front_lane.answered", i18n.Args{"said": a.Said, "answer": a.Answer})
}
