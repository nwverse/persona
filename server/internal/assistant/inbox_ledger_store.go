package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// store is the database's inbox; nil without one.
func (b *inboxLedger) store() inboxStore {
	st, _ := b.core.Store().(inboxStore)
	return st
}

// ready loads what the store keeps (the items and the rules) the first time anything needs it. A load that failed (the
// database did not answer) is errInboxUnread and is tried again the next time: until one goes through nothing is taken
// or written, so what is stored is not overwritten with what memory has. While a purge is unfinished it refuses, each time.
func (b *inboxLedger) ready(ctx context.Context) error {
	if !inboxreconcile.ReadAllowed(ctx, b.core.Store()) {
		return errInboxUnread
	}
	return b.readyForPurge(ctx)
}

// readyForPurge is ready for the deletion itself, which goes on while its purge keeps readers out.
func (b *inboxLedger) readyForPurge(ctx context.Context) error {
	if !inboxreconcile.EnsureLoaded(&b.loaded, &b.loadMu, func() bool {
		if !b.load(ctx) {
			return false
		}
		b.flows.ItemsLoaded(ctx)
		return true
	}, b.tellNeedsYou) { // the hub was told none while it was unread
		return errInboxUnread
	}
	return nil
}

// isLoaded says whether what the store keeps was read.
func (b *inboxLedger) isLoaded() bool { return b.loaded.Load() }

// load reads the rules, what the flows keep beside the items, and the items still remembered; false when the database
// could not be read.
func (b *inboxLedger) load(ctx context.Context) bool {
	if !b.loadMutes(ctx) || !b.loadPolicies(ctx) || !b.flows.LoadBeside(ctx) {
		return false
	}
	st := b.store()
	if st == nil {
		b.flows.Handoffs(ctx)
		return true
	}
	now := b.core.Now()
	b.purgeHistory(ctx, now)
	// Each row is decoded straight from the driver's buffer (json.Unmarshal copies every string and json.RawMessage it
	// keeps), so the rows' bytes are never all held besides the items; nothing is taken in until the read has ended.
	var loaded []*InboxItem
	err := st.InboxItems(ctx, now.Add(-inboxForget), func(raw []byte) error {
		var it InboxItem
		if json.Unmarshal(raw, &it) == nil && it.ID != "" {
			loaded = append(loaded, &it)
		}
		return nil
	})
	if err != nil {
		b.core.Logf("inbox: load: %v", err)
		return false
	}
	b.flows.Configure(ctx)
	b.flows.Handoffs(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range loaded {
		if _, have := b.items[it.ID]; have {
			continue // newer in memory than in the database
		}
		b.stored(it)
		b.publishItem(it.ID, it)
	}
	for _, it := range loaded {
		if b.items[it.ID] == it {
			b.seedCardFiling(it)
		}
	}
	return true
}

// stored brings an item read from the database up to what the inbox holds now, under b.mu: what the flows make of the
// settings, and what rows from before arrivals and chains lack.
func (b *inboxLedger) stored(it *InboxItem) {
	b.flows.Adopt(it)
	b.normalizeHandoff(it)
	// Normalize historical reservations in memory only. No startup writes, stops or work.
	if a := it.Agent; !it.Open() && a != nil && (a.State == AgentRunning || a.State == AgentQueued || it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent)) {
		it.RetireTurn(false)
	}
	for _, a := range it.SuggestionAttempts {
		if a != nil && a.Status == suggestionSending {
			// No process-local sender survived loading this row. The original identity stays reserved, but its
			// delivery must be checked in the source rather than retried under a new caller UUID.
			a.Status, a.Retryable = suggestionUnknown, false
			a.SenderEnded()
		}
	}
	if it.ArrivedOf == "" { // stored before arrivals were stamped
		it.ArrivedOf, it.ArrivedAt = it.Last, it.UpdatedAt
		it.Timing().Unobserved(it.Last)
	}
	if len(it.Chain) == 0 { // stored before chains: received and sorted, from its fields
		it.Chain = record.SynthesizedChain(b.userLang(), it)
		it.ChainSeq = len(it.Chain)
	}
	// Loading a previously linked item is not a new message. Resume the process-local signal cursor at the
	// stored snapshot; what is collected after loading still changes Last and gives its signal.
	if a := it.Agent; a != nil && a.TodoID != "" {
		_, count := it.ReceivedSince(0, false)
		a.SignalUpTo(count, it.Last)
	}
}

