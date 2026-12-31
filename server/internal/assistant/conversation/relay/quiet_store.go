package relay

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// conversation_send with wake: false (#11614, #12867). Every turn of a supervising conversation re-reads its whole
// context, so a message that only acknowledges or informs should not start one. Such a message is kept for its
// receiver (assistant_relay_later / state.Later) and goes in, as a context block in front of it, with the next
// message delivered there for any other reason: a supervision message, another conversation's message, a scheduled
// follow-up, a notice, or an owner message sent with a client_msg_id from an app/web client (via assistant.send_params
// and settled on session.assistant_sent, or retried from undelivered). It never starts a turn of its own, costs no hop
// and no place in the relay rate, and is never guessed from its words. While kept, it shows above the composer
// (WaitingSenders) and clears once consumed.

const (
	keptMax         = 20
	keptExternalMax = 10
	// KeptFor is how long a message is kept for a receiver nothing else goes into.
	KeptFor      = 7 * 24 * time.Hour
	ownerCarried = 24 * time.Hour

	// RefusalNoticeTool and FailedRunTool mark a delivery that was refused and a scheduled run that failed.
	RefusalNoticeTool = "relay_refusal"
	FailedRunTool     = "schedule_failed"
)

var (
	// ErrLaterUnavailable and ErrLaterQueueFull: the message was not kept.
	ErrLaterUnavailable = errors.New("quiet-message relay state unavailable")
	ErrLaterQueueFull   = errors.New("quiet-message queue is full with internal relays")

	errKeptUnread = errors.New("cannot read quiet-message delivery state")
)

// Carry is the quiet context reserved before the first node write under a delivery ID (an assistant.send
// once_id or a scoped owner client_msg_id). For assistant.send once_ids, an empty reservation is also stored so a
// retry of a send that originally carried nothing does not consume newly arrived quiet messages; owner sends only
// store a reservation when quiet messages are actually carried and delete it once delivery is confirmed.
type Carry = carryRecord

type carryRecord struct {
	At      time.Time `json:"at"`
	Text    string    `json:"text,omitempty"`
	Items   []Message `json:"items,omitempty"`
	ItemIDs []int64   `json:"item_ids,omitempty"`
}

// clone is c with lists of its own. The messages in them stay what they are: nobody writes to what a message points to.
func (c Carry) clone() Carry {
	c.Items, c.ItemIDs = slices.Clone(c.Items), slices.Clone(c.ItemIDs)
	return c
}

func (c *Carry) UnmarshalJSON(data []byte) error {
	type alias Carry
	var raw alias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	raw.Items = keptwatch.BindLaterIDs(raw.Items, raw.ItemIDs, func(m *Message, id int64) { m.LaterID = id })
	*c = Carry(raw)
	return nil
}

func laterID(m Message) int64           { return m.LaterID }
func laterTool(m Message) string        { return m.Tool }
func laterOnceID(m Message) string      { return m.OnceID }
func laterQueuedAt(m Message) time.Time { return m.QueuedAt }
func carriedAt(c Carry) time.Time       { return c.At }
func external(m Message) bool           { return m.Tool == ExternalQuietTool }

// WakeSender is who has a wake set for the kept message m, "" for one without.
func WakeSender(m Message) string {
	if m.DeferredWake {
		return m.From
	}
	return ""
}

func encodeLaterRow(to string, msg Message) (db.RelayLaterRow, error) {
	return keptwatch.EncodeLaterRow(msg.LaterID, to, msg.Tool, msg.OnceID, msg.DeferredWake,
		msg.QueuedAt, msg.LookBy, msg.LookByTold, msg)
}

func decodeLaterRow(r db.RelayLaterRow) (Message, error) {
	var m Message
	if err := json.Unmarshal(r.Payload, &m); err != nil {
		return Message{}, err
	}
	m.LaterID, m.DeferredWake, m.LookBy, m.LookByTold = r.ID, r.DeferredWake, r.LookBy, r.LookByTold
	return m, nil
}

