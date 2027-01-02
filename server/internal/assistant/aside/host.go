// Package aside is the assistant's side chats (docs/assistant/assistant.md "Side chats"): POST
// /api/v1/assistant/conversations/{id}/aside, which opens a read-only side chat beside an assistant conversation (a
// copy of it on its node, or a new conversation told its record) and sends the owner's question as its first message,
// and POST /api/v1/assistant/conversations/{id}/aside/promote, which turns an idle side question into an ordinary
// conversation. It reaches the rest of the assistant through its narrow Host and construction-time collaborators; the
// side chats' authority and origin book stay in the root's aside_policy.go and origins.go.
//
//persona:layer application
package aside

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the side chats ask of the assistant root beyond platform.Base, platform.Routes, and direct
// collaborators (docs/server/architecture.md "The assistant root package"). The root's aside_policy.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// DirectionMachine is the computer hosting conversation id, read with the owner's settings at each call.
	DirectionMachine(ctx context.Context, id string) string
	// GuestOrVisitor says whether machine's conversation id is a guest's, or in a private-chat visitor's tree (their
	// conversation, one it opened, a side chat of one) or one whose tree cannot be told; an error when the guests
	// cannot be read.
	GuestOrVisitor(ctx context.Context, machine, id string) (bool, error)
	// IsBackground says whether conversation id is the one kept as the background supervisor.
	IsBackground(ctx context.Context, id string) bool
	// Start opens a new assistant conversation, as an app's start does.
	Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
}

// Component is the side chats, holding its Host, wired collaborators, and the tests' stand-in for node announcement.
type Component struct {
	host           Host
	deps           collaborators
	asideAnnounced func(string) bool
}

// New is the side chats on h configured with opts.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
