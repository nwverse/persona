package relay

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	stateKey     = "assistant.relay"
	writeTimeout = 5 * time.Second
	HopMemory    = time.Hour          // a hop count older than this no longer counts (the user has moved on)
	spawnedKeep  = 7 * 24 * time.Hour // how long a spawned conversation is followed: one that has not ended a turn by then is the owner's
)

// state is what is saved: the messages that wait, how far each conversation's current work is from the user, and what goes
// with them in one write. The fields are exported for the encoding and the per-conversation rows alone.
type state struct {
	// DeploymentFailures is admitted atomically with the wake relay; fingerprints expire after 24 hours.
	DeploymentFailures map[string]time.Time `json:"deployment_failures,omitempty"`
	CardWakes          map[string]CardWake  `json:"card_wakes,omitempty"`
	Queue              Lines[Message]       `json:"queue,omitempty"` // by receiver
	Hops               map[string]hop       `json:"hops,omitempty"`  // by conversation: the hop of the message it is working on
	// SupervisePending: gathered supervision signals not yet delivered or admitted to Queue. It closes the restart
	// window between the two.
	SupervisePending map[string]supervisequeue.Signal `json:"supervise_pending,omitempty"`
	// LegacyBackground: LegacyKey(conversation, todo) whose pre-#5732 supervision notice really reached that conversation.
	LegacyBackground map[string]bool `json:"legacy_background,omitempty"`
	// Spawned: the conversations conversation_new opened, by id, until they report back or their parent is told.
	Spawned map[string]spawn `json:"spawned,omitempty"`
	// Spoke: when the owner last sent each conversation a message, kept for Timing.Present.
	Spoke map[string]time.Time `json:"spoke,omitempty"`
	// Later: by receiver, what conversation_send with wake: false kept for it, to go in with its next delivered message.
	Later map[string][]Message `json:"later,omitempty"`
	// LaterSends freezes quiet-message context for retries under one delivery ID: an assistant.send once_id or a scoped
	// owner client_msg_id.
	LaterSends map[string]Carry `json:"later_sends,omitempty"`
	// Handed: by direction's lead conversation, when a hand-over of the owner's quoted words last went into it.
	Handed map[string]time.Time `json:"handed,omitempty"`
	// Fanout: by sender and target, when sender last woke target by conversation_send within keptwatch.Window.
	Fanout map[string]map[string]time.Time `json:"fanout,omitempty"`
	// KeptNotes: kept messages whose senders are still to be told (keptwatch, #22428); an older version drops them.
	KeptNotes []keptwatch.Note `json:"kept_notes,omitempty"`
	// SetupNotified: by conversation, the setup failures its owner was told of once, and the senders told of each.
	SetupNotified map[string][]string `json:"setup_notified,omitempty"`
	// ConsumedConclusions durably remembers consumed routine_done OnceIDs when schedule marker persistence fails.
	ConsumedConclusions map[string]time.Time `json:"consumed_conclusions,omitempty"`
}

func (st *state) normalize() {
	if st.Queue == nil {
		st.Queue = Lines[Message]{}
	}
	writerlease.EnsureMap(&st.Hops)
	writerlease.EnsureMap(&st.Spawned)
	writerlease.EnsureMap(&st.LegacyBackground)
	writerlease.EnsureMap(&st.SupervisePending)
}

// LegacyKey names the evidence that an old background supervisor conversation was told of a to-do.
func LegacyKey(conversation, todoID string) string { return conversation + "|" + todoID }

// store is where the state is saved now, nil without one.
func (b *Ledger) store() Storage { return b.hosts.Persistence.RelayStorage() }

// laterStore is the store when it keeps the quiet messages in rows of their own.
func (b *Ledger) laterStore() keptwatch.LaterStore {
	ls, _ := b.store().(keptwatch.LaterStore)
	return ls
}