// NewCarry is what queued says to its receiver, as the block in front of another message.
func NewCarry(queued []Message, loc *time.Location, language string) Carry {
	carry := Carry{At: time.Now().UTC(), Items: slices.Clone(queued), ItemIDs: keptwatch.CollectLaterIDs(queued, laterID)}
	if items := LaterItems(carry.Items, loc); len(items) > 0 {
		carry.Text = prompts.RenderRelayLater(prompts.RelayLater{Language: language, Items: items})
	}
	return carry
}

// LaterItems are the entries of that block.
func LaterItems(queued []Message, loc *time.Location) []prompts.RelayLaterItem {
	items := make([]prompts.RelayLaterItem, 0, len(queued))
	for _, m := range queued {
		items = append(items, prompts.RelayLaterItem{
			FromID: m.From, FromTitle: m.FromTitle, At: m.At.In(loc).Format("01-02 15:04"),
			Text: m.Text, External: external(m),
		})
	}
	return items
}

func (b *Ledger) deleteLater(ls keptwatch.LaterStore, ids []int64, keys []string, saveNotes bool) {
	keptwatch.PersistDelete(b.runCtx(), ls, ids, keys, b.observe, b.logf)
	if saveNotes {
		b.saveSoon()
	}
}

func (b *Ledger) freeze(ls keptwatch.LaterStore, key string, carry Carry) error {
	err := keptwatch.PersistSend(b.runCtx(), ls, &b.st.LaterSends, key, carry, carry.At, ownerCarried, KeptFor, b.save, b.observe)
	if err != nil {
		b.loaded = false
	}
	return err
}

// KeepQuiet keeps msg for conversation to until something else goes in there, and returns how many wait there now and
// until when. duplicate: it was kept or taken before. lang is that of a notice that folds several into one.
func (b *Ledger) KeepQuiet(to string, msg Message, now time.Time, lang i18n.Lang) (count int, expires time.Time, duplicate bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return 0, time.Time{}, false, ErrLaterUnavailable
	}
	now = now.UTC()
	ls := b.laterStore()
	var expiredIDs []int64
	noted := false
	if ls != nil {
		expiredIDs, noted = b.pruneTarget(to, now)
	} else {
		b.pruneAll(now)
	}
	b.carries.PruneConsumed(now)
	if b.st.Later == nil {
		b.st.Later = map[string][]Message{}
	}
	q := b.st.Later[to]
	folds := msg.Tool == RefusalNoticeTool && keptwatch.IsSupervisionUnconfirmedOnceID(msg.OnceID)
	if !external(msg) && !folds && msg.OnceID != "" && slices.ContainsFunc(q, func(old Message) bool {
		return old.Tool == msg.Tool && old.OnceID == msg.OnceID && (msg.Tool == PrFollowupTool || old.Text == msg.Text && old.Signals == msg.Signals)
	}) {
		b.deleteLater(ls, expiredIDs, nil, noted)
		return len(q), now.Add(KeptFor), true, nil
	}
	if (external(msg) || msg.Tool == scheduledrun.CardRoutineDone || msg.Tool == FailedRunTool) && msg.OnceID != "" {
		if scheduledrun.IsConclusionTool(msg.Tool) && scheduledrun.IsConsumedConclusion(b.st.ConsumedConclusions, msg.OnceID, now.Add(-KeptFor)) {
			b.deleteLater(ls, expiredIDs, nil, noted)
			return len(q), now.Add(KeptFor), true, nil
		}
		if exp, dup := keptwatch.FindExternalDup(q, to, msg.OnceID, now, KeptFor,
			func(old Message) bool { return old.Tool == msg.Tool }, laterOnceID, laterQueuedAt, &b.carries); dup {
			b.deleteLater(ls, expiredIDs, nil, noted)
			return len(q), exp, true, nil
		}
	}
	var foldEvictIDs []int64
	if folds {
		q, foldEvictIDs, msg.FoldCount = keptwatch.FoldQueueByOnceID(q, msg.Tool, msg.OnceID, msg.From,
			laterTool, laterOnceID, func(m Message) string { return m.From }, func(m Message) int { return m.FoldCount }, laterID)
		if msg.FoldCount > 1 {
			msg.FromTitle, msg.Text = keptwatch.SupervisionUnconfirmedNoticeText(lang, msg.FoldCount)
		}
	}
	msg.QueuedAt = now
	if msg.WatchedKeptSend() && msg.LookBy.IsZero() {
		msg.LookBy = keptwatch.LookByFor(msg.QueuedAt, msg.WakeAt)
	}
	next, evictIDs, full := keptwatch.ApplyQuota(q, msg, keptMax, keptExternalMax, external, laterID, func(dropped Message) {
		if dropped.WatchedKeptSend() && dropped.From != to {
			noted = true
		}
		b.noteKept(keptwatch.Overflow, to, dropped, "")
	})
	if full {
		b.deleteLater(ls, expiredIDs, nil, noted)
		return len(next), time.Time{}, false, ErrLaterQueueFull
	}
	if ls != nil {
		row, err := encodeLaterRow(to, msg)
		if err != nil {
			b.loaded = false
			return 0, time.Time{}, false, ErrLaterUnavailable
		}
		id, err := keptwatch.PersistAppend(b.runCtx(), ls, row, append(append(expiredIDs, foldEvictIDs...), evictIDs...), b.observe)
		if err != nil {
			b.loaded = false
			return 0, time.Time{}, false, ErrLaterUnavailable
		}
		next[len(next)-1].LaterID = id
		b.st.Later[to] = next
		if noted {
			b.saveSoon()
		}
		return len(next), msg.QueuedAt.Add(KeptFor), false, nil
	}
	b.st.Later[to] = next
	if err := b.save(); err != nil {
		b.loaded = false
		return 0, time.Time{}, false, ErrLaterUnavailable
	}
	return len(next), msg.QueuedAt.Add(KeptFor), false, nil
}

