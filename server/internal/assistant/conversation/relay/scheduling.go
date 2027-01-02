package relay

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// rankMaxWait bounds priority overtaking so new automatic input cannot consume every idle boundary ahead of an older
	// message.
	rankMaxWait = 5 * time.Minute
	// supervisionMax caps how long a non-decision supervision digest (completed reports, reviews) is held for a present
	// owner.
	supervisionMax = 10 * time.Minute

	// LookGap is how long a message that may have arrived waits for the next look, and LookLimit how many looks without a
	// trace of it end that.
	LookGap   = 10 * time.Second
	LookLimit = 3
	// QueuedMaxWait bounds how long a message that its receiver queued waits for its transcript item.
	QueuedMaxWait = 10 * time.Minute

	projectedGoneRetries = 3 // "is gone" answers tolerated while the receiver is still projected
	permanentMaxRetries  = 3 // consecutive permanent RPC failures (archived thread, missing rollout, -32600)
)

var short = textfmt.Short

// queues is every queue of the state, as the operations on several work on them (Queues).
type queues struct{ b *Ledger }

func (q queues) Load(ctx context.Context) bool { return q.b.load(ctx) }
func (q queues) Loaded() bool                  { return q.b.loaded }
func (q queues) Lines() *Lines[Message]        { return &q.b.st.Queue }
func (q queues) Sending(to string) bool        { return q.b.sending.Sending(to) }
func (q queues) Held(to string) bool           { return q.Sending(to) || q.b.reserved(to) }
func (q queues) Unsure(m Message) bool         { return m.Withdrawn || !m.DoubtedAt.IsZero() }
func (q queues) Tried(m Message) bool          { return m.pinned() }
func (q queues) Save() error                   { return q.b.save() }
func (q queues) SaveSoon() error               { return q.b.saveSoon() }
func (q queues) SaveWithin(ctx context.Context) error {
	_, err := q.b.commit(ctx, q.b.st, nil)
	return err
}
func (q queues) Left(to string, gone ...Message) {
	for _, m := range gone {
		q.b.tries.Settled(MessageID(to, m))
	}
	if q.b.st.Queue.Waiting(to) == 0 {
		q.b.clearRetry(to)
	}
}

// record is what one feature has saved in the state beside the queues (Record).
type record[R any] struct {
	field *map[string]R
	clone func(R) R // nil: an entry is a value, or what it points to is never written to
}

func (r record[R]) Entries() map[string]R { return *r.field }
func (r record[R]) Copy() map[string]R {
	out := maps.Clone(*r.field)
	if r.clone != nil {
		for id, entry := range out {
			out[id] = r.clone(entry)
		}
	}
	return out
}
func (r record[R]) SetEntries(entries map[string]R) { *r.field = entries }

// delivery is how the queued messages go in.
func (b *Ledger) delivery() Delivery[Message, *state] {
	return NewDelivery[Message, *state](&b.mu, queues{b}, &b.tries, &b.sending, b.now).Every(b.hosts.Drains.RetryGap()).Within(rankMaxWait)
}

// held is what holds whole queues in st: a setup that is missing, a computer that is offline, a refusal.
func (b *Ledger) held(st *state) *supervisequeue.HeldQueues {
	return supervisequeue.NewHeldQueues(&b.setup, &b.offline, &st.SetupNotified)
}

func (b *Ledger) sender(to string) func(Message) supervisequeue.Sender {
	return func(m Message) supervisequeue.Sender {
		return supervisequeue.SenderOf(MessageID(to, m), (*Stored)(&m), b.tries.InDoubt(MessageID(to, m)))
	}
}

func (b *Ledger) clearRetry(id string) {
	b.holds.StopLocked(id)
	b.tries.Cleared(id, b.st.Queue.Waiting(id) == 0)
	b.offline.Clear(id)
}

// holdFor is how long the owner's presence in to holds msg from now.
func (b *Ledger) holdFor(to string, msg Message, now time.Time, urgent bool) time.Duration {
	limits := b.Timings()
	turn, active := b.ownerTurns[to]
	spoke, hasSpoke := b.st.Spoke[to]
	atOnce := msg.Owner || strings.HasPrefix(msg.From, ApprovalResultFrom) // an approval's result goes in as soon as the conversation is idle
	wait, expired := supervisequeue.RelayHoldWith(msg.Due, now, atOnce, active, turn.working, turn.agyStatusUnknown, msg.FailedStartWake(), msg.Tool == ExtensionEventTool, hasSpoke, turn.at, spoke, limits.Start, limits.MaxTurn, limits.Present, msg.DecisionWaiting(), msg.DecisionSince(), limits.Decision,
		msg.Tool == SuperviseTool, msg.QueuedSince(), supervisionMax, msg.Tool == "conversation_send" && relaypriority.RelaySkipsPresence(urgent, msg.Priority), msg.Quote != nil)
	if expired {
		delete(b.ownerTurns, to)
	}
	return wait
}

