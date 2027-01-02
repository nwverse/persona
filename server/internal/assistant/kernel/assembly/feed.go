package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// FeedPorts are the conversation, to-do, later-ask and card questions the feed asks of the root. The exported alias
// names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type FeedPorts = feedPorts

type feedPorts struct {
	ConversationMachine func(ctx context.Context, sid string, machine string) string
	ConversationSpace   func(ctx context.Context, id string, notedOnly bool) (string, bool)
	EnsureTodosLoaded   func(ctx context.Context) error
	LaterTodos          func(ctx context.Context) (map[string]string, bool)
	PendingInteractions func() []proto.Interaction
	PresentItem         func(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem
}

// NewFeed constructs the conversation feed component on the root's narrow ports and wired collaborators.
func NewFeed(base platform.Base, p FeedPorts, opts ...feed.Option) *feed.Component {
	requirePorts("NewFeed",
		portCheck{"Base", base != nil},
		portCheck{"ConversationMachine", p.ConversationMachine != nil},
		portCheck{"ConversationSpace", p.ConversationSpace != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"LaterTodos", p.LaterTodos != nil},
		portCheck{"PendingInteractions", p.PendingInteractions != nil},
		portCheck{"PresentItem", p.PresentItem != nil},
	)
	return feed.New(feedHost{Base: base, feedPorts: p}, opts...)
}

type feedHost struct {
	platform.Base
	feedPorts
}

var _ feed.Host = feedHost{}

func (h feedHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.feedPorts.ConversationMachine(ctx, sid, machine)
}

func (h feedHost) ConversationSpace(ctx context.Context, id string, notedOnly bool) (string, bool) {
	return h.feedPorts.ConversationSpace(ctx, id, notedOnly)
}

func (h feedHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.feedPorts.EnsureTodosLoaded(ctx)
}

func (h feedHost) LaterTodos(ctx context.Context) (map[string]string, bool) {
	return h.feedPorts.LaterTodos(ctx)
}

func (h feedHost) PendingInteractions() []proto.Interaction { return h.feedPorts.PendingInteractions() }

func (h feedHost) PresentItem(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem {
	return h.feedPorts.PresentItem(ctx, item)
}