// ExternalDuplicate reports whether an external quiet note with onceID for to is kept, or was taken within
// keptwatch.ConsumedKeep. loaded false: that could not be read.
func (b *Ledger) ExternalDuplicate(to, onceID string, now time.Time) (count int, expires time.Time, duplicate, loaded bool) {
	if onceID == "" {
		return 0, time.Time{}, false, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return 0, time.Time{}, false, false
	}
	now = now.UTC()
	b.dropExpired(to, now)
	q := b.st.Later[to]
	expires, duplicate = keptwatch.FindExternalDup(q, to, onceID, now, KeptFor, external, laterOnceID, laterQueuedAt, &b.carries)
	return len(q), expires, duplicate, true
}

// FreezeForSend is what is kept for to, in front of the message sent under once: the same on every try of it, since what it
// carries is saved before the first one. done (taken: it went in) drops exactly those. No once: nothing is saved.
func (b *Ledger) FreezeForSend(ctx context.Context, to, once string, loc *time.Location, language string) (carry Carry, done func(taken bool), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return Carry{}, func(bool) {}, errKeptUnread
	}
	now, ls, key := time.Now().UTC(), b.laterStore(), keptwatch.CarryKey(to, once)
	var expiredIDs []int64
	noted := false
	if ls != nil {
		expiredIDs, noted = b.pruneTarget(to, now)
		if once != "" && keptwatch.PruneSendKey(b.st.LaterSends, key, now, carriedAt, ownerCarried, KeptFor) {
			b.deleteLater(ls, nil, []string{key}, false)
		}
	} else {
		b.pruneAll(now)
	}
	carry, reserved := b.st.LaterSends[key]
	if once == "" || !reserved {
		carry = NewCarry(b.st.Later[to], loc, language)
		if once != "" {
			if err := b.freeze(ls, key, carry); err != nil {
				return Carry{}, func(bool) {}, err // never send a payload whose carry reservation was not saved
			}
		}
	}
	if ls != nil && len(expiredIDs) > 0 {
		b.deleteLater(ls, expiredIDs, nil, noted)
	}
	markKey := ""
	if once != "" {
		markKey = key
	}
	items := slices.Clone(carry.Items) // what is settled is what was frozen, whatever the caller makes of its copy
	return carry.clone(), func(taken bool) {
		if taken {
			b.settleKept(context.WithoutCancel(ctx), to, "", markKey, items)
		}
	}, nil
}