// purgeHistory deletes the items done more than inboxKeepHistory ago: at load, then from the rounds at most every
// inboxPurgeEvery. One that fails is only logged; the next one deletes them.
func (b *inboxLedger) purgeHistory(ctx context.Context, now time.Time) {
	st := b.store()
	if st == nil {
		return
	}
	b.mu.Lock()
	due := now.Sub(b.purgedAt) >= inboxPurgeEvery
	if due {
		b.purgedAt = now
	}
	b.mu.Unlock()
	if !due {
		return
	}
	if _, err := st.PurgeInboxItems(ctx, now.Add(-inboxKeepHistory)); err != nil {
		b.core.Logf("inbox: purge the done items past %s: %v", inboxKeepHistory, err)
	}
}

// restoreDone takes the done items of ids that only the database holds (the history past inboxForget) back into memory,
// so a reopen finds them; the ids memory has stay as they are. Only when some are missing does it read their rows,
// holding b.saving as forgetSource does, so a source's data deleted meanwhile does not come back (a reopen of items
// memory has does not wait for the saves under way). The next round forgets one that stays done.
func (b *inboxLedger) restoreDone(ctx context.Context, ids []string) {
	st := b.store()
	if st == nil {
		return
	}
	missing := func() []string {
		b.mu.Lock()
		defer b.mu.Unlock()
		out, seen := []string(nil), make(map[string]bool, len(ids)) // an Undo can name thousands (#31188)
		for _, id := range ids {
			if !b.has(id) && !seen[id] {
				seen[id], out = true, append(out, id)
			}
		}
		return out
	}
	if len(missing()) == 0 {
		return
	}
	b.saving.Lock()
	defer b.saving.Unlock()
	gone := missing()
	if len(gone) == 0 {
		return
	}
	rows, err := st.DoneInboxItemsByID(ctx, gone)
	if err != nil {
		b.core.Logf("inbox: read %d done items to bring back: %v", len(gone), err)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var restored []*InboxItem
	for _, raw := range rows {
		var it InboxItem
		if json.Unmarshal(raw, &it) != nil || it.ID == "" || it.DoneAt == nil || b.has(it.ID) {
			continue
		}
		b.stored(&it)
		b.publishItem(it.ID, &it)
		restored = append(restored, &it)
	}
	for _, it := range restored {
		b.observeCardFiling(it)
	}
}

// forgetSource deletes a source's items for good, those kept only as history included, and says how many went.
func (b *inboxLedger) forgetSource(ctx context.Context, source string) (int, error) {
	b.saving.Lock()
	defer b.saving.Unlock()
	b.mu.Lock()
	var ids []string
	for id, it := range b.items {
		if it.Source == source {
			ids = append(ids, id)
		}
	}
	b.mu.Unlock()
	// Persist the deletion first: if it fails the items stay in memory, so a retry collects the same ids and
	// finishes the job (the connector delete contract relies on a retry cleaning up what is left).
	gone, err := inboxreconcile.DeleteSource(ctx, b.store(), source, ids)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		b.drop(id)
	}
	return gone, nil
}

// save persists changed items and announces them. It returns the ids whose rows could not be written (the in-memory
// state of those is the caller's to roll back: with saveUndo).
func (b *inboxLedger) save(ctx context.Context, changed []*InboxItem) map[string]bool {
	return b.saveUndo(ctx, changed, nil)
}

// saveUndo is save with the rollback of what could not be written: undo runs with the failed ids, b.mu held, before
// the next save may start. Undone after b.saving, a save queued behind the failed one (the store back by then) would
// write the change first and the undo would leave memory behind the row until a restart (#4924).
func (b *inboxLedger) saveUndo(ctx context.Context, changed []*InboxItem, undo func(failed map[string]bool)) map[string]bool {
	return b.savePrepared(ctx, changed, nil, undo)
}

// savePrepared can stage a detached row and publish its committed effects under mu before saving is released.
// prepare runs under mu; finish runs there after the store answers, including when every row succeeded.
func (b *inboxLedger) savePrepared(ctx context.Context, changed []*InboxItem, prepare func(*InboxItem) *InboxItem, finish func(map[string]bool)) map[string]bool {
	return b.write(ctx, changed, inboxSave{prepare: prepare, finish: finish})
}

// savePost stores a conversation's own item: only while the conversation is there, and also before the book holds the
// item. prepare and finish are savePrepared's.
func (b *inboxLedger) savePost(ctx context.Context, machine, session string, it *InboxItem, prepare func(*InboxItem) *InboxItem, finish func(map[string]bool)) map[string]bool {
	return b.write(ctx, []*InboxItem{it}, inboxSave{prepare: prepare, finish: finish, from: [2]string{machine, session}, post: true})
}

