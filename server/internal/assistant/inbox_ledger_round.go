package assistant

import (
	"bytes"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// inboxRound is what one collection starts and changes: the new items with the source each came from, the sources it read,
// and its writes of the items it changes (roundWrite). A scoped round recovers named activities only, even when it
// matched none: nothing outside its selection may change. Every method but begin's runs under b.mu, and a nil round,
// when no collection runs, has started nothing.
type inboxRound struct {
	items      map[string]*InboxItem
	ordered    []*InboxItem
	from       map[string]string // of the new items that wait to be let in, the source
	read       map[string]string // the sources read, with their names
	registered map[string]string // the sources there were; nil: not said, every source kept
	writes     map[string]*inboxWrite
	silent     map[*InboxItem]struct{} // cursor-only writes, saved without announcing new activity
	only       map[string]bool
}

// beginRound starts the running round; the caller holds the rounds.
func (b *inboxLedger) beginRound(scoped bool) *inboxRound {
	r := &inboxRound{items: map[string]*InboxItem{}, from: map[string]string{}, read: map[string]string{}, writes: map[string]*inboxWrite{}}
	if scoped {
		r.only = map[string]bool{}
	}
	b.batch = r
	return r
}

// endRound ends it: what the round did not let in stays the caller's.
func (b *inboxLedger) endRound() { b.batch = nil }

// holdRounds keeps a collection from being applied until releaseRounds.
func (b *inboxLedger) holdRounds() { b.running.Lock() }

func (b *inboxLedger) releaseRounds() { b.running.Unlock() }

// takeRound says whether round seq of the hub's run epoch is newer than the last one applied, and which that was. A
// round without a number is always taken. The caller holds the rounds.
func (b *inboxLedger) takeRound(epoch string, seq uint64) (last uint64, ok bool) {
	if seq == 0 {
		return b.seq, true
	}
	if epoch == b.epoch && seq <= b.seq {
		return b.seq, false
	}
	b.epoch, b.seq = epoch, seq
	return seq, true
}

// Stage keeps a new item aside until it is let in; from is its source when it waits for that, "" when only its route is
// still looked up.
func (r *inboxRound) Stage(it *InboxItem, from string) {
	if from != "" {
		r.from[it.ID] = from
	}
	r.items[it.ID] = it
	r.ordered = append(r.ordered, it)
}

func (r *inboxRound) started(id string) bool { return r != nil && r.items[id] != nil }

// Started says whether the round keeps a new item id aside.
func (r *inboxRound) Started(id string) bool { return r.started(id) }

// Staged are the items kept aside, in the order they came.
func (r *inboxRound) Staged() []*InboxItem { return r.ordered }

// WaitsFrom is the source of an item that waits to be let in, "" for any other.
func (r *inboxRound) WaitsFrom(id string) string { return r.from[id] }

// ReadSource is the name of a source the round read.
func (r *inboxRound) ReadSource(id string) (name string, ok bool) {
	name, ok = r.read[id]
	return name, ok
}

// SetSources says which sources there are; KnowsSource is false for one that is gone.
func (r *inboxRound) SetSources(names map[string]string) { r.registered = names }

func (r *inboxRound) KnowsSource(id string) bool {
	_, there := r.registered[id]
	return r.registered == nil || there
}

// Scoped says that the round recovers named activities only.
func (r *inboxRound) Scoped() bool { return r != nil && r.only != nil }

// Select adds an item to a scoped round's selection; Selection is nil for a round that is not scoped.
func (r *inboxRound) Select(id string) { r.only[id] = true }

func (r *inboxRound) Selection() map[string]bool { return r.only }

// Silently has an item saved without announcing it, unless the round changes more of it.
func (r *inboxRound) Silently(it *InboxItem) {
	if r == nil {
		return
	}
	if r.silent == nil {
		r.silent = map[*InboxItem]struct{}{}
	}
	r.silent[it] = struct{}{}
}

// Creates says whether the round's write of item id made it.
func (r *inboxRound) Creates(id string) bool {
	return r != nil && r.writes[id] != nil && r.writes[id].prev == nil
}

// Changing says that the running step still changes the item: its write is not settled.
func (r *inboxRound) Changing(it *InboxItem) bool {
	w := r.writes[it.ID]
	return w != nil && w.it == it && w.applied == nil
}

// readSource notes that the running round read a source: its held-back count is recomputed after the round.
func (b *inboxLedger) readSource(id, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.batch != nil {
		b.batch.read[id] = name
	}
}

// A collection round (InboxCollected) is written the same way (#91). It changes items in steps, and some steps let
// b.mu go before they change anything (a source is asked for a text or a settling meanwhile), so each
// step takes the round's write of an item before it changes the item (roundWrite, roundNew) and settles those
// writes before it lets b.mu go (settleRound). A write that still holds at a later step is taken up again, its
// snapshot staying what the row held before the round; an item something else moved in between gets a new write
// from there, the other move saving what the round had done before. Undoing is safe because the sources hand the
// same things in again, every round. What is undone comes back with the next one.

// roundWrite is called before the running round changes an item, under b.mu; outside a round it does nothing.
func (b *inboxLedger) roundWrite(it *InboxItem) {
	r := b.batch
	if r == nil {
		return
	}
	if w := r.writes[it.ID]; w != nil && w.it == it {
		if w.applied == nil { // this step changed it already
			return
		}
		if b.roundHolds(w) {
			w.applied = nil
			return
		}
	}
	r.writes[it.ID] = beginWrite(it)
}

// roundNew stands for an item the running round creates, under b.mu: undone, it is forgotten.
func (b *inboxLedger) roundNew(it *InboxItem) {
	if r := b.batch; r != nil {
		r.writes[it.ID] = newWrite(it)
	}
}

// settleRound settles what the running round's step changed, under b.mu, before the step lets it go.
func (b *inboxLedger) settleRound() {
	if r := b.batch; r != nil {
		for _, w := range r.writes {
			if w.applied == nil {
				b.settle(w)
			}
		}
	}
}

// roundHolds is holds for a write of the running round, whose new plugin items wait in its batch. Under b.mu.
func (b *inboxLedger) roundHolds(w *inboxWrite) bool {
	if r := b.batch; r != nil && r.items[w.it.ID] == w.it {
		return b.markOf(w.it.ID) == w.gen && bytes.Equal(record.StateOf(w.it), w.applied)
	}
	return b.holds(w)
}

// roundMuted takes the filings of the round's mutes (applyMutes) into its writes, under b.mu, for its last step: an
// item the round changed already keeps the round's write, whose snapshot is from before both.
func (b *inboxLedger) roundMuted(ws []*inboxWrite) []*InboxItem {
	r := b.batch
	out := make([]*InboxItem, 0, len(ws))
	for _, w := range ws {
		if cur := r.writes[w.it.ID]; cur == nil || cur.it != w.it || cur.applied != nil {
			w.applied = nil
			r.writes[w.it.ID] = w
		}
		out = append(out, w.it)
	}
	return out
}

// roundSaved is the running round's writes of the items it saves now, once settled; under b.mu. The new plugin
// items that wait for the model are admission's to write (admit).
func (b *inboxLedger) roundSaved(changed []*InboxItem) []*inboxWrite {
	r := b.batch
	var ws []*inboxWrite
	taken := map[*inboxWrite]bool{}
	for _, it := range changed {
		if w := r.writes[it.ID]; w != nil && w.it == it && !taken[w] {
			taken[w] = true
			ws = append(ws, w)
		}
	}
	return ws
}

// roundSilent takes the items to save silently into the round's writes, under b.mu.
func (b *inboxLedger) roundSilent() {
	for it := range b.batch.silent {
		b.roundWrite(it)
	}
}

// settleSilent settles the silent writes of items that are not in changed, so that a rollback preserves what the owner
// does while b.mu is let go. The others settle with the rest of the round. Under b.mu.
func (b *inboxLedger) settleSilent(changed []*InboxItem) {
	r := b.batch
	if len(r.silent) == 0 {
		return
	}
	items := make(map[*InboxItem]bool, len(changed))
	for _, it := range changed {
		items[it] = true
	}
	for it := range r.silent {
		if !items[it] && r.Changing(it) {
			b.settle(r.writes[it.ID])
		}
	}
}

// roundWrites settles the round and hands over what it has to save: the silent items not in changed, and the writes
// of both. Under b.mu.
func (b *inboxLedger) roundWrites(changed []*InboxItem) (silent []*InboxItem, ws []*inboxWrite) {
	b.settleRound()
	ws = b.roundSaved(changed)
	for _, it := range changed {
		delete(b.batch.silent, it)
	}
	for it := range b.batch.silent {
		silent = append(silent, it)
	}
	return silent, append(ws, b.roundSaved(silent)...)
}
