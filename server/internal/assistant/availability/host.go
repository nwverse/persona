// Package availability is the assistant's availability metrics (docs/assistant/assistant.md "Availability metrics"):
// how long the owner waits for an assistant conversation's reply, what its rounds are spent on, how long system
// messages wait in its queue, who answers the cards, and what supervision costs per accepted task. It moved out of
// the root package as one component (#24055): it reaches the rest of the assistant only through its Host, and the
// root reaches it only through its exported methods. The weekly setup block's tier line reads its tier and counts its
// reviews here too (setup_suggest_tier.go, #5805).
//
//persona:layer application
package availability

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
)

// Host supplies the assistant services used by availability metrics.
// The implementation lives in kernel/assembly/reporting.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	// AssistantConversation checks listed sessions by assistant directory or recorded start origin
	// (Service.assistantCwdConversation).
	AssistantConversation(machine string, session string) bool
	// CloseRound ends the round and retains it as the latest, including who started it and when
	// (Service.availRoundEnds).
	CloseRound(machine string, session string) (source string, started time.Time, ok bool)
	// ConversationMachine is Service.directionMachineNow.
	ConversationMachine(ctx context.Context, id string) string
	IsBackground(ctx context.Context, id string) bool
	IsLeader(ctx context.Context, id string) bool
	IsMain(ctx context.Context, id string) bool
	Models() *models.Component
	// OpenRound returns who started the active round and when (Service.availRoundOpen).
	OpenRound(machine string, session string) (source string, started time.Time, open bool)
	// OpenTasks returns -1 until the to-dos load (Service.availOpenTasks).
	OpenTasks() int
	// QueuedConversations lists conversations with pending system messages (Service.availabilityQueued).
	QueuedConversations(ctx context.Context, now time.Time) []QueuedNow
	// RenameRound updates the source only if it matches from. Service.availRoundRenamed checks
	// the active round, falling back to the last completed round when none is active.
	RenameRound(machine string, session string, from string, to string) bool
	// StartRound is Service.availRoundStarts.
	StartRound(machine string, session string, source string, at time.Time)
	// TaskAsks returns resolved cards asked at or after since, including superseded cards
	// (Service.availAsks).
	TaskAsks(ctx context.Context, since time.Time) []TaskAsk
	WorkEvent(machine string, session string, kind string, detail map[string]any)
	// WorkEvents returns events since the given time and false if there is no database (Service.availWorkEvents).
	WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error)
}

// Component is the availability metrics on a Host, with the book the Service's avail field held before the move
// (#24055). A Service gets it at its first use; kernel/assembly constructs its Host.
type Component struct {
	host Host

	book waitBook // availability.go: the inputs, the rounds' waits and the owner's messages seen
}

// New is the availability metrics on h, their book empty as the Service's was.
func New(h Host) *Component { return &Component{host: h} }
