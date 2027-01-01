package relay

import (
	"cmp"
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// Timing is how long the owner's presence in a conversation holds other messages.
type Timing = timingRecord

type timingRecord struct{ Present, Decision, Start, MaxTurn time.Duration }

// usual are the limits in use without others: a scheduled run waits for the owner's presence after their last message, at
// most Decision from its due time; a round of theirs that shows no work within Start is over, and so is one without a turn
// end after MaxTurn, which new input refreshes.
var usual = Timing{Present: 2 * time.Minute, Decision: 5 * time.Minute, Start: time.Minute, MaxTurn: 30 * time.Minute}

// Timings are the limits now.
func (b *Ledger) Timings() Timing {
	if b.limits != nil {
		if v := b.limits.Load(); v != nil {
			return *v
		}
	}
	return usual
}

// ownerTurn is a round the owner is on (#6394).
type ownerTurn struct {
	clientMsgID       string    // latest owner input, when identified by the sending device
	at                time.Time // when the owner last spoke during it; a later message refreshes the safety limits
	working           bool      // a session list showed the round working
	workingSinceInput bool      // a list showed work since the owner's latest input
	agyStatusUnknown  bool      // the companion can serialize a non-steering send when its status is uncertain
}

// OwnerSpoke: the user sent a message to conversation id, which works for them again. What had been handed to it, and how
// far from them it worked, is over, and what waited for its setup is tried again.
func (b *Ledger) OwnerSpoke(id string, clientMsgID ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return
	}
	b.spoke(id, time.Now(), clientMsgID...)
	b.held(&b.st).RetryNow(id)
	b.tries.Spoken(id)
	delete(b.st.Hops, id)
	delete(b.st.Handed, id)       // what they ask for there starts as they ask
	b.roundsFrom[id] = time.Now() // its round trips count from here (#10400)
	b.saveRows(id)
}

func (b *Ledger) spoke(id string, now time.Time, clientMsgID ...string) {
	if b.st.Spoke == nil {
		b.st.Spoke = map[string]time.Time{}
	}
	b.st.Spoke[id] = now.UTC()
	turn := b.ownerTurns[id]
	turn.at = now.UTC()
	turn.clientMsgID = cmp.Or(clientMsgID...)
	turn.workingSinceInput = false
	turn.agyStatusUnknown = false
	if b.ownerTurns == nil {
		b.ownerTurns = map[string]ownerTurn{}
	}
	b.ownerTurns[id] = turn
}

// ScheduledWake: a scheduled run went into conversation id, which starts a new chain, as a message of the user's would, but
// at most once in RateWindow.
func (b *Ledger) ScheduledWake(id string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return
	}
	if _, ok := b.st.Hops[id]; !ok {
		return // on the user's own chain already
	}
	if at, ok := b.woke[id]; ok && now.Sub(at) < RateWindow {
		return
	}
	b.woke[id] = now
	delete(b.st.Hops, id)
	b.saveSoon()
}

// ObserveOwners ends the rounds of the owner's that list, a node's sessions, shows to be over.
func (b *Ledger) ObserveOwners(list []proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.observeOwners(list, b.now())
}

func (b *Ledger) observeOwners(list []proto.Session, now time.Time) {
	limits := b.Timings()
	b.sending.Observe(list, now)
	if len(b.ownerTurns) == 0 {
		return
	}
	maps.DeleteFunc(b.ownerTurns, func(_ string, turn ownerTurn) bool { return now.Sub(turn.at) > limits.MaxTurn })
	for i := range list { // by index: a range value copies every (large) session it passes
		c := &list[i]
		id, status := c.SessionID, c.Status
		turn, ok := b.ownerTurns[id]
		if !ok {
			continue
		}
		switch {
		case status == proto.StatusWorking:
			turn.working = true
			turn.workingSinceInput = true
		case status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusInterrupted || status == proto.StatusOffline:
			if turn.working || now.Sub(turn.at) > limits.Start || supervisequeue.IdleParkedRuntimeQueue(*c) {
				delete(b.ownerTurns, id)
				continue
			}
		}
		turn.agyStatusUnknown = turn.workingSinceInput && status == proto.StatusUnknown && !c.Starting && c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.HostAgy && c.Agent == "agy"
		b.ownerTurns[id] = turn
	}
}

// Presence is when the owner last spoke in each conversation they are present in at now; nil when that cannot be read.
func (b *Ledger) Presence(now time.Time) map[string]time.Time {
	limits := b.Timings()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return nil
	}
	present := map[string]time.Time{}
	for id, spoke := range b.st.Spoke {
		if now.Sub(spoke) < limits.Present {
			present[id] = spoke
		}
	}
	for id, turn := range b.ownerTurns {
		if now.Sub(turn.at) < limits.MaxTurn && turn.at.After(present[id]) {
			present[id] = turn.at
		}
	}
	return present
}

// OwnerTurnActive reports whether the owner is on a round in the session now.
func (b *Ledger) OwnerTurnActive(sessionID string, now time.Time) bool {
	if sessionID == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	turn, ok := b.ownerTurns[sessionID]
	if !ok {
		return false
	}
	limits := b.Timings()
	limit := turn.at.Add(limits.Start)
	if turn.working {
		limit = turn.at.Add(limits.MaxTurn)
	}
	if now.Before(limit) {
		return true
	}
	delete(b.ownerTurns, sessionID)
	return false
}

// ReleaseStaleTurn ends a round of the owner's in to that a send tried at tried was still held by, though c, to's idle
// session, shows none. A round that started after the try goes on.
func (b *Ledger) ReleaseStaleTurn(to string, tried time.Time, c proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if turn, ok := b.ownerTurns[to]; ok && turn.at.Before(tried) &&
		(supervisequeue.IdleParkedRuntimeQueue(c) || !turn.working && tried.Sub(turn.at) > b.Timings().Start) {
		delete(b.ownerTurns, to)
	}
}

// ReleaseUnstartedTurn ends the round that the owner's message clientMsgID began, since it did not go in. A later one of
// theirs, or one at work, goes on.
func (b *Ledger) ReleaseUnstartedTurn(id, clientMsgID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if turn := b.ownerTurns[id]; clientMsgID != "" && turn.clientMsgID == clientMsgID && !turn.working {
		delete(b.ownerTurns, id)
	}
}

// TakeWaitingNotice tells sessionID's agent of the owner's verified quotes that wait for it and that it was not shown yet,
// but for those exclude knows of; "" for none. exclude is asked under the lock.
func (b *Ledger) TakeWaitingNotice(sessionID string, now time.Time, exclude func(Message) bool) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var quotes inturn.Quotes
	for _, m := range b.st.Queue.of(sessionID) {
		if m.Quote == nil || exclude != nil && exclude(m) {
			continue
		}
		at := m.At
		if at.IsZero() {
			at = m.QueuedAt
		}
		quotes.Add(MessageID(sessionID, m), m.From, m.FromTitle, m.Quote.Text, at)
	}
	return quotes.Notice(&b.announced, sessionID, now)
}
