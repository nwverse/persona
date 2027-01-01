package relay

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EventOptions is how an extension's event or a daemon alert goes into a queue.
type EventOptions = eventOptionsRecord

type eventOptionsRecord struct {
	Method    string // the call it came by, named in a refusal
	CountFrom string // whose events count for QueueMost ("": everybody's)
	Targeted  bool
	Replace   bool // it takes the place of the one with its key that waits
	QueueMost int
}

// EventTry is what a direct try of an event met before it was queued. The zero value: there was none.
type EventTry = eventTryRecord

type eventTryRecord struct {
	Failed   bool
	Doubtful bool // it may have arrived
	Busy     bool // the receiver refused until its work ends
	Working  bool // it had background work then
}

// EnqueueEvent puts msg into to's queue, in the place of the event it replaces or last. drain: nothing holds the queue, so
// that it may be drained now. An event whose own try failed waits as after a try from the queue, on machine.
func (b *Ledger) EnqueueEvent(machine, to string, msg Message, try EventTry, opts EventOptions) (delivery string, drain bool, err error) {
	p := &placingEvent{b: b, machine: machine, to: to, msg: msg, try: try, opts: opts}
	if err := b.delivery().Place(context.Background(), to, p); err != nil {
		return "", false, err
	}
	return p.delivery, p.drain, nil
}

// placingEvent is an observed event on its way into conversation to's queue (Placing).
type placingEvent struct {
	b           *Ledger
	machine, to string
	msg         Message
	try         EventTry
	opts        EventOptions
	delivery    string
	drain       bool
}

func (p *placingEvent) Same(a, b Message) bool { return SameValue(a, b) }

func (p *placingEvent) Place(q []Message, sending bool) (Message, int, error) {
	msg, opts := p.msg, p.opts
	entries := make([]assistantwire.DaemonAlertQueueEntry, 0, len(q))
	for i := range q {
		if q[i].Tool != msg.Tool || (opts.CountFrom != "" && q[i].From != opts.CountFrom) {
			continue
		}
		entries = append(entries, assistantwire.DaemonAlertQueueEntry{
			Index: i, Source: q[i].From, Key: q[i].Key, Tried: !q[i].TriedAt.IsZero(),
			Head: i == 0, Draining: sending,
		})
	}
	decision := daemonalert.EvaluateQueue(entries, msg.From, msg.Key, opts.QueueMost, opts.Replace)
	if decision.ReplaceIndex >= 0 {
		p.delivery = assistantwire.EventReplaced
		return msg.QueuedAs(q[decision.ReplaceIndex]), decision.ReplaceIndex, nil
	}
	if decision.Full {
		return msg, -1, &rpc.Error{
			Code:    assistantwire.CodeQueueFull,
			Message: daemonalert.QueueFullMessage(opts.Method, msg.From, p.to, opts.CountFrom, opts.Targeted, opts.QueueMost),
		}
	}
	p.delivery = assistantwire.EventQueued
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(q)+1
	return msg, -1, nil
}

func (p *placingEvent) Placed(queued Message, first, sending bool) {
	if !p.try.Failed || !first {
		p.drain = !p.try.Failed || !sending
		return
	}
	b, wait := p.b, p.b.hosts.Drains.RetryGap()
	if p.try.Doubtful {
		wait = LookGap
		b.tries.Woken(p.to)
	} else {
		b.tries.HeadMissed(p.to, MessageID(p.to, queued), queued, time.Now(), p.try.Busy, p.try.Working)
	}
	b.arm(p.machine, p.to, wait)
}

// ChatContextMax is how many characters of a chat's messages one chat_reply carries: the newest.
const ChatContextMax = 3000

// NewChatReply is the message that tells c, in the owner's language with the time of the send in their zone.
func NewChatReply(c *ChatReply, loc *time.Location, lang string, now time.Time) Message {
	label := "群「" + c.Title + "」" // i18n-ignore: the queue's label, as the task notices'
	if !c.Group {
		label = "私聊（" + c.Title + "）" // i18n-ignore: the queue's label, as the task notices'
	}
	text := prompts.RenderChatReply(prompts.ChatReply{Language: lang, Title: c.Title, Group: c.Group, Sender: c.Sender,
		Sent: c.Sent.In(loc).Format("01-02 15:04"), Count: len(c.IDs), Earlier: c.Earlier, Context: c.Context})
	return Message{From: c.Thread, FromTitle: label, Tool: ChatReplyTool, Text: text, At: now.UTC(), Chat: c}
}

