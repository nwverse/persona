// Package availability is the assistant's availability metrics (docs/assistant/assistant.md "Availability metrics"):
// how long the owner waits for an assistant conversation's reply, what its rounds are spent on, how long system
// messages wait in its queue, who answers the cards, and what supervision costs per accepted task. It moved out of
// the root package as one component (#24055): it reaches the rest of the assistant only through its Host and direct
// collaborators, and the root reaches it only through its exported methods. The weekly setup block's tier line reads
// its tier and counts its reviews here too (setup_suggest_tier.go, #5805).
//
//persona:layer application
package availability

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
)

// Host is what the metrics take from the rest of the assistant beyond platform ports and direct collaborators
// (docs/server/architecture.md "The assistant root package"). kernel/assembly implements it with narrow root callbacks.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	// AssistantConversation is Service.assistantCwdConversation: machine's node lists session in the assistant's
	// directory.
	AssistantConversation(machine string, session string) bool
	// ConversationMachine is Service.directionMachineNow.
	ConversationMachine(ctx context.Context, id string) string
	// ConversationRole is Service.supervisionRoleOf: the conversation's supervision role (main, background, leader, or side).
	ConversationRole(ctx context.Context, id string) supervisionrole.Role
	// OpenTasks is Service.availOpenTasks: the open to-dos, -1 when they are not loaded.
	OpenTasks() int
	// QueuedConversations is Service.availabilityQueued: the conversations with system messages waiting now.
	QueuedConversations(ctx context.Context, now time.Time) []QueuedNow
	// TaskAsks is Service.availAsks: the acceptance book's answered task cards since a time.
	TaskAsks(ctx context.Context, since time.Time) []TaskAsk
	// WorkEvent is Service.workEvent.
	WorkEvent(machine string, session string, kind string, detail map[string]any)
}

// Component is the availability metrics on a Host, with its wait book and direct collaborators (#24055).
// A Service gets it at its first use; kernel/assembly constructs its Host and wires collaborators.
type Component struct {
	host Host

	rounds   *RoundBook
	modelsOf func() *models.Component

	book waitBook // availability.go: the inputs, the rounds' waits and the owner's messages seen
}

// New is the availability metrics on h with optional direct collaborators, its wait book empty as the Service's was.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