// ArmDrain drains id's queue once more in wait. There is one timer for each conversation, and the last one asked for counts.
func (b *Ledger) ArmDrain(machine, id string, wait time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.arm(machine, id, wait)
}

func (b *Ledger) arm(machine, id string, wait time.Duration) {
	if b.hosts.Drains.RelayStopping() {
		return
	}
	b.callbacks.ScheduleLocked(&b.mu, b.holds, id, wait, func() {
		if !b.hosts.Drains.RelayStopping() {
			b.hosts.Drains.DrainConversation(machine, id)
		}
	})
}

// BeginRound takes in list, a node's sessions as they are now, and reports whether anything waits for any conversation.
// quiet are those whose owner is to hear that a message may not have gone in.
func (b *Ledger) BeginRound(list []proto.Session) (waits bool, quiet []proto.Session) {
	waits = b.delivery().Listed(context.Background(), func() (over bool) {
		over, quiet = b.held(&b.st).Listed(b.refusals.Over, list, time.Now())
		return over
	})
	return waits, quiet
}

// ListedSession is a session as a list shows it, with what the rest of the assistant says of it.
type ListedSession = listedSessionRecord

type listedSessionRecord struct {
	Session      proto.Session
	Lead, Urgent bool // it is a direction's lead; urgent messages are on
	Closed       bool // a refusal closed it: only what a person said goes in (safetyrefusal)
	Placeholder  bool // the active physical segment is not in the node's session list yet
	Shut         bool // nothing may be sent to it now
	YieldSwitch  bool // nothing but its queue holds up a switch of it
	Background   bool // the list showed background work
	ParkedQueue  bool // it is idle and still holds a parked non-relayed runtime queue

	RoundWait time.Duration // how long its next supervision round waits for the owner's follow-up interval
}

// Live is what changes while a round is made. It is asked under the ledger's lock.
type Live interface {
	// InTurnBusy: an agent is being given messages of the conversation during its turn.
	InTurnBusy(id string) bool
	// PendingSwitch: a switch of it waits; WakeSwitch has it looked at.
	PendingSwitch(id string) bool
	WakeSwitch()
}

// Round decides what goes into each of rows now, which list, all of the node's sessions, shows. Where something does, it is
// under way from here on (PickedHead, EndPicked).
func (b *Ledger) Round(ctx context.Context, list []proto.Session, rows []ListedSession, live Live) []Turn {
	asked := make([]Row[Message], len(rows))
	for i, r := range rows {
		asked[i] = row{line: line{b: b, to: r.Session.SessionID, lead: r.Lead, urgent: r.Urgent, closed: r.Closed, roundWait: r.RoundWait}, ListedSession: r, live: live}
	}
	return b.delivery().Round(ctx, func(now time.Time) { b.observeOwners(list, now) }, asked)
}

// line is conversation to's queue as the assistant judges the messages in it (Waiting).
type line struct {
	b            *Ledger
	to           string
	lead, urgent bool
	closed       bool
	roundWait    time.Duration
}

func (l line) To() string          { return l.to }
func (l line) ID(m Message) string { return MessageID(l.to, m) }

// Line: routine messages of one sender wait while an earlier one of it is looked for in the transcript.
func (l line) Line(queue []Message, now time.Time) []Candidate {
	behind := supervisequeue.PendingRelayOrder(len(queue), func(i int) *Stored { return (*Stored)(&queue[i]) }, now, rankMaxWait, LookLimit)
	out := make([]Candidate, len(queue))
	for i, m := range queue {
		if out[i] = l.candidate(m, now); !m.Withdrawn && behind(i, relaypriority.RelaySkipsPresence(l.urgent, m.Priority)) {
			out[i] = out[i].Hold(LookGap)
		}
	}
	return out
}