// load reads the state unless it is in memory; b.mu is held. A state that cannot be read is no empty one: false.
func (b *Ledger) load(ctx context.Context) bool {
	if b.loaded {
		return true
	}
	b.retry.Clear() // a pending save must not cross a reload after an uncertain commit
	var rs state
	var rev int64
	if st := b.store(); st != nil {
		var err error
		if rev, err = b.rows.Load(ctx, st, stateKey, &rs); err != nil {
			b.logf("load conversation relay: %v", err)
			return false
		}
	}
	rs.normalize()
	rs.Queue.Mended(func(to string, m Message) Message {
		if m.Continuation && m.OnceID == "" {
			m.OnceID = LegacyMessageID(to, m) // Keep the ID an older manager may already have sent.
		}
		b.hosts.Recovery.RestoreMessage(to, m)
		return m
	})
	// Upgrade an old queue in place: structured signals are exact; a pre-signals message still carries its todo ids.
	for conversation, queue := range rs.Queue.Each() {
		for _, msg := range queue {
			if msg.Tool == SuperviseTool {
				for _, todo := range b.hosts.Recovery.LegacyBackground(conversation, msg) {
					rs.LegacyBackground[LegacyKey(conversation, todo)] = true
				}
			}
		}
	}
	own := b.laterStore() != nil
	if own && !b.loadLater(ctx, &rs) {
		return false
	}
	persisted := cloneState(rs)
	if own {
		persisted.Later, persisted.LaterSends = nil, nil
	}
	b.rows.SetExcludedHead(own, "later", "later_sends")
	b.st, b.rev, b.persisted, b.loaded = rs, rev, persisted, true
	if len(rs.Fanout) > 0 {
		b.fanout.Merge(rs.Fanout, time.Now())
	}
	// Reloading after an uncertain answer commit or handover restore must never overwrite maps already populated.
	writerlease.EnsureMap(&b.sent)
	writerlease.EnsureMap(&b.retiring)
	if b.holds == nil {
		b.holds = supervisequeue.HoldTimers{}
	}
	writerlease.EnsureMap(&b.passing)
	writerlease.EnsureMap(&b.woke)
	writerlease.EnsureMap(&b.quoted)
	writerlease.EnsureMap(&b.roundsFrom)
	writerlease.EnsureMap(&b.ownerTurns)
	return true
}

func (b *Ledger) loadLater(ctx context.Context, rs *state) (ok bool) {
	rs.Later, rs.LaterSends, ok = keptwatch.Load[Message, Carry](ctx, b.laterStore(), decodeLaterRow, b.logf)
	return ok
}

func (b *Ledger) writeCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(b.runCtx()), writeTimeout)
}

// save writes the state now. The write does not end with the hub's run: a stop saves what it knows.
func (b *Ledger) save() error { return b.write(context.WithoutCancel(b.runCtx())) }

// saveSoon is save, tried again later when that fails; it returns what the first write met.
func (b *Ledger) saveSoon() error {
	bound := b.hosts.Persistence.RelayLease()
	err := b.save()
	if err != nil {
		b.retrySave(bound, err)
	}
	return err
}

func (b *Ledger) retrySave(bound *db.ManagerWriterLease, err error) {
	b.retry.Schedule(b.runCtx(), bound, err, ResaveAfter, &b.mu, b.hosts.Persistence.RelayLease, func() bool { return b.loaded },
		b.track, b.done, b.write)
}

func (b *Ledger) write(ctx context.Context) error {
	// An uncertain answer commit may have added a durable relay while this cache was invalidated.
	if !b.loaded {
		return errors.New("the relay queue is not loaded")
	}
	if b.store() == nil {
		return nil
	}
	now := time.Now()
	maps.DeleteFunc(b.st.Hops, func(_ string, h hop) bool { return now.Sub(h.At) > HopMemory })
	maps.DeleteFunc(b.st.Spoke, func(id string, at time.Time) bool {
		return now.Sub(at) >= b.Timings().Present && b.st.Queue.Waiting(id) == 0
	})
	maps.DeleteFunc(b.st.Spawned, func(_ string, c spawn) bool { return now.Sub(c.At) > spawnedKeep })
	if b.laterStore() == nil {
		b.pruneAll(now)
	}
	maps.DeleteFunc(b.st.CardWakes, func(_ string, w CardWake) bool { return now.Sub(w.Msg.At) >= cardpolicy.CardWakeKeep })
	b.st.Fanout = b.fanout.Snapshot(now)
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	_, err := b.commit(ctx, b.st, nil)
	if err != nil {
		b.logf("save conversation relay: %v", err)
	} else {
		b.retry.Clear()
	}
	return err
}