// FreezeForOwner is FreezeForSend for the owner's message clientMsgID (#12867), which goes in whatever is kept: when that
// cannot be read it carries nothing. fresh false: only what an earlier try of it carried.
func (b *Ledger) FreezeForOwner(ctx context.Context, to, clientMsgID string, fresh bool, loc *time.Location, language string) (carry Carry, done func(taken bool), err error) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if once == "" {
		return Carry{}, func(bool) {}, nil
	}
	key := keptwatch.CarryKey(to, once)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		b.carries.MarkOwnerDegraded(to, clientMsgID, time.Now())
		b.logf("owner send %s: quiet-message state unavailable; sending without quiet relays", short(to))
		return Carry{}, func(bool) {}, nil
	}
	b.carries.ClearOwnerDegraded(to, clientMsgID)
	now, ls := time.Now().UTC(), b.laterStore()
	var expiredIDs []int64
	var expiredKeys []string
	noted := false
	if ls != nil {
		expiredIDs, noted = b.pruneTarget(to, now)
		if keptwatch.PruneSendKey(b.st.LaterSends, key, now, carriedAt, ownerCarried, KeptFor) {
			expiredKeys = []string{key}
		}
	} else {
		b.pruneAll(now)
	}
	carry, reserved := b.st.LaterSends[key]
	if !reserved {
		if !fresh || len(b.st.Later[to]) == 0 {
			if ls != nil && (len(expiredIDs) > 0 || len(expiredKeys) > 0) {
				b.deleteLater(ls, expiredIDs, expiredKeys, noted)
			}
			return Carry{}, func(bool) {}, nil
		}
		carry = NewCarry(b.st.Later[to], loc, language)
		if err := b.freeze(ls, key, carry); err != nil {
			return Carry{}, func(bool) {}, err // never carry quiet messages whose reservation was not saved
		}
	}
	if ls != nil && len(expiredIDs) > 0 {
		b.deleteLater(ls, expiredIDs, nil, noted)
	}
	if carry.Text != "" {
		b.carries.MarkOwnerInFlight(to, clientMsgID, now)
	}
	items := slices.Clone(carry.Items) // as in FreezeForSend
	return carry.clone(), func(taken bool) {
		b.mu.Lock()
		b.carries.ClearOwnerInFlight(to, clientMsgID)
		b.mu.Unlock()
		if taken {
			b.settleKept(context.WithoutCancel(ctx), to, key, "", items)
		}
	}, nil
}

// settle removes items from what is kept for to and, with dropKey, that settled reservation, in one save; b.mu is held and
// the state is loaded. It returns whether less is kept, and whose wakes are to go.
func (b *Ledger) settle(to, dropKey string, items []Message) (changed bool, wakeSenders []string) {
	rest, taken, deleteIDs, wakeSenders, changed := keptwatch.SettleQueue(b.st.Later[to], items, sameKept, laterID, WakeSender)
	keyDeleted := dropKey != ""
	if keyDeleted {
		_, keyDeleted = b.st.LaterSends[dropKey]
	}
	if !changed && !keyDeleted {
		return false, nil
	}
	if err := keptwatch.PersistSettle(b.runCtx(), b.laterStore(), to, deleteIDs, dropKey, keyDeleted, b.observe); err != nil {
		b.loaded = false
		return changed, nil
	}
	if changed {
		if len(rest) == 0 {
			delete(b.st.Later, to)
		} else {
			b.st.Later[to] = rest
		}
		b.consume(to, taken, time.Now().UTC())
	}
	if keyDeleted {
		delete(b.st.LaterSends, dropKey)
	}
	if b.laterStore() == nil && b.save() != nil {
		b.loaded = false
		return changed, nil
	}
	for _, m := range taken {
		if m.WatchedKeptSend() {
			b.hosts.Kept.Handoff(to, handoffstats.TakenEvent, m.At)
		}
	}
	return changed, wakeSenders
}