func (l line) candidate(m Message, now time.Time) Candidate {
	rank := m.RankInWith(l.lead, l.urgent)
	c := NewCandidate(l.ID(m), rank, m.QueuedSince()).
		Hold(l.b.holdFor(l.to, m, now, l.urgent)).
		Gate(max(l.b.setup.RemainingForRelay(l.to, now, m.HoldsSupervisionTurn()), l.b.offline.Remaining(l.to, now))).
		AtOnce(m.Withdrawn).Owner(m.Owner).Awaited(rank <= supervisequeue.RankDecision).
		Urgent(l.urgent && m.Tier() < 2)
	if !m.Withdrawn {
		c = c.Hold(m.LookAfter.Sub(now))
	}
	if m.Tool == SuperviseTool && !m.Withdrawn && m.TriedAt.IsZero() && m.DoubtedAt.IsZero() {
		c = c.Hold(l.roundWait)
	}
	if l.closed && !m.FromPerson() {
		c = c.Hold(safetyrefusal.Forever)
	}
	return c
}

// row is a listed session on its way through a round (Row).
type row struct {
	line
	ListedSession
	live Live
}

func (r row) Projected() bool { return r.Placeholder }
func (r row) Back() bool {
	return r.Session.Status != proto.StatusOffline && r.b.offline.Clear(r.to)
}
func (r row) Working() (turn, beside bool) {
	return r.Session.Status == proto.StatusWorking || r.Session.Starting, r.Background
}

// InTurn: the drain owns the single timer for rate-limited relays.
func (r row) InTurn(queue []Message, now time.Time) (ready bool, due time.Duration) {
	for _, m := range queue {
		ready = ready || m.ReadyInTurn(now)
		if wait := m.Due.Sub(now); m.Tool == "conversation_send" && wait > 0 && (due == 0 || wait < due) {
			due = wait
		}
	}
	return ready && !r.live.InTurnBusy(r.to), due
}
func (r row) Open(queue []Message) (time.Duration, bool) {
	if r.Shut {
		return 0, false
	}
	return supervisequeue.SwitchYieldWait(r.live.InTurnBusy(r.to), r.YieldSwitch && r.live.PendingSwitch(r.to), queue, r.b.sender(r.to), r.b.hosts.Drains.RetryGap(), r.live.WakeSwitch)
}
func (r row) Renewed(m Message, now time.Time) Message {
	if !r.ParkedQueue {
		supervisequeue.RecheckExpiredReceipt((*Stored)(&m), now, QueuedMaxWait)
	}
	return m
}
func (r row) Closed(wait time.Duration) bool {
	return r.closed && (r.ParkedQueue || wait == safetyrefusal.Forever)
}
func (r row) Admit(queue []Message, at int, now time.Time) (int, time.Duration, bool) {
	if r.ParkedQueue {
		var wait time.Duration
		if at, wait = supervisequeue.SelectForParkedRuntimeQueue(len(queue), at, now, func(j int) (bool, bool, time.Time) {
			return queue[j].Withdrawn, queue[j].DeliveryQueued, queue[j].LookAfter
		}); at < 0 {
			return at, wait, false
		}
	}
	held := map[string]time.Duration{}
	hold := supervisequeue.HoldForSessionInto(held, r.to, &r.Session, queue[at].Tool == SuperviseTool, queue[at].Continuation, now)
	return at, held[r.to], !hold
}
func (r row) Goes() { r.b.track() }

// PickedHead is the message a round had go into to, which goes nowhere else until it is settled. over: it tells of a hold
// that has ended meanwhile. ok false: there is none any more.
func (b *Ledger) PickedHead(to string) (head Message, over, ok bool) {
	head, ok = b.delivery().Head(to, func(head Message, queues map[string][]Message) {
		over = head.Tool == RefusedTool && head.State == supervisequeue.HeldState && !supervisequeue.Holding(b.held(&b.st), head.From, to, queues[head.From], b.sender(head.From))
	})
	return head, over, ok
}

// GiveUpPicked: that message was not sent, and the queue stays as it was; it is drained on machine again later.
func (b *Ledger) GiveUpPicked(machine, to string) {
	b.delivery().GiveUp(to, func(wait time.Duration) { b.arm(machine, to, wait) })
}

// EndPicked: whoever sent a picked message is done with it.
func (b *Ledger) EndPicked() { b.done() }

// PaceRefusal is how long to waits after it did not take m, with err of that failure: end says why it never will.
func (b *Ledger) PaceRefusal(to string, m Message, err error, failure int, final bool) (end string, delay time.Duration) {
	gap := b.hosts.Drains.RetryGap()
	b.delivery().Refused(to, MessageID(to, m), final, func(finals int, mended bool, previous time.Duration, now time.Time) {
		end, delay = b.held(&b.st).Next(finals, mended, to, err, failure, permanentMaxRetries, m.QueuedSince(), gap, previous, now)
	})
	return end, delay
}

