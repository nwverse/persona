// Package feed is a conversation feed as the manager hands it out a page at a time, and what an extension's token is
// shown of it (docs/assistant/agent-work.md "Feed windows"; #10941, #12216): the page a read covers (its window, the
// cursor that continues it, the clear floor it stops at), the cards from before the window that still ask something of
// the owner, and, for an extension's token, the assistant's conversations it is shown, whether it may read a feed at
// all, and which of the feed's items, the plans they name, their digests' rows and the task cards worked out from them
// it is shown, failing closed; and the cards' history (GET /api/v1/interactions/history) with what an extension's
// token is shown of the cards. It moved out of the root package as one component (docs/server/architecture.md "The
// assistant root package"): it reaches the rest of the assistant only through its Host and direct subpackage
// collaborators, and the root reaches it only through its exported names.
//
//persona:layer application
package feed

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExtensionVisibility is the read-only extension visibility boundary used by feed filtering and card history:
// space-level policy, category-level conversation visibility, and batch to-do visibility.
type ExtensionVisibility interface {
	ExtensionHides(ctx context.Context, space string) bool
	ExtensionHidesConversation(ctx context.Context, c proto.Session) bool
	TodosHidden(ctx context.Context, ids []string) map[string]bool
}

// Host is what the feed asks of the assistant root beyond platform.Base and direct collaborators
// (docs/server/architecture.md "The assistant root package"). kernel/assembly/feed.go implements it.
type Host interface {
	platform.Base

	ConversationMachine(ctx context.Context, sid string, machine string) string
	ConversationSpace(ctx context.Context, id string, notedOnly bool) (string, bool)
	EnsureTodosLoaded(ctx context.Context) error
	InteractionStore(machine string) (InteractionStore, string)
	LaterTodos(ctx context.Context) (map[string]string, bool)
	MachineAllowed(ctx context.Context, machine string, id string) bool
	PendingInteractions() []proto.Interaction
	PresentItem(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem
	SessionTodos(want map[[2]string]bool) map[[2]string][]string
	Todo(id string) (kept, open bool)
}

// InteractionStore is a store of the cards and how each ended (db.DB): the newest of a computer's, or of one of its
// conversations', up to limit. One that also pages them back by time (interactionPager) answers the history's since,
// before and kind.
type InteractionStore interface {
	Interactions(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error)
}

// Component is the feed's pages, the cards' history and their scope for an extension's token. It holds no state of
// its own: everything it reads is its Host's or its wired collaborators'.
type Component struct {
	host  Host
	deps  collaborators
	hooks testHooks
}

// New is the feed on h with its wired collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
