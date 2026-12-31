package relay

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
)

// Storage is the settings store the ledger is saved in. What else a store can do (compare-and-set, rows of its own for
// quiet messages) is asked of the value itself, as of a store that is swapped later.
type Storage interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Persistence is where the ledger is saved and under which writer lease. Each call reads what holds now.
type Persistence interface {
	// RelayStorage is nil for a hub without a store.
	RelayStorage() Storage
	// RelayContext ends when the hub stops.
	RelayContext() context.Context
	RelayLease() *db.ManagerWriterLease
	ObserveRelayWrite(err error)
	Logf(format string, args ...any)
}

// Recovery is what others learn of the messages a restart finds waiting. It is called under the ledger's lock.
type Recovery interface {
	RestoreMessage(to string, msg Message)
	// LegacyBackground is the to-dos msg is evidence for that an old background supervisor was told of them.
	LegacyBackground(to string, msg Message) []string
}

// DrainHost starts the drains the ledger's timers ask for.
type DrainHost interface {
	RelayStopping() bool
	DrainConversation(machine, id string)
	// RetryGap is how long a conversation that did not take a message waits for the next try.
	RetryGap() time.Duration
}

// WakeSerial has one transcript reconciliation at a time for each conversation. It is taken before the ledger's lock.
type WakeSerial interface {
	BeginWakeCheck(to string) (done func())
}

// KeptEffects is what others do about quiet messages that were taken or dropped.
type KeptEffects interface {
	// MarkConclusions notes the finished runs among items on their schedules, and returns the ids it could not note. It is
	// called without the lock, before the messages are consumed.
	MarkConclusions(ctx context.Context, items []Message) (failed []string)
	// CancelWakes drops the wakes senders had set for to, and KeptChanged shows that less is kept: both without the lock.
	CancelWakes(ctx context.Context, to string, senders []string)
	KeptChanged(ctx context.Context)
	// Handoff records under the lock that a message kept for to since handed was taken or dropped.
	Handoff(to, event string, handed time.Time)
}

// Hosts is everybody the ledger works with.
type Hosts = hostsRecord

type hostsRecord struct {
	Persistence Persistence
	Recovery    Recovery
	Drains      DrainHost
	Serial      WakeSerial
	Kept        KeptEffects
}

// Ledger is every message that waits for a conversation, with all that is remembered of its delivery, and the only one
// that changes them. Each operation takes the lock, reads the state unless it is in memory, changes and saves it, and puts
// it back when that fails. Nothing it is given or returns can change it: a signal is copied with all it points to, and a queue
// is a copy, though what a message in it points to is shared and nobody writes to it. Who is asked under the lock is asked
// about one value, and is not shown a table (archguard's TestRelayStateAccess).
//
// The lock comes after those of the to-dos, the questions and the hand-overs, and before that of the cards. No node is
// called and nobody is told while it is held.
type Ledger struct {
	hosts  Hosts
	fanout *keptwatch.Woken
	now    func() time.Time
	limits *atomic.Pointer[Timing]

	mu        sync.Mutex
	loaded    bool
	rows      relayrows.Book // per-conversation storage of st, when in use
	st        state
	persisted state
	rev       int64
	stamp     uint64 // counts the whole saves, for a checkpoint that wrote without the lock
	retry     relayrows.Retry
	owed      bool // a withdrawal of everything is not saved yet

	inflight      sync.WaitGroup
	inflightCount atomic.Int64

	sent    map[[2]string][]time.Time // (from, to) -> when; in memory: a restart only resets the rate
	a2aSent map[[2]string][]time.Time // the same of A2A events: they count as round trips, not for the rate
	quoted  map[string]time.Time      // by target and quoted owner message, when a send carrying it went without counting (#10400)
	// roundsFrom is since when the round trips of a conversation count.
	roundsFrom map[string]time.Time
	woke       map[string]time.Time // when a scheduled run last started the conversation a new chain
	external   a2ahop.Ledger        // consumes verified local terminal turns

	sending   Occupancy
	tries     Attempts[Message]
	holds     supervisequeue.HoldTimers // by conversation: drains its queue again when the hold for the owner ends
	callbacks supervisequeue.HoldCallbacks
	setup     supervisequeue.SetupTracker
	offline   supervisequeue.OfflineTracker
	delivered supervisequeue.DeliveredTracker // guards retirement forwarding against concurrent delivery
	refusals  safetyrefusal.Gate

	// ownerTurns are the conversations whose round the owner is on (#6394).
	ownerTurns map[string]ownerTurn
	// announced has a "<session>/<message id>" for each verified owner quote an agent was shown while it waits.
	announced map[string]struct{}
	// retiring counts who moves a background rung away. It holds the rung against being picked, and is evidence for the
	// sweep that may migrate it. passing counts the short holds of its queue, which are no such evidence.
	retiring map[string]int
	passing  map[string]int

	carries keptwatch.CarryTrack // owner sends that carry quiet messages, and what they settled
	alerts  daemonalert.Book     // the rate of local daemon alerts; the queue itself is saved
	patrol  atomic.Pointer[reconcile.ConversationPatrol]
}

// New is the ledger that hosts keep, with fanout, the wakes of deferred senders, and clock (nil: time.Now). limits, when
// it holds any, are used in place of the usual ones.
func New(hosts Hosts, fanout *keptwatch.Woken, clock func() time.Time, limits *atomic.Pointer[Timing]) *Ledger {
	if clock == nil {
		clock = time.Now
	}
	return &Ledger{hosts: hosts, fanout: fanout, now: clock, limits: limits}
}

// Now is the clock the tries are timed by.
func (b *Ledger) Now() time.Time { return b.now() }

// EnsureLoaded reads the state unless it is in memory, and reports whether it is now.
func (b *Ledger) EnsureLoaded(ctx context.Context) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.load(ctx)
}

func (b *Ledger) logf(format string, args ...any) { b.hosts.Persistence.Logf(format, args...) }
func (b *Ledger) observe(err error)               { b.hosts.Persistence.ObserveRelayWrite(err) }
func (b *Ledger) runCtx() context.Context         { return b.hosts.Persistence.RelayContext() }

// track counts a delivery under way, which a stop waits for.
func (b *Ledger) track() {
	b.inflightCount.Add(1)
	b.inflight.Add(1)
}

func (b *Ledger) done() {
	b.inflightCount.Add(-1)
	b.inflight.Done()
}

// Go runs do, which a stop waits for.
func (b *Ledger) Go(do func()) {
	b.track()
	go func() {
		defer b.done()
		do()
	}()
}

// StopHolds ends every timer. Deliveries under way go on (AwaitDelivery).
func (b *Ledger) StopHolds() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.holds {
		b.holds.StopLocked(id)
	}
}

// AwaitDelivery returns once no delivery is under way.
func (b *Ledger) AwaitDelivery() { b.inflight.Wait() }

// InflightCount is how many deliveries are under way.
func (b *Ledger) InflightCount() int64 { return b.inflightCount.Load() }
