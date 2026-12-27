package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// The flows still in the assistant root look at the items, and change them, under the book's lock. They reach them
// through inboxHeldBook alone, so this file is all there is to take away: each function that uses it is listed by name with
// the step of #43790 that moves it, and with the last one the file goes.

// inboxHeldBook is the book while its items' lock is held. It stays valid only until Release.
type inboxHeldBook struct{ book *inboxLedger }

// Hold keeps the items still until Release, and waits for whoever holds them now. Nothing may wait or call out
// in between.
func (b *inboxLedger) Hold() { b.mu.Lock() }

// TryHold is Hold for a caller that must not wait; false when the items are held.
func (b *inboxLedger) TryHold() bool { return b.mu.TryLock() }

// Release ends the hold.
func (b *inboxLedger) Release() { b.mu.Unlock() }

// Held is the hold under way, the caller's own or that of the function that called it. Asking without one is a defect.
func (b *inboxLedger) Held() inboxHeldBook {
	if !b.mu.held {
		defect.Raise("ledger.Book.Held", "nobody holds the items")
	}
	return inboxHeldBook{book: b}
}

// Items are the live items by id. Only the book adds and removes them.
func (h inboxHeldBook) Items() map[string]*InboxItem { return h.book.items }

// Round is the running round; nil when none runs.
func (h inboxHeldBook) Round() *inboxRound { return h.book.batch }

// Memo is the list's kept bytes.
func (h inboxHeldBook) Memo() *inboxview.ListMemo[InboxItem] { return &h.book.listMemo }

// Mutes, Policies and RuleVisibility are the user's rules, and what the rules an extension made may see.
func (h inboxHeldBook) Mutes() []InboxMute { return h.book.mutes }

func (h inboxHeldBook) Policies() []InboxPolicy { return h.book.policies }

func (h inboxHeldBook) RuleVisibility() *inboxcontext.RuleVisSnapshot { return &h.book.extRuleVis }

func (h inboxHeldBook) SetRuleVisibility(v inboxcontext.RuleVisSnapshot) { h.book.extRuleVis = v }

// Filing says whether a filing of the item has not settled yet, FilingHolds whether the item still shows that filing's
// mark, and FilingCloses whether that filing also ends the item's conversation.
func (h inboxHeldBook) Filing(id string) bool { return h.book.filing[id] != nil }

func (h inboxHeldBook) FilingHolds(id string) bool {
	w := h.book.filing[id]
	return w != nil && h.book.holdsFiling(w)
}

func (h inboxHeldBook) FilingCloses(id string) bool {
	return h.FilingHolds(id) && h.book.filing[id].close
}

// ReopenPending says whether a filed item may come back open once the requests under way settle: one of them reopens it,
// or its stored row is still open.
func (h inboxHeldBook) ReopenPending(it *InboxItem) bool {
	if !h.FilingHolds(it.ID) {
		return false
	}
	for w := h.book.filing[it.ID]; w != nil && (!w.settled || w.failed); w = w.previousWrite {
		if !w.settled && w.applied.DoneAt == nil {
			return true
		}
	}
	committed, _ := h.book.filingSnapshot(it, nil)
	return committed.Open()
}

// Closing says whether a write that ends the item's conversation has not settled, and KeepsPlace whether the
// conversation still takes a place until then.
func (h inboxHeldBook) Closing(it *InboxItem) bool { return h.book.closing.Decision(it) != nil }

func (h inboxHeldBook) KeepsPlace(it *InboxItem) bool { return h.book.closing.Held(it) }

// Close ends the item's conversation with the write that comes next; Stop also interrupts it once that is stored.
func (h inboxHeldBook) Close(it *InboxItem) { h.book.closing.Begin(it, it.ConversationRunning()) }

func (h inboxHeldBook) Stop(it *InboxItem, conversation inboxautoagent.HardBrakeTarget) {
	h.book.closing.Stage(it, conversation)
}

// Acting says whether an accepted action of the item is being started. Act marks it and Acted ends that: two starts of
// one item cannot overlap.
func (h inboxHeldBook) Acting(id string) bool { return h.book.acting[id] }

func (h inboxHeldBook) Act(id string) { h.book.acting[id] = true }

func (h inboxHeldBook) Acted(id string) { delete(h.book.acting, id) }