// saveMerged stores the rows of a merge in one transaction or none; before is what they were. The caller holds the
// saves (holdSaves), taken before it changed any of them, and saveMerged lets them go.
func (b *inboxLedger) saveMerged(ctx context.Context, changed []*InboxItem, before map[string]InboxItem, undo func(map[string]bool)) map[string]bool {
	return b.write(ctx, changed, inboxSave{finish: undo, merge: before})
}

// saveRound stores what a round changed (ws its settled writes) and undoes what failed. silent items are stored and not
// announced; a replay wakes nothing beyond what it was asked for.
func (b *inboxLedger) saveRound(ctx context.Context, changed, silent []*InboxItem, ws []*inboxWrite, replay bool) map[string]bool {
	return b.write(ctx, changed, inboxSave{silent: silent, finish: b.undoWrites(ws, "what the round changed"), replay: replay})
}

// saveWrites persists the items of settled writes and restores, inside the saving window (saveUndo), each one whose row
// failed while it still holds what its change left; what names the change in the log. It returns the failed ids.
func (b *inboxLedger) saveWrites(ctx context.Context, ws []*inboxWrite, what string) map[string]bool {
	if len(ws) == 0 {
		return nil
	}
	if len(ws) == 1 && ws[0].review != nil {
		return b.saveTimed(ctx, ws[0], what, nil)
	}
	return b.saveUndo(ctx, itemsOf(ws), b.undoWrites(ws, what))
}

// saveTimed is saveWrites of one write that says in receipt when its row was written.
func (b *inboxLedger) saveTimed(ctx context.Context, w *inboxWrite, what string, receipt *inboxreconcile.WriteReceipt) map[string]bool {
	ws := []*inboxWrite{w}
	return b.write(ctx, itemsOf(ws), inboxSave{finish: b.undoWrites(ws, what), receipt: receipt, guard: w})
}

// holdSaves lets the caller change items and store them (saveMerged) with no other save in between.
func (b *inboxLedger) holdSaves() { b.saving.Lock() }

// releaseSaves ends holdSaves for a caller that has nothing to store.
func (b *inboxLedger) releaseSaves() { b.saving.Unlock() }

// inboxSave is what a save does besides storing the changed items.
type inboxSave struct {
	silent  []*InboxItem // stored too, and not announced
	prepare func(*InboxItem) *InboxItem
	finish  func(map[string]bool)
	merge   map[string]InboxItem // all rows or none; these are what they were
	replay  bool
	receipt *inboxreconcile.WriteReceipt
	guard   *inboxWrite // a write that carries a review: its row is replaced only while it is the one the change saw
	from    [2]string   // a post's conversation
	post    bool
}