// settleEvidence is settle once the ids of the finished runs among items are saved as told; those in failed, which their
// schedule could not note, stay kept when that fails.
func (b *Ledger) settleEvidence(to, dropKey string, items []Message, failed []string) (changed bool, wakeSenders []string, all bool) {
	excluded := false
	if ids := scheduledrun.CollectConclusionOnceIDs(items, laterTool, laterOnceID); len(ids) > 0 {
		now := time.Now().UTC()
		before := b.st.ConsumedConclusions
		b.st.ConsumedConclusions = scheduledrun.RecordConsumedConclusions(before, ids, now, now.Add(-KeptFor))
		if err := b.save(); err != nil {
			b.st.ConsumedConclusions = before
			if keep, dropped := scheduledrun.ExcludeFailedConclusions(items, failed, laterTool, laterOnceID); dropped {
				dropKey, items, excluded = "", keep, true
			}
		}
	}
	changed, wakeSenders = b.settle(to, dropKey, items)
	return changed, wakeSenders, !excluded && b.loaded
}

// settleKept drops items, which conversation to has, and the reservation dropKey from what is kept for it, and reports
// whether less is kept. markKey is the reservation that is settled for good.
func (b *Ledger) settleKept(ctx context.Context, to, dropKey, markKey string, items []Message) bool {
	if len(items) == 0 && dropKey == "" {
		return false
	}
	failed := b.hosts.Kept.MarkConclusions(ctx, slices.Clone(items))
	b.mu.Lock()
	if !b.load(ctx) {
		b.mu.Unlock()
		return false
	}
	changed, senders, ok := b.settleEvidence(to, dropKey, items, failed)
	if ok && markKey != "" {
		b.carries.MarkCarrySettled(markKey, time.Now())
	}
	b.mu.Unlock()
	b.tellSettled(ctx, to, senders, changed)
	return changed
}

func (b *Ledger) tellSettled(ctx context.Context, to string, senders []string, changed bool) {
	if len(senders) > 0 {
		b.hosts.Kept.CancelWakes(context.WithoutCancel(ctx), to, senders)
	}
	if changed {
		b.hosts.Kept.KeptChanged(context.WithoutCancel(ctx))
	}
}

// ForgetOwner drops what the owner's message clientMsgID to sid was to carry; the messages stay kept.
func (b *Ledger) ForgetOwner(ctx context.Context, sid, clientMsgID string) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return
	}
	b.mu.Lock()
	b.carries.ClearOwnerInFlight(sid, clientMsgID)
	b.mu.Unlock()
	b.settleKept(ctx, sid, keptwatch.CarryKey(sid, once), "", nil)
}

// CarriesForOwner reports whether that message has quiet messages reserved.
func (b *Ledger) CarriesForOwner(ctx context.Context, sid, clientMsgID string) bool {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return false
	}
	key := keptwatch.CarryKey(sid, once)
	b.mu.Lock()
	defer b.mu.Unlock()
	_, has := b.st.LaterSends[key]
	if !b.loaded && b.load(ctx) {
		_, has = b.st.LaterSends[key]
	}
	return has
}

