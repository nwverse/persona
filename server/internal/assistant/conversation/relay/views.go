package relay

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PatrolTarget is one conversation as the ledger has it, for the patrol.
type PatrolTarget = patrolTargetRecord

type patrolTargetRecord struct {
	Queue   reconcile.PatrolManagerQueueStats
	Sending bool
	Owner   bool // the owner is on a round there
}

// PatrolView is every conversation the ledger knows something of; ok false: that cannot be read.
func (b *Ledger) PatrolView(ctx context.Context) (view map[string]PatrolTarget, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	view = map[string]PatrolTarget{}
	if !b.load(ctx) {
		return view, false
	}
	for id, queue := range b.st.Queue.Each() {
		if len(queue) > 0 {
			view[id] = PatrolTarget{Queue: reconcile.InspectPatrolManagerQueue(queue,
				func(m Message) reconcile.WakeMeta { return m.WakeMeta(b.tries.InDoubt(MessageID(id, m))) },
				func(m Message) time.Time { return cmp.Or(m.QueuedAt, m.At) })}
		}
	}
	for id := range b.sending.All() {
		t := view[id]
		t.Sending = true
		view[id] = t
	}
	for id := range b.ownerTurns {
		t := view[id]
		t.Owner = true
		view[id] = t
	}
	return view, true
}

// RunPatrol makes one round over the conversations src lists. The first call's src stays.
func (b *Ledger) RunPatrol(ctx context.Context, now time.Time, src reconcile.ConversationPatrolSource) reconcile.PatrolReport {
	p := b.patrol.Load()
	if p == nil {
		p = reconcile.NewConversationPatrol(src)
		if !b.patrol.CompareAndSwap(nil, p) {
			p = b.patrol.Load()
		}
	}
	return p.Sweep(ctx, now)
}

// WaitingSenders is a line for each message that waits for a conversation, for the owner to see: who it is from, and what it
// says when it is no notice. The hub's own messages are left out.
func (b *Ledger) WaitingSenders(ctx context.Context) (map[string][]string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil, false
	}
	if len(b.st.Queue) == 0 && len(b.st.Later) == 0 {
		return nil, true
	}
	out := map[string][]string{}
	for id, q := range b.st.Later { // kept without waking it: they go in with its next message
		for _, msg := range q {
			if msg.Internal || msg.Tool == SuperviseTool {
				continue
			}
			if msg.DeferredWake {
				out[id] = append(out[id], "来自「"+msg.FromTitle+"」（稍后唤醒）："+msg.Text) // i18n-ignore: the queue's label, as the others'
				continue
			}
			out[id] = append(out[id], "来自「"+msg.FromTitle+"」（不唤醒）："+msg.Text) // i18n-ignore: the queue's label, as the others'
		}
	}
	for id, q := range b.st.Queue.Each() {
		for _, msg := range q {
			if msg.Internal || msg.Tool == SuperviseTool {
				continue
			}
			if msg.StandalonePermission() || msg.Tool == NoticeTool || msg.Tool == AskAnswerTool || msg.Tool != ChatReplyTool && msg.NoticeSource() { // a quiet task's notice, a question's answer: its title is enough
				out[id] = append(out[id], msg.FromTitle+"的通知") // i18n-ignore: the queue's label, as the others'
				continue
			}
			if msg.Tool == ChatReplyTool { // a chat's new messages: their words stay out of the label
				out[id] = append(out[id], msg.FromTitle+"的新消息") // i18n-ignore: the queue's label, as the task notices'
				continue
			}
			if msg.Tool == ExtensionEventTool || msg.Tool == assistantwire.DaemonAlertTool { // an extension's event or a daemon alert: who and what
				out[id] = append(out[id], msg.FromTitle+": "+msg.Title)
				continue
			}
			out[id] = append(out[id], "来自「"+msg.FromTitle+"」："+msg.Text) // i18n-ignore: the queue's label, as the others'
		}
	}
	return out, true
}

// WaitingFor reports whether any message waits for id, also one that is kept or the hub's own.
func (b *Ledger) WaitingFor(id string) (waiting, loaded bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return false, false
	}
	return b.st.Queue.Waiting(id) > 0 || len(b.st.Later[id]) > 0, true
}

// QueueCount is how many messages wait in id's queue.
func (b *Ledger) QueueCount(id string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return 0
	}
	return b.st.Queue.Waiting(id)
}

// Availability is the queues with messages in them and how old each is.
func (b *Ledger) Availability(ctx context.Context, now time.Time) []availability.QueuedNow {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil
	}
	var out []availability.QueuedNow
	for id, q := range b.st.Queue.Each() {
		if len(q) == 0 {
			continue
		}
		oldest := now
		for _, msg := range q {
			if at := cmp.Or(msg.QueuedAt, msg.At); !at.IsZero() && at.Before(oldest) {
				oldest = at
			}
		}
		out = append(out, availability.QueuedNow{Conversation: id, Depth: len(q), OldestSeconds: now.Sub(oldest).Seconds()})
	}
	return out
}