// DeferGone reports whether m stays though its receiver, which a list still projects, was said to be gone.
func (b *Ledger) DeferGone(to string, m Message) bool {
	return b.delivery().Gone(MessageID(to, m), projectedGoneRetries)
}

// Stuck reports whether an earlier try of m told of it or delivered it, and only its removal was not saved.
func (b *Ledger) Stuck(to string, m Message) bool { return b.delivery().Stuck(to, MessageID(to, m)) }

// Failure is a receiver that did not take a message, for those who are to hear of it.
type Failure struct {
	b      *Ledger
	failed supervisequeue.Failed[Message]
}

// Any reports whether anybody is to hear of it.
func (f Failure) Any() bool { return f.b != nil }

// Tell tells them once, but for those in answered. A stop of the hub waits for it: who counts as told is told.
func (f Failure) Tell(answered []string, owner func(code, on string), sender func(msg Message, about prompts.RelayRefused)) {
	if f.b == nil {
		return
	}
	f.b.track()
	go func() {
		defer f.b.done()
		f.failed.Tell(answered, owner, sender)
	}()
}

// failed paces the messages that wait for conversation id, which runs on computer on and did not take message tried (none:
// any of them).
func (b *Ledger) failed(machine, on, id string, tried supervisequeue.Sender, err error, now time.Time) (supervisequeue.Failed[Message], Failure) {
	loaded := b.load(context.Background())
	failed := supervisequeue.RecordFailed(b.held(&b.st), short(id), id, machine, on, tried, err, maps.Collect(b.st.Queue.Each()), b.sender(id), b.hosts.Drains.RetryGap(), now)
	if !loaded || !failed.Changed() {
		return failed, Failure{}
	}
	b.saveSoon()
	return failed, Failure{b: b, failed: failed}
}

// PaceFailure is failed for a direct send, and drains the queue again when that is worth it.
func (b *Ledger) PaceFailure(machine, on, id string, err error) Failure {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	failed, tell := b.failed(machine, on, id, supervisequeue.Sender{}, err, now)
	b.tries.ReceiverMissed(id, now)
	if wait, _, _ := failed.Retry(b.hosts.Drains.RetryGap()); wait > 0 {
		b.arm(machine, id, wait)
	}
	return tell
}

// ResumeSetup: a setup, a launcher or a model changed on machine ("": anywhere), for sid ("": for all). What waited for it
// may go in now, also behind a message under way. It returns the conversations to drain, and where each runs, "" unknown.
func (b *Ledger) ResumeSetup(ctx context.Context, machine, sid string, same func(a, b string) bool) map[string]string {
	r := &resume{b: b, machine: machine, same: same, wake: map[string]string{}}
	b.delivery().Resume(ctx, sid, r)
	return r.wake
}

// resume is that change on its way through the queues (Holds).
type resume struct {
	b       *Ledger
	machine string
	same    func(a, b string) bool
	on      map[string]string // conversation → its computer
	wake    map[string]string // those with messages to deliver now
}

func (r *resume) Any() bool { return r.b.setup.Len() > 0 }
func (r *resume) Release(sid string) ([]string, bool) {
	convs, machines, changed := r.b.held(&r.b.st).Resume(sid, r.machine, r.same)
	r.on = map[string]string{}
	for i, id := range convs {
		r.on[id] = machines[i]
	}
	return convs, changed
}
func (r *resume) Due(id string, m Message) (Message, bool) {
	deferred := r.b.sender(id)(m).Deferred()
	m.LookAfter = time.Time{}
	return m, deferred
}
func (r *resume) Ended(id string, waits bool) {
	if r.b.clearRetry(id); waits {
		r.wake[id] = r.on[id]
	}
}

// SweepHolds looks at every queue: due are those to drain now, whose timer was lost or whose hold is over. changed: messages
// moved to where their card is, or left with it. ok false: the state cannot be read.
func (b *Ledger) SweepHolds(ctx context.Context, now time.Time, urgent bool, leads map[string]bool, routes CardRoutes) (due []string, changed, ok bool) {
	return b.delivery().Sweep(ctx, now, holdSweep{b: b, now: now, urgent: urgent, leads: leads, routes: routes})
}

