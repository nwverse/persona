package relay

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// receiver is conversation to's part of the state at now, as the operations on a queue and on what is kept beside it work
// on it (Book).
type receiver struct {
	b   *Ledger
	to  string
	now time.Time
}

func (r receiver) Load(ctx context.Context) bool { return r.b.load(ctx) }
func (r receiver) DropExpired()                  { r.b.dropExpired(r.to, r.now) }
func (r receiver) ID(m Message) string           { return MessageID(r.to, m) }
func (r receiver) Same(queued, m Message) bool {
	return r.ID(queued) == r.ID(m) || SameLegacyContinuation(queued, m)
}
func (r receiver) Lines() *Lines[Message]   { return &r.b.st.Queue }
func (r receiver) To() string               { return r.to }
func (r receiver) Quiet() []Message         { return r.b.st.Later[r.to] }
func (r receiver) SetQuiet(quiet []Message) { Put(&r.b.st.Later, r.to, quiet) }
func (r receiver) Queued(m Message, depth int) Message {
	m.QueuedAt, m.Depth = r.now, depth
	return m
}
func (r receiver) Tier(m Message) int   { return m.Tier() }
func (r receiver) Tried(m Message) bool { return m.pinned() }
func (r receiver) Sending() bool        { return r.b.sending.Sending(r.to) }
func (r receiver) Busy() bool           { return r.Sending() || r.b.carries.HasOwnerInFlight(r.to, r.now) }
func (r receiver) Reserved(quiet []Message) bool {
	return keptwatch.AnyCarried(r.b.st.LaterSends, func(c Carry) []Message { return c.Items }, quiet, sameKept)
}
func (r receiver) OwnRows() bool { return r.b.laterStore() != nil }
func (r receiver) Save() error   { return r.b.save() }
func (r receiver) Reload()       { r.b.loaded = false }
func (r receiver) DeleteRows(quiet []Message) bool {
	return keptwatch.PersistSweep(r.b.runCtx(), r.b.laterStore(), keptwatch.CollectLaterIDs(quiet, laterID), nil, nil, r.b.observe)
}
func (r receiver) UpdateRows(quiet []Message) bool {
	return keptwatch.PersistSweep(r.b.runCtx(), r.b.laterStore(), nil, nil, keptwatch.EncodeKept(r.to, quiet, laterID, encodeLaterRow), r.b.observe)
}
func (r receiver) SaveReleased(ctx context.Context, quiet []Message) error {
	b := r.b
	saved := b.st
	saved.Later, saved.LaterSends = nil, nil
	rev, err := keptwatch.PromoteRelayLater(ctx, b.store(), &b.rows, stateKey, r.to, keptwatch.CollectLaterIDs(quiet, laterID), b.rev, saved)
	if err != nil {
		return err
	}
	b.persisted, b.rev = cloneState(saved), rev
	return nil
}

// SenderExempt reports whether sender bypasses the per-sender wake cap: the owner's main conversation and a
// direction leader fan out by role. Ordinary conversations keep the cap. The hub supplies the main conversation and
// the leader predicate because the ledger itself knows only the relay state.
func SenderExempt(main, sender string, leader bool) bool {
	return sender != "" && (main == sender || leader)
}

// PromoteDue moves what sender's due deferred wakes keep for target into target's queue, past sender's wake cap and the
// limits of route.
func (b *Ledger) PromoteDue(ctx context.Context, sender, target string, now time.Time, route Route, exempt bool) Woken {
	at := receiver{b: b, to: target, now: now.UTC()}
	route.Queue = true
	return NewReceiver(&b.mu, at).Wake(ctx, &quietWake{receiver: at, sender: sender, route: route, exempt: exempt}, at.now)
}

// HasDeferred reports whether a message of sender's that is to wake target waits, also when that cannot be read.
func (b *Ledger) HasDeferred(ctx context.Context, target, sender string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.load(ctx) || slices.ContainsFunc(b.st.Later[target], func(m Message) bool { return m.From == sender && m.DeferredWake })
}

// quietWake is the messages of sender's that wake the receiver at their time: keptwatch's, under the sender's wake cap and
// relay limits (Waking).
type quietWake struct {
	receiver
	sender string
	route  Route
	exempt bool      // main conversation or direction leader: no per-sender wake cap
	woke   time.Time // when sender woke the receiver before, if again
	again  bool
	hops   map[string]hop
	sent   []time.Time
}

func (w *quietWake) Due(quiet []Message) (due, rest []Message, next time.Time) {
	return keptwatch.Due(quiet, w.sender, w.now, wakeOf)
}

func (w *quietWake) Message(due []Message) Message {
	title, text := keptwatch.Joined(due, func(m Message) (title, text string) { return m.FromTitle, m.Text })
	return Message{From: w.sender, FromTitle: title, Tool: "conversation_send", Text: text, At: due[0].At}
}

func (w *quietWake) TakeSlot() (next time.Time, ok bool) {
	if w.exempt {
		return time.Time{}, true
	}
	ok, w.woke, w.again, next = w.b.fanout.AdmitReturningPrev(w.sender, w.to, w.now)
	return next, ok
}

func (w *quietWake) ReturnSlot() { w.b.fanout.Restore(w.sender, w.to, w.woke, w.again, w.now) }

func (w *quietWake) Admit(m Message) (Message, error) {
	b := w.b
	w.hops, w.sent = maps.Clone(b.st.Hops), slices.Clone(b.sent[[2]string{w.sender, w.to}])
	adm, err := b.reserve(w.route, w.sender, w.to, w.now)
	if err != nil {
		return Message{}, err
	}
	supervisequeue.Left(b.held(&b.st), w.to, b.st.Queue.of(w.to), b.sender(w.to), false)
	m.Hop, m.Answer, m.Due, m.QueuedAt, m.Depth = adm.Hop, adm.Answer, adm.Due.UTC(), w.now, b.st.Queue.Waiting(w.to)+1
	return m, nil
}

func (w *quietWake) Withdraw() {
	w.b.st.Hops = w.hops
	Put(&w.b.sent, [2]string{w.sender, w.to}, w.sent)
}

func (w *quietWake) Refused(quiet []Message, why error) (kept, changed []Message) {
	kept, changed = keptwatch.Unwoken(quiet, w.sender, w.now, wakeOf, Message.KeptUnwoken)
	for _, m := range changed {
		w.b.noteKept(keptwatch.WakeRefused, w.to, m, why.Error())
	}
	return kept, changed
}

func wakeOf(m Message) (from string, waits bool, at time.Time) {
	return m.From, m.DeferredWake, m.WakeAt
}

// ReleaseKept moves everything kept for id into its queue as one message, and returns what that was. ErrInFlight: id is
// busy; ErrReserved: a send under way carries some of it.
func (b *Ledger) ReleaseKept(ctx context.Context, id string, loc *time.Location, language string) ([]Message, error) {
	at := receiver{b: b, to: id, now: time.Now().UTC()}
	return NewReceiver(&b.mu, at).Release(ctx, &quietRelease{receiver: at, loc: loc, language: language})
}
