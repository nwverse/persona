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
	InteractionStore    func(machine string) (feed.InteractionStore, string)
	LaterTodos          func(ctx context.Context) (map[string]string, bool)
	MachineAllowed      func(ctx context.Context, machine string, id string) bool
	PendingInteractions func() []proto.Interaction
	PresentItem         func(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem
	SessionTodos        func(want map[[2]string]bool) map[[2]string][]string
	Todo                func(id string) (kept, open bool)
}

// NewFeed constructs the conversation feed component on the root's narrow ports and wired collaborators.
func NewFeed(base platform.Base, p FeedPorts, opts ...feed.Option) *feed.Component {
	requirePorts("NewFeed",
		portCheck{"Base", base != nil},
		portCheck{"ConversationMachine", p.ConversationMachine != nil},
		portCheck{"ConversationSpace", p.ConversationSpace != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"InteractionStore", p.InteractionStore != nil},
		portCheck{"LaterTodos", p.LaterTodos != nil},
		portCheck{"MachineAllowed", p.MachineAllowed != nil},
		portCheck{"PendingInteractions", p.PendingInteractions != nil},
		portCheck{"PresentItem", p.PresentItem != nil},
		portCheck{"SessionTodos", p.SessionTodos != nil},
		portCheck{"Todo", p.Todo != nil},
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

func (h feedHost) InteractionStore(machine string) (feed.InteractionStore, string) {
	return h.feedPorts.InteractionStore(machine)
}

func (h feedHost) LaterTodos(ctx context.Context) (map[string]string, bool) {
	return h.feedPorts.LaterTodos(ctx)
}

func (h feedHost) MachineAllowed(ctx context.Context, machine string, id string) bool {
	return h.feedPorts.MachineAllowed(ctx, machine, id)
}

func (h feedHost) PendingInteractions() []proto.Interaction { return h.feedPorts.PendingInteractions() }

func (h feedHost) PresentItem(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem {
	return h.feedPorts.PresentItem(ctx, item)
}

func (h feedHost) SessionTodos(want map[[2]string]bool) map[[2]string][]string {
	return h.feedPorts.SessionTodos(want)
}

func (h feedHost) Todo(id string) (kept, open bool) { return h.feedPorts.Todo(id) }
