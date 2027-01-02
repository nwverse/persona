package inboxlink

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SyncLink rebinds one manual task link. It returns the items whose row changed without a write, and whether to forward
// now: a manual link can match an older event whose task link did not exist when its collection round ran (#26188).
func (b *Bridge) SyncLink(ctx context.Context, itemID, clearTask, setTask string) ([]assistantwire.InboxChangedItem, bool) {
	w, notify := b.links.Rebind(itemID, clearTask, setTask, time.Now())
	if w != nil {
		b.links.book.SaveWrites(ctx, []*ledger.Write{w}, "its task link update")
		notify = nil
	}
	return notify, setTask != "" && b.host.ForwardEnabled(ctx)
}