// holdSweep is the look of the regular check at every queue (Sweeping).
type holdSweep struct {
	b      *Ledger
	now    time.Time
	urgent bool
	leads  map[string]bool
	routes CardRoutes
}

func (w holdSweep) Waiting(to string) Waiting[Message] {
	return line{b: w.b, to: to, lead: w.leads[to], urgent: w.urgent}
}

// Stays: a wake for a card that left goes where the same occurrence is live, or away.
func (w holdSweep) Stays(to string, m Message) (string, bool) {
	if !m.StandalonePermission() || w.routes.WakePending(to, m, w.now) {
		return "", true
	}
	if cur, _, live := w.routes.LiveRung(to, m, w.now); live && cur != to {
		return cur, false
	}
	return "", false
}

// Overdue: a live timer may still reflect a working owner's safety deadline after its turn ended and the list was missed.
func (w holdSweep) Overdue(to string) bool { return w.b.ownerTurns[to].working }
func (w holdSweep) Swept(queues map[string][]Message) {
	maps.DeleteFunc(w.b.st.Spoke, func(id string, spoke time.Time) bool {
		return len(queues[id]) == 0 && w.now.Sub(spoke) >= w.b.Timings().Present
	})
}

// Drained: the queues of ids were handed on. The owner's presence there, which had held them, is over by now.
func (b *Ledger) Drained(ids []string, now time.Time) {
	limits := b.Timings()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		if _, turning := b.ownerTurns[id]; turning {
			continue
		}
		if spoke, ok := b.st.Spoke[id]; ok && now.Sub(spoke) >= limits.Present {
			delete(b.st.Spoke, id) // a delivery that fails waits for the list to change, as ever
		}
	}
}

// QueueAlert is a message that waits so long that its sender hears of it.
type QueueAlert = queueAlertRecord

type queueAlertRecord struct {
	To, From, Text, AttemptWait string
	Pos, Total                  int
	QueuedAt                    time.Time
	Waited                      time.Duration
	OwnerTurn, RateLimit        bool
}

// TakeAlerts are the messages that wait longer than threshold, each once. None while that cannot be saved.
func (b *Ledger) TakeAlerts(ctx context.Context, now time.Time, threshold time.Duration, urgent bool) (alerts []QueueAlert) {
	if !b.delivery().Mark(ctx, func(to string, m Message, at, of int) (Message, bool) {
		if !relaypriority.RelayAlertDue(m.Tool, m.From, to, m.NoWake, m.Withdrawn, m.QueueAlerted, m.QueuedSince(), now, threshold) {
			return m, false
		}
		m.QueueAlerted = true
		queued, limited := m.QueuedSince().Round(0), m.Due.Round(0).After(now)
		alerts = append(alerts, QueueAlert{To: to, From: m.From, Text: m.Text, AttemptWait: m.AttemptWaitKey(), Pos: at + 1, Total: of, QueuedAt: queued, Waited: now.Sub(queued),
			OwnerTurn: !limited && b.holdFor(to, m, now, urgent) > 0, RateLimit: limited})
		return m, true
	}) {
		return nil
	}
	return alerts
}

// TurnSettling: a turn of to's has ended, and whether another one starts is to be seen. Woken: something waits for it that a
// drain may take up now.
func (b *Ledger) TurnSettling(to string)                    { b.delivery().TurnSettling(to) }
func (b *Ledger) Woken(ctx context.Context, to string) bool { return b.delivery().Woken(ctx, to) }

// RetryNow is Woken for the owner, who asks for what waits for to: a hold on its setup or its computer, also one that no
// timer ends, is over, and so is each message's own wait.
func (b *Ledger) RetryNow(ctx context.Context, to string) bool {
	return b.delivery().Woken(ctx, to, func() {
		b.held(&b.st).RetryNow(to)
		b.clearRetry(to)
	})
}

// RestoreAccepted gives the message with id that waits for to the delivery its receiver had accepted before a restart, by
// receipt, which was made at. present: it waits there. known false: that cannot be read.
func (b *Ledger) RestoreAccepted(ctx context.Context, to, id string, receipt *supervisequeue.Receipt, at time.Time) (present, known bool) {
	return b.delivery().Amend(ctx, to, func(_ int, m Message) (_ Message, found, changed bool) {
		found = MessageID(to, m) == id
		changed = found && supervisequeue.RestoreAcceptance(receipt, at, (*Stored)(&m), b.now(), QueuedMaxWait)
		return m, found, changed
	})
}