// MergeChat puts c into the chat_reply about that chat still queued for to and says whether there was one. batch is every
// message of c's batch: when it has all of the queued one's, its text replaces theirs, else they are joined.
func (b *Ledger) MergeChat(to string, c *ChatReply, batch []string, loc *time.Location, lang string, now time.Time) bool {
	return b.delivery().Rewrite(context.Background(), to, func(queued Message) (_ Message, found, changed bool) {
		old := queued.Chat
		if queued.Tool != ChatReplyTool || old == nil || old.Thread != c.Thread {
			return queued, false, false
		}
		m := *c
		m.IDs = slices.Clone(old.IDs)
		for _, id := range c.IDs {
			if !slices.Contains(m.IDs, id) {
				m.IDs = append(m.IDs, id)
			}
		}
		if len(m.IDs) == len(old.IDs) {
			return queued, true, false // all of them wait in it already (queued before a restart)
		}
		if old.Sent.After(m.Sent) {
			m.Sent = old.Sent
		}
		earlier := slices.ContainsFunc(batch, func(id string) bool { return !slices.Contains(m.IDs, id) })
		if slices.ContainsFunc(old.IDs, func(id string) bool { return !slices.Contains(batch, id) }) {
			m.Context = schedule.LastRunes(old.Context+"\n"+c.Context, ChatContextMax)
			earlier = earlier || old.Earlier
		}
		m.Earlier = earlier
		msg := NewChatReply(&m, loc, lang, now)
		msg.Due = queued.Due // the gap it waits for stays
		return msg.Replacing(queued, now), true, true
	})
}

// DropChatBefore takes the chat_replies about feed sent until before (zero: any) out of the queues, or all of them for no
// feed, and reports whether there were any.
func (b *Ledger) DropChatBefore(ctx context.Context, feed string, before time.Time) bool {
	dropped, _ := b.delivery().Discard(ctx, func(_ string, m Message) bool {
		if m.Tool != ChatReplyTool || feed == "" {
			return m.Tool == ChatReplyTool
		}
		if m.Chat == nil {
			return false
		}
		f, ok := outboundvoice.LarkChatFeed(m.Chat.Thread)
		return ok && f == feed && (before.IsZero() || !m.Chat.Sent.After(before))
	})
	return dropped
}

// ChatInFlight: the chat_reply about thread is going into to right now.
func (b *Ledger) ChatInFlight(to, thread string) bool {
	m, ok := b.delivery().Going(to)
	return ok && m.Tool == ChatReplyTool && m.Chat != nil && m.Chat.Thread == thread
}

// ReplaceNotice puts msg in the place of a quiet notice about the same task that waits for to: true when there was one.
// Agent report relays have no quiet-notice state and stay separate, so a later quiet notice cannot erase one.
func (b *Ledger) ReplaceNotice(to string, msg Message) bool {
	return b.delivery().Rewrite(context.Background(), to, func(q Message) (_ Message, found, changed bool) {
		// An attempted notice may already be in the receiving conversation or its queue.
		if q.Tool != NoticeTool || q.State == "" || q.From != msg.From || !q.TriedAt.IsZero() {
			return q, false, false
		}
		return msg.Replacing(q, time.Now()), true, true // it waited since then
	})
}

// DropNeeds takes a task's needs notices out of the queues, and reports whether there were any.
func (b *Ledger) DropNeeds(todoID string) bool {
	dropped, _ := b.delivery().Discard(context.Background(), func(_ string, m Message) bool {
		return m.Tool == NoticeTool && m.State == "needs" && m.From == todoID
	})
	return dropped
}

// DropInlineApproval takes the approval results that match names out of to's queue, also one a drain has just read.
func (b *Ledger) DropInlineApproval(ctx context.Context, to string, match func(from string, continuation bool, digest string, at time.Time) bool) {
	Drop(ctx, &b.mu, queues{b}, &b.tries, to, func(m Message) bool { return match(m.From, m.Continuation, m.ContinuationDigest, m.At) })
}

// DropTool takes every message of kind tool out of to's queue and returns how many there were.
func (b *Ledger) DropTool(ctx context.Context, to, tool string) int {
	return len(b.delivery().Take(ctx, to, func(m Message) bool { return m.Tool == tool }))
}

// RestoreHead gives the head of to's queue, was, the delivery its receiver had accepted before a restart. owned: it still
// was the head, and is as next now.
func (b *Ledger) RestoreHead(ctx context.Context, to string, was, next Message) (owned bool) {
	d := b.delivery()
	if _, known := d.Amend(ctx, to, func(at int, m Message) (_ Message, found, changed bool) {
		found = at == 0 && SameValue(m, was)
		return next, found, found
	}); !known {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	queue := b.st.Queue.of(to)
	return b.load(ctx) && len(queue) > 0 && SameValue(queue[0], next)
}