// Execution is what the ledger says of whether a conversation may be written to.
type Execution = executionRecord

type executionRecord struct {
	Waiting    int
	Known      bool // the queue could be read
	Sending    bool
	Held       bool // what waits lets a switch of the conversation go first
	Recovering bool // the patrol is about it, and is held up by Blocker
	Blocker    string
}

// ExecutionView is that of id. switching: a switch of it waits for its queue.
func (b *Ledger) ExecutionView(ctx context.Context, id string, switching bool) Execution {
	b.mu.Lock()
	loaded := b.loaded
	if !loaded && (b.store() != nil || b.st.Queue == nil) {
		loaded = b.load(ctx)
	}
	v := Execution{Waiting: b.st.Queue.Waiting(id), Known: loaded || b.st.Queue != nil, Sending: b.sending.Sending(id)}
	v.Held = supervisequeue.QueueYieldsToSwitch(b.held(&b.st), id, b.st.Queue.Of(id), b.sender(id), b.now(), switching) && !v.Sending
	b.mu.Unlock()
	v.Recovering, v.Blocker = b.patrol.Load().Status(id)
	return v
}

// Waits: msg can't go into to right now even when to is not running: others wait there, or the owner is on it, or it is
// about to change hands.
func (b *Ledger) Waits(to string, msg Message, urgent bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return false
	}
	return b.reserved(to) || b.st.Queue.Waiting(to) > 0 || b.holdFor(to, msg, time.Now(), urgent) > 0
}

// Unresolved reports whether a supervision message waits for to of which nobody knows whether it arrived, also when the
// queue cannot be read.
func (b *Ledger) Unresolved(to string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.load(context.Background()) || slices.ContainsFunc(b.st.Queue.of(to), func(m Message) bool { return b.unresolved(to, m) })
}

func (b *Ledger) unresolved(to string, m Message) bool {
	return m.UnresolvedSupervision() || m.Tool == SuperviseTool && b.tries.InDoubt(MessageID(to, m))
}

// HandoverMarks are when the replies queued for asker that name a hand-over were made, by hand-over, and the hand-overs
// whose message is queued for replier after a try that may have gone in.
func (b *Ledger) HandoverMarks(asker, replier string) (answered map[string][]time.Time, inDoubt map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	answered, inDoubt = map[string][]time.Time{}, map[string]bool{}
	if !b.load(context.Background()) {
		return answered, inDoubt
	}
	for _, m := range b.st.Queue.of(asker) {
		if m.Answers != "" {
			answered[m.Answers] = append(answered[m.Answers], m.At)
		}
	}
	for _, m := range b.st.Queue.of(replier) {
		if m.Handover != "" && !m.TriedAt.IsZero() {
			inDoubt[m.Handover] = true
		}
	}
	return answered, inDoubt
}

// HandoverQueued reports whether a hand-over of the owner's words waits for anybody.
func (b *Ledger) HandoverQueued(ctx context.Context) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.load(ctx) {
		for _, line := range b.st.Queue {
			if slices.ContainsFunc(line.queue, func(m Message) bool { return m.Handover != "" }) {
				return true
			}
		}
	}
	return false
}

// PendingHandoffs are the messages of conversations to each other that wait.
func (b *Ledger) PendingHandoffs(ctx context.Context) (out []handoffstats.Pending) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil
	}
	for _, line := range b.st.Queue {
		for _, m := range line.queue {
			if m.ConversationSend() {
				out = append(out, handoffstats.NewPending(handoffstats.Send, m.At))
			}
		}
	}
	for _, q := range b.st.Later {
		for _, m := range q {
			if m.ConversationSend() && !m.NoWake {
				out = append(out, handoffstats.NewPending(handoffstats.Kept, m.At))
			}
		}
	}
	return out
}

// PausedUpdates is how many messages wait for each conversation whose owner was told that a refusal closed it, as far as
// this hub has read the state.
func (b *Ledger) PausedUpdates() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return safetyrefusal.Waiting(b.st.SetupNotified, b.st.Queue.Waiting)
}

// Preemptible reports whether an automatic compaction of the main conversation may go before msg. queued: it waits in the
// queue, and is no direct send.
func (msg Message) Preemptible(queued bool) bool {
	meta := maincompact.NewRelayMeta(
		msg.Owner, msg.Withdrawn, msg.Interject, msg.Continuation,
		!msg.TriedAt.IsZero(), !msg.DoubtedAt.IsZero(),
		msg.StandalonePermission(), msg.WatchesCardWake(), msg.Source() != nil, msg.Tool,
	)
	return maincompact.PreemptibleRelay(meta, queued, SuperviseTool, NoticeTool, AskAnswerTool)
}

// BlocksPreemption reports whether something waits for id, or goes into it, that such a compaction may not go before.
func (b *Ledger) BlocksPreemption(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sending.Sending(id) {
		return true
	}
	return b.load(context.Background()) && slices.ContainsFunc(b.st.Queue.of(id), func(m Message) bool { return !m.Preemptible(true) })
}