// write is every save. Every change of an item reaches the database here, so this is also where the list forgets the
// changed items' kept bytes: first, before waiting for another save, so a list asked for meanwhile has what memory
// holds; as the rows are taken; and after finish, which may undo a change.
func (b *inboxLedger) write(ctx context.Context, changed []*InboxItem, how inboxSave) map[string]bool {
	visible := len(changed)
	changed = append(changed, how.silent...)
	if len(changed) == 0 {
		return nil
	}
	b.mu.Lock()
	b.forgetListed(changed)
	b.mu.Unlock()
	if !b.loaded.Load() { // not read yet: what is stored stays as it is (ready)
		if how.merge != nil {
			b.saving.Unlock()
		}
		b.core.Logf("inbox: %d changed items not saved: what is stored was not read", len(changed))
		return nil
	}
	var told []assistantwire.InboxChangedItem
	if how.merge == nil {
		b.saving.Lock()
	} // a merge takes the save lock before changing any member
	var rollback []db.InboxRow
	decisions := map[*InboxItem]<-chan struct{}{}
	b.mu.Lock()
	b.forgetListed(changed)
	rows := make([]db.InboxRow, 0, len(changed))
	savedIDs := make([]string, 0, len(changed))
	savedRows := make(map[string]*InboxItem, len(changed))
	events := map[string][]assistantwire.ExternalInboxEvent{}
	var reservations inboxreconcile.ReviewReceipts
	now := b.core.Now()
	for i, it := range changed {
		if b.items[it.ID] != it && !how.post {
			continue // generic saves still refuse forgotten/replaced rows; only a post stages a detached candidate
		}
		it.Arrived(now)
		row := it
		if how.prepare != nil {
			row = how.prepare(it)
		} else {
			row, _ = b.filingSnapshot(it, nil)
		}
		if how.post {
			row.Arrived(now) // the staged post, never the previously committed row
		}
		if i < visible && !it.CheckingRoute() && len(it.CapturedMoves()) != 0 {
			events[it.ID] = slices.Clone(it.CapturedMoves())
			if r := row.ExternalReview; r != nil && r.SessionID == "" {
				alt := *row
				alt.InvalidateExternalReview()
				reservations.Reserve(r.EventKey, inboxRowOf(&alt))
			}
		}
		if done := b.closing.Decision(it); done != nil && row.DoneAt == it.DoneAt && row.MergedInto == it.MergedInto {
			decisions[it] = done
		}
		if how.merge != nil {
			prev := how.merge[it.ID]
			rollback = append(rollback, inboxRowOf(&prev))
		}
		stored := inboxRowOf(row)
		how.receipt.Snapshot(row.SuggestSeq, len(changed) == 1 && len(stored.Data) > 0)
		rows = append(rows, stored)
		savedIDs = append(savedIDs, row.ID)
		savedRows[row.ID] = row
		if i < min(visible, 50) { // a first round's hundreds: the plugin reads the inbox if it wants them all
			told = append(told, assistantwire.InboxChangedItem{ID: it.ID, Source: it.Source, Kind: it.Kind, Title: it.Title})
		}
	}
	b.mu.Unlock()
	if len(rows) == 0 {
		b.saving.Unlock()
		return nil
	}
	var failed map[string]bool
	if st := b.store(); st != nil {
		routing, _ := st.(inboxReceiptStore)
		if store, ok := st.(inboxreconcile.ReviewStore); ok && how.guard != nil && how.guard.review != nil {
			w := how.guard
			failed, w.superseded = inboxreconcile.PutReview(ctx, store, rows[0], &w.prev, func(prior *InboxItem) []byte {
				b.mu.Lock()
				defer b.mu.Unlock()
				b.stored(prior)
				return record.StateOf(prior)
			}, b.core.Logf)
		} else {
			failed = inboxreconcile.PutRows(ctx, st, reservations.Writer(routing), how.from, how.post, b.core.Logf, rollback, rows, events, now)
		}
		how.receipt.Confirm(failed[rows[0].ID])
	}
	var plans []inboxautoagent.HardBrakeTarget
	released := false
	b.mu.Lock()
	if how.finish != nil {
		how.finish(failed)
		b.forgetListed(changed)
	}
	if len(decisions) != 0 {
		plans, released = b.closing.Commit(decisions, failed, b.stops, func(it *InboxItem) (string, bool, bool, *time.Time) {
			return it.ID, b.filing[it.ID] != nil, b.items[it.ID] == it && !it.Open(), it.DoneAt
		}, func(id string) bool { return b.items[id] == nil || b.items[id].Open() })
	}
	for _, it := range changed {
		if sent := events[it.ID]; len(sent) > 0 && !failed[it.ID] {
			if reservations.Duplicate(it.ID, it.ExternalReview) {
				it.InvalidateExternalReview()
				b.touched(it.ID)
			}
			it.MovesSaved(sent)
		}
	}
	filed := b.commitCardFilingLocked(savedIDs, savedRows, failed)
	b.mu.Unlock()
	b.saving.Unlock()
	b.after.Filed(ctx, filed)
	if len(plans) > 0 {
		go b.after.Stop(context.WithoutCancel(ctx), plans)
	}
	if released && !how.replay {
		// A queue pass is global. Never propagate a request's guarded writer
		// (possibly a failed successor filing) into unrelated delivery receipts.
		b.after.Resume(context.Background())
	}
	if len(failed) > 0 {
		// What was not stored is not announced: the apps would otherwise drop items the database still holds open.
		told = slices.DeleteFunc(told, func(i assistantwire.InboxChangedItem) bool { return failed[i.ID] })
	}
	if visible > 0 {
		b.after.Changed(ctx, told)
	}
	if len(events) > 0 {
		b.after.Arrived()
	}
	return failed
}

func inboxRowOf(it *InboxItem) db.InboxRow {
	raw, _ := json.Marshal(it)
	return db.InboxRow{ID: it.ID, Data: raw, UpdatedAt: it.UpdatedAt, DoneAt: it.DoneAt}
}
