package inboxlink

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SyncLink rebinds one manual task link and returns items whose list projection changed.
func (b *Bridge) SyncLink(ctx context.Context, itemID, clearTask, setTask string) ([]assistantwire.InboxChangedItem, bool) {
	w, notify := b.links.Rebind(itemID, clearTask, setTask, time.Now())
	if w != nil {
		b.links.SaveWrites(ctx, []*ledger.Write{w}, "its task link update")
		return nil, setTask != "" && b.host.ForwardEnabled(ctx)
	}
	return notify, setTask != "" && b.host.ForwardEnabled(ctx)
}
