package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// inboxCore is the store, the clock, the user's language and the log. Store is asked each time: it is nil without a
// database, and one that is no inboxStore keeps the items in memory only.
type inboxCore interface {
	Store() platform.Store
	Now() time.Time
	Lang() i18n.Lang
	Logf(format string, args ...any)
}

// inboxStore is the database's inbox (table inbox_items). It keeps the done items for inboxKeepHistory; the book holds
// the open ones and those done within inboxForget.
type inboxStore = inboxreconcile.InboxStore

// inboxReceiptStore is a store that keeps what arrived for the routes in the same transaction as the items.
type inboxReceiptStore interface {
	SaveExternalInboxItems(context.Context, []db.InboxRow, []assistantwire.ExternalInboxEvent, time.Time) error
}

// inboxFlows are the flows around the book, for what they keep beside its items. Adopt and Forgotten run under the
// items' lock: they read or clear their own records and decide nothing.
type inboxFlows interface {
	// LoadBeside reads what the flows keep in the settings; false when the database could not be read.
	LoadBeside(ctx context.Context) bool
	// Configure takes the settings the stored items are read with. It runs once they were read, before they are taken in.
	Configure(ctx context.Context)
	// Handoffs reads where the user's main conversations are and tells the book (RetitleHandoffs).
	Handoffs(ctx context.Context)
	// ItemsLoaded runs once everything is taken in, before anyone may use the book.
	ItemsLoaded(ctx context.Context)
	Adopt(it *InboxItem)
	Forgotten(id string)
}

// inboxAfter is told what a save committed. It runs without any lock of the book.
type inboxAfter interface {
	// Changed announces changed items: those stored, or none when only something around them changed.
	Changed(ctx context.Context, items []assistantwire.InboxChangedItem)
	Filed(ctx context.Context, update feed.FilingUpdate)
	// Arrived says that what came in for the routes is stored.
	Arrived()
	// Stop interrupts the conversations whose items were filed.
	Stop(ctx context.Context, conversations []inboxautoagent.HardBrakeTarget)
	// Resume says that a filing gave back a conversation's place.
	Resume(ctx context.Context)
	// Deliver sends an item's conversation the notes it is owed.
	Deliver(ctx context.Context, it *InboxItem)
	// Counter is who tells how many items need the user, on the connection there is now.
	Counter() inboxCounter
}

// inboxCounter counts the items that need the user and tells it.
type inboxCounter interface{ Tell() }

// inboxHandoffTitles knows how the conversations an item can be handed to are titled now. The book keeps it under its lock.
type inboxHandoffTitles interface {
	Update(roots [][2]string, logical []db.LogicalConversation, logicalOK bool, lang i18n.Lang, sameMachine func(a, b string) bool) bool
	NormalizeTitle(kind, machine, session string, title *string) bool
}

// errInboxUnread: what the store keeps could not be read. The next caller tries again.
var errInboxUnread = errors.New("the stored inbox could not be read")

// errNoInboxItem: the book holds no item of that id.
var errNoInboxItem = i18n.ErrEnglish("inbox-errors.no_item")