// OwnerOutcome settles what the owner's message clientMsgID to sid carried, once it is known whether it was delivered. One
// sent while the kept messages could not be read carried none.
func (b *Ledger) OwnerOutcome(ctx context.Context, sid, clientMsgID string, delivered bool) {
	if sid == "" || clientMsgID == "" {
		return
	}
	b.mu.Lock()
	b.carries.ClearOwnerInFlight(sid, clientMsgID)
	if !delivered {
		b.carries.PruneOwnerDegraded(time.Now())
		b.mu.Unlock()
		return
	}
	degraded := b.carries.TakeOwnerDegraded(sid, clientMsgID, time.Now())
	b.mu.Unlock()
	b.finishCarry(ctx, sid, keptwatch.CarryKey(sid, keptwatch.OwnerOnce(clientMsgID)), !degraded)
}

// FinishSend settles what msg, which went into to, carried. items false: only its reservation, as it took nothing along.
func (b *Ledger) FinishSend(ctx context.Context, to string, msg Message, items bool) {
	b.finishCarry(ctx, to, keptwatch.CarryKey(to, MessageID(to, msg)), items)
}

func (b *Ledger) finishCarry(ctx context.Context, to, key string, settleItems bool) {
	if to == "" || key == "" {
		return
	}
	bg := context.WithoutCancel(ctx)
	b.mu.Lock()
	if !b.load(bg) {
		b.mu.Unlock()
		return
	}
	carry, ok := b.st.LaterSends[key]
	settled := b.carries.TakeCarrySettled(key, time.Now())
	if !ok {
		b.mu.Unlock()
		return
	}
	var pending []Message
	if settleItems && !settled {
		pending = keptwatch.PendingCarry(b.st.Later[to], carry.Items, sameKept)
	}
	var changed bool
	var senders []string
	if len(scheduledrun.CollectConclusionOnceIDs(pending, laterTool, laterOnceID)) > 0 {
		b.mu.Unlock()
		failed := b.hosts.Kept.MarkConclusions(bg, slices.Clone(pending))
		b.mu.Lock()
		if b.load(bg) {
			if carry, ok = b.st.LaterSends[key]; ok {
				pending = keptwatch.PendingCarry(b.st.Later[to], carry.Items, sameKept)
				changed, senders, _ = b.settleEvidence(to, key, pending, failed)
			}
		}
	} else {
		changed, senders = b.settle(to, key, pending)
	}
	b.mu.Unlock()
	b.tellSettled(bg, to, senders, changed)
}

func (b *Ledger) pruneTarget(to string, now time.Time) (ids []int64, noted bool) {
	ids, noted = keptwatch.PruneConv(b.st.Later, to, now, KeptFor, laterQueuedAt, laterID, func(m Message) bool {
		b.noteKept(keptwatch.Expired, to, m, "")
		return m.WatchedKeptSend() && m.From != to
	})
	return append(ids, scheduledrun.PruneConsumedConclusions(b.st.Later, to, b.st.ConsumedConclusions, now.Add(-KeptFor), laterTool, laterOnceID, laterID)...), noted
}

func (b *Ledger) pruneAll(now time.Time) (ids []int64, keys []string, noted bool) {
	ids, keys, noted = keptwatch.PruneAll(b.st.Later, b.st.LaterSends, now, KeptFor, ownerCarried, KeptFor,
		laterQueuedAt, laterID, carriedAt, func(conv string, m Message) bool {
			b.noteKept(keptwatch.Expired, conv, m, "")
			return m.WatchedKeptSend() && m.From != conv
		})
	return append(ids, scheduledrun.PruneConsumedConclusions(b.st.Later, "", b.st.ConsumedConclusions, now.Add(-KeptFor), laterTool, laterOnceID, laterID)...), keys, noted
}

// dropExpired takes away what is kept for conversation to past its time.
func (b *Ledger) dropExpired(to string, now time.Time) {
	ls := b.laterStore()
	if ls == nil {
		b.pruneAll(now)
	} else if expired, noted := b.pruneTarget(to, now); len(expired) > 0 {
		b.deleteLater(ls, expired, nil, noted)
	}
}

