// Package machinehandoff moves the owner's agents to another of the owner's computers as one background job (POST
// /api/v1/assistant/machine-handoffs, assistantwire.MachineHandoffRequest): it checks the request and the two
// computers, saves the job as a feed item of the main conversation, and its loop moves each agent with the owner's
// to-do handoff, keeping the item's summary up to date until every agent has moved, failed or is unconfirmed. It
// moved out of the root package as one component (docs/server/architecture.md "The assistant root package"): it
// reaches the rest of the assistant only through its Host, and the root reaches it only through its exported names.
// The to-do book, the main conversation and the to-do handoff itself stay in the root.
//
//persona:layer application
package machinehandoff

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var errMainChatUnavailable = errors.New("machinehandoff: main conversation collaborator unavailable")

// Host is what the machine handoff takes from the rest of the assistant beyond platform.Base, platform.Routes,
// platform.SessionLookup, and its construction-time collaborators (docs/server/architecture.md "The assistant root
// package"): machine identity equivalence, the main conversation's feed writes/broadcasts, and what the root keeps of
// the to-do book and the to-do handoff. kernel/assembly/machinehandoff.go implements it over typed root ports.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	// SameMachine says whether a and b name one computer.
	SameMachine(a string, b string) bool
	// EnsureTodosLoaded loads the to-do book; its error is the one the route answers with.
	EnsureTodosLoaded(ctx context.Context) error
	// HandoffTodo is the open to-do machine's agent session works on, when a batch move may carry it (that agent is
	// the to-do's only active one): its id and title.
	HandoffTodo(machine string, session string) (id string, title string, ok bool)
	// AppendFeedItem adds an item of kind to conversation's feed, once per id when once is set: the item, and whether
	// it is new.
	AppendFeedItem(ctx context.Context, id string, once bool, conversation string, kind string, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	// BroadcastFeedItem tells the apps that item of conversation's feed changed.
	BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem)
	// HandoffByOp is to-do todoID's handoff of operation operationID; nil when there is none.
	HandoffByOp(ctx context.Context, todoID string, operationID string) (*assistantwire.TodoContextHandoff, error)
	// ExecuteHandoff moves to-do todoID's agent from source to computer target as the owner's handoff of operation
	// opID: the handoff, and the error code it ended with.
	ExecuteHandoff(ctx context.Context, todoID string, opID string, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error)
}

// Option configures direct collaborators on Component at construction time.
type Option func(*Component)

// WithWake wires the Service's channel that wakes the background handoff loop.
func WithWake(ch chan struct{}) Option {
	return func(c *Component) { c.wake = ch }
}

// WithMainChat wires the main conversation owner directly (*mainchat.Chat) so handoff jobs reserve the main
// conversation without routing through Host.
func WithMainChat(fn func() *mainchat.Chat) Option {
	return func(c *Component) { c.mainChatOf = fn }
}

// Component is the machine handoff. It holds no state of its own (the loop's wake channel is the Service's, wired via
// WithWake), so the root makes one on each use.
type Component struct {
	host       Host
	wake       chan struct{}
	mainChatOf func() *mainchat.Chat

	// Package-internal test hook for main conversation reservation; nil in production.
	reserveMainHook func(ctx context.Context) (string, error)
}

// New is the machine handoff on h with its construction-time collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) reserveMain(ctx context.Context) (string, error) {
	if c.reserveMainHook != nil {
		return c.reserveMainHook(ctx)
	}
	if c.mainChatOf == nil {
		return "", errMainChatUnavailable
	}
	mc := c.mainChatOf()
	if mc == nil {
		return "", errMainChatUnavailable
	}
	return mc.ReserveMain(ctx)
}
