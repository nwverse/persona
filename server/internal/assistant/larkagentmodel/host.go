// Package larkagentmodel is an existing Lark /agent conversation following its purpose's model: before each new input
// it applies the Lark /agent purpose's binding (models.PurposeLarkAgent) when the conversation's execution stays the
// same, and otherwise queues one durable conversation switch onto the purpose's launcher, behind which the input
// waits, as every other cross-engine conversation move does. It moved out of the root package as one component
// (#7891): it reaches the rest of the assistant only through its Host and its construction-time collaborators, and the
// root reaches it only through its exported names. It holds no state of its own: its batches are the conversation
// switch book's, and which conversations are Lark /agent ones stays in the root, read from the origin book (origins.go).
//
//persona:layer application
package larkagentmodel

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// HistoryWaker wakes the durable history sync loop (*durablehistory.Component).
type HistoryWaker interface {
	Wake()
}

// LogicalObserver invalidates the logical conversations' cached index (*logicalhistory.Component).
type LogicalObserver interface {
	LogicalChanged()
}

// Option configures independent construction-time collaborators on Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators onto Component at construction without routing them through
// Host. Any omitted or nil-returning collaborator fails closed where required.
func WithCollaborators(
	convswitchOf func() *convswitch.Component,
	modelsOf func() *models.Component,
	historyOf func() HistoryWaker,
	observerOf func() LogicalObserver,
) Option {
	return func(c *Component) {
		c.convswitchOf = convswitchOf
		c.modelsOf = modelsOf
		c.historyOf = historyOf
		c.observerOf = observerOf
	}
}

// Host is what the component asks of the assistant root beyond platform.Base and its construction-time collaborators
// (docs/server/architecture.md "The assistant root package"). kernel/assembly implements it with narrow root callbacks.
type Host interface {
	platform.Base

	// LarkAgentConversation says whether conversation sid on machine is a Lark /agent one: its origin is the explicit
	// lark_agent origin, or the unified larkx channel's.
	LarkAgentConversation(ctx context.Context, machine string, sid string) bool
	// LarkxChannelOrigin says whether conversation sid on machine has the unified larkx channel's ordinary origin
	// (not the older explicit lark_agent one).
	LarkxChannelOrigin(ctx context.Context, machine string, sid string) bool
	// LogicalEngine is the execution identity the node on machine resolves for launcher; ok when the launcher is
	// registered there and prepares a segment.
	LogicalEngine(ctx context.Context, machine string, launcher string) (string, bool, error)
	// LogicalSendModel keeps a switched conversation on its active segment's execution choice for a send's params p;
	// true when it handled them.
	LogicalSendModel(ctx context.Context, machine string, session string, p map[string]any) (bool, error)
}

// Component is an existing Lark /agent conversation following its purpose's model, on its Host. It holds no state.
type Component struct {
	host         Host
	convswitchOf func() *convswitch.Component
	modelsOf     func() *models.Component
	historyOf    func() HistoryWaker
	observerOf   func() LogicalObserver
}

// New constructs the component on h with its construction-time collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