// consume remembers the outside notes and run conclusions among taken: sent again, they are not kept again.
func (b *Ledger) consume(to string, taken []Message, now time.Time) {
	for _, m := range taken {
		if external(m) || m.Tool == scheduledrun.CardRoutineDone || m.Tool == FailedRunTool {
			b.carries.MarkConsumed(to, m.OnceID, now)
		}
	}
}

func sameKept(a, b Message) bool {
	if a.LaterID > 0 && b.LaterID > 0 {
		return a.LaterID == b.LaterID
	}
	a.LookByTold = b.LookByTold
	if keptwatch.SameLookBy(a.LookBy, b.LookBy) {
		a.LookBy = b.LookBy
	}
	return SameValue(a, b)
}

func (b *Ledger) noteKept(why, to string, m Message, reason string) {
	if !m.WatchedKeptSend() || m.From == to {
		return
	}
	n := keptwatch.NewNote(why, to, m.From, m.FromTitle, m.At, m.LookBy, reason, m.Text)
	b.st.KeptNotes = keptwatch.Add(b.st.KeptNotes, n)
	if n.Left() {
		b.hosts.Kept.Handoff(to, handoffstats.DroppedEvent, m.At)
	}
}

// SweepKept takes what is due to be told of kept messages: notes are the ones that left without being read, unread those
// that wait past their time. ok false: they could not be saved as told, and come again.
func (b *Ledger) SweepKept(ctx context.Context, now time.Time) (notes, unread []keptwatch.Note, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil, nil, false
	}
	ls := b.laterStore()
	expiredIDs, expiredKeys, _ := b.pruneAll(now)
	notes = b.st.KeptNotes
	var updated []db.RelayLaterRow
	for to, q := range b.st.Later {
		for i := range q {
			if m := &q[i]; keptwatch.ShouldNotifyUnread(m.Tool, m.From, m.NoWake, m.LookBy, m.LookByTold, now) {
				m.LookByTold = true
				unread = append(unread, keptwatch.NewNote(keptwatch.Unread, to, m.From, m.FromTitle, m.At, m.LookBy, "", m.Text))
				if ls != nil && m.LaterID > 0 {
					if row, err := encodeLaterRow(to, *m); err == nil {
						updated = append(updated, row)
					}
				}
			}
		}
	}
	b.st.KeptNotes = nil
	if ls != nil {
		if !keptwatch.PersistSweep(b.runCtx(), ls, expiredIDs, expiredKeys, updated, b.observe) {
			b.loaded = false
		}
		if b.loaded && len(notes) > 0 && b.save() != nil {
			b.loaded = false
		}
	} else if len(notes)+len(unread) > 0 && b.save() != nil {
		b.loaded = false
	}
	return notes, unread, b.loaded
}

// quietRelease is the kept messages of a conversation as "deliver now" sends them, with the run conclusions among them
// (Releasing).
type quietRelease struct {
	receiver
	loc      *time.Location
	language string
	consumed map[string]time.Time
}

func (r *quietRelease) Message(quiet []Message) Message {
	return Message{Tool: keptwatch.Tool, FromTitle: "Persona", Text: NewCarry(quiet, r.loc, r.language).Text, At: r.now, QueuedAt: r.now, Owner: true, Depth: r.b.st.Queue.Waiting(r.to) + 1}
}

func (r *quietRelease) Record(quiet []Message) {
	r.consumed = r.b.st.ConsumedConclusions
	r.b.st.ConsumedConclusions = scheduledrun.ConsumeConclusions(r.consumed, quiet, laterTool, laterOnceID, r.now, r.now.Add(-KeptFor))
}

func (r *quietRelease) Withdraw()                { r.b.st.ConsumedConclusions = r.consumed }
func (r *quietRelease) Released(quiet []Message) { r.b.consume(r.to, quiet, r.now) }
