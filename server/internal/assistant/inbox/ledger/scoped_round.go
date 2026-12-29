package ledger

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SaveScopedRound admits only the items selected by apply. The caller owns
// the round. Admission may need storage and runs without the items lock.
func (b *Book) SaveScopedRound(ctx context.Context, at time.Time, apply func() []*record.InboxItem,
	admit func(context.Context, []*record.InboxItem),
	finish func(*Round, []*record.InboxItem, time.Time) ([]*record.InboxItem, []*record.InboxItem)) ([]*record.InboxItem, bool) {
	b.mu.Lock()
	batch := b.BeginRound(true)
	changed := apply()
	for _, it := range changed {
		batch.Select(it.ID)
	}
	changed = append(changed, b.RoundMuted(b.ApplyMutesLocked(at, batch.Selection()))...)
	b.mu.Unlock()
	admit(ctx, changed)
	b.mu.Lock()
	changed, _ = finish(batch, changed, at)
	b.SettleRound()
	writes := b.RoundSaved(changed)
	b.EndRound()
	b.mu.Unlock()
	failed := b.SaveUndo(ctx, changed, b.UndoWrites(writes, "synthetic Inbox item"))
	return changed, len(failed) == 0
}

// ObserveClean orders new evidence with activity publication.
func (b *Book) ObserveClean(ctx context.Context, url, head, base string, at time.Time) error {
	b.running.Lock()
	defer b.running.Unlock()
	return inboxcontext.ObserveClean(ctx, b.core.Store(), url, head, base, at)
}

// RememberSuppression records the unattempted cursor before retiring its work.
func (b *Book) RememberSuppression(ctx context.Context, work assistantwire.ExternalInboxWork, it *record.InboxItem) error {
	b.running.Lock()
	defer b.running.Unlock()
	return inboxcontext.RememberSuppression(ctx, b.core.Store(), work, it.Kind, it.Connector.URL, string(it.Connector.HeadOID), it.UpdatedAt)
}
