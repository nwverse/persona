package relay

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// spawn is a conversation conversation_new opened: by which conversation and when; whether it reported back with
// conversation_send, and whether its parent was told it did not (or that it failed).
type spawn struct {
	Parent     string    `json:"parent"`
	PinMachine string    `json:"pin_machine,omitempty"` // request owner approval once the first turn ends
	At         time.Time `json:"at"`
	Reported   bool      `json:"reported,omitempty"`
	Noticed    bool      `json:"noticed,omitempty"`
}

// Spawned follows conversation sid, which parent opened with a message of that hop, until it reports back: a turn of it
// that fails, or ends without a word, is told to parent (SettleSpawn). pin is the computer it is to be pinned on after its
// first turn, "" for no; pinned: that is saved.
func (b *Ledger) Spawned(ctx context.Context, sid, parent, pin string, hops int) (pinned bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return false
	}
	now := time.Now().UTC()
	b.st.Hops[sid] = hop{Hop: hops, At: now, From: parent} // its report back is the answer
	b.st.Spawned[sid] = spawn{Parent: parent, At: now, PinMachine: pin}
	if pin != "" {
		return b.save() == nil
	}
	b.saveSoon()
	return false
}

// PinSpawn takes the request to pin sid, whose turn ended on machine, once, and returns who opened it.
func (b *Ledger) PinSpawn(ctx context.Context, machine, sid string) (parent string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return "", false
	}
	c := b.st.Spawned[sid]
	if c.PinMachine == "" || c.PinMachine != machine {
		return "", false
	}
	before := c
	c.PinMachine = ""
	b.st.Spawned[sid] = c
	if err := b.save(); err != nil {
		b.st.Spawned[sid] = before
		return "", false
	}
	return c.Parent, true
}

// ReportSpawn: conversation from sent a message to to; when from is a conversation to opened, it reported back.
func (b *Ledger) ReportSpawn(from, to string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return
	}
	c, ok := b.st.Spawned[from]
	if !ok || c.Parent != to || c.Reported {
		return
	}
	c.Reported = true
	b.st.Spawned[from] = c
	b.saveSoon()
}

// SettleSpawn: a turn of sid ended. ok: parent, who opened it, is to be told now, once, that it failed or never reported.
func (b *Ledger) SettleSpawn(ctx context.Context, sid string, failed bool) (parent string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return "", false
	}
	c, followed := b.st.Spawned[sid]
	if !followed || c.Noticed || !failed && c.Reported {
		return "", false
	}
	c.Noticed = true // one notice, whatever comes of it
	b.st.Spawned[sid] = c
	b.saveSoon()
	return c.Parent, true
}

// ReserveHandover: a hand-over of the owner's words is about to be sent into to, a direction's lead, which waits from now
// on. fresh: it did not wait before. undo takes that back, for a send that surely was not taken, and reports whether it did:
// not when the lead waits for a later one, or the owner wrote there meanwhile.
func (b *Ledger) ReserveHandover(to string) (fresh bool, undo func() bool) {
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return false, func() bool { return false }
	}
	_, had := b.st.Handed[to]
	if b.st.Handed == nil {
		b.st.Handed = map[string]time.Time{}
	}
	b.st.Handed[to] = now
	b.saveSoon()
	return !had, func() bool {
		if had {
			return false
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if at, ok := b.st.Handed[to]; !ok || !at.Equal(now) {
			return false
		}
		delete(b.st.Handed, to)
		b.saveSoon()
		return true
	}
}

// NoteHandover: a hand-over went into to, which waits for the owner unless it does already.
func (b *Ledger) NoteHandover(to string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return
	}
	if _, ok := b.st.Handed[to]; ok {
		return
	}
	if b.st.Handed == nil {
		b.st.Handed = map[string]time.Time{}
	}
	b.st.Handed[to] = time.Now().UTC()
	b.saveSoon()
}

// HandedOver: a hand-over of the owner's words was sent into id since the owner last wrote there.
func (b *Ledger) HandedOver(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return false
	}
	_, ok := b.st.Handed[id]
	return ok
}

// Delivered: msg went into to, which works on what it asks from now on, and returns who is to hear that what they sent goes
// in again. queued false: it went in with a tool's result, and is off the queue already.
func (b *Ledger) Delivered(ctx context.Context, to string, msg Message, queued bool) (resumed []string) {
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil
	}
	h := hop{Hop: msg.Hop, At: now, From: msg.From} // a request: its first message back is the answer (hopTo)
	if msg.Answer {
		// The answer to a question of its own: a request it works on is still to be answered.
		h.From = ""
		if old, ok := b.st.Hops[to]; ok && now.Sub(old.At) <= HopMemory {
			h.From = old.From
		}
	}
	b.st.Hops[to] = h
	queue := b.st.Queue.Of(to)
	if !queued {
		queue = append([]Message{msg}, queue...)
	}
	resumed, _ = supervisequeue.Took(b.held(&b.st), to, MessageID(to, msg), queue, b.sender(to), false)
	b.saveSoon()
	return resumed
}

// Withdraw takes the message with hand-over id out of to's queue, and answers once that is saved. false: it does not wait
// there, or a try of it may have gone in.
func (b *Ledger) Withdraw(to, id string) bool {
	return len(b.delivery().TakeSaved(context.Background(), to, func(m Message) bool { return m.Handover == id && !m.pinned() })) > 0
}
