// Package undelivered is the assistant's kept owner messages (docs/assistant/assistant.md "Messages that could not go
// in", #10194): the owner's messages to an assistant conversation that the hub could not deliver
// (assistant.keep_undelivered), kept in the manager's settings, shown on their conversation's row, sent again in order
// with backoff, looked for in the conversation after a try in doubt, and the owner's Retry, Delete and
// stop-background-and-send routes. It moved out of the root package as one component (docs/server/architecture.md
// "The assistant root package"): it reaches the rest of the assistant only through its Host and wired collaborators,
// and the root reaches it only through its exported methods. The refusal parsing, the wording and the route handlers
// it uses are internal/assistant/undeliveredbg's; a file or function a comment here names without a package is the
// root's unless this package declares it.
//
//persona:layer application
package undelivered

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the kept messages ask of the assistant root beyond platform.Base, platform.Routes, and their
// construction-time collaborators (docs/server/architecture.md "The assistant root package"). The root's
// quiet_messages.go supplies the narrow ports and collaborators; kernel/assembly implements the Host and registers
// the routes and loop.
type Host interface {
	platform.Base
	platform.Routes

	// ClaimSupervisorSettleLocked claims the supervisor's exact choice that waits on kept message k, which just went
	// in, with the book's lock held, so the claim and the message's drop are one step for the supervisor's reap. It
	// returns what settles that choice once the lock is released; that does nothing when no choice waits on k.
	ClaimSupervisorSettleLocked(k KeptMessage) func(context.Context)
	// ConversationAvailable is Service.conversationAvailable: an error when the conversation was deleted or its id is
	// not valid.
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// DrainQueued sends conversation id's queued messages on machine, if it has any, now that no kept owner message
	// waits ahead of them.
	DrainQueued(machine string, id string)
	// MarkSupervisorSettleKept is Service.markSupervisorSettleKept: an exact supervisor choice waiting on the owner's
	// message clientMsgID waits on the kept one now.
	MarkSupervisorSettleKept(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time)
	// MessageParams is Service.messageParams: SendParams for the owner's own message (owner), as it would go now.
	MessageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error)
	// ReapSupervisorSettles is Service.reapSupervisorSettles: the supervisor's choices that waited on kept messages
	// which failed meanwhile are dropped.
	ReapSupervisorSettles(now time.Time)
	// WithOwnerRelayLater is Service.withOwnerRelayLater (quiet_messages.go): the relays waiting for the owner's next
	// message go in front of p's text, and the returned func settles them once the send's outcome is known.
	WithOwnerRelayLater(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error)
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// Component is the kept owner messages: the book a Service gets at their first use through the root's
// keptMessages entry (quiet_messages.go), constructed by kernel/assembly.
type Component struct {
	host        hostDeps
	undelivered undeliveredBook
}

// New is the kept messages on h, under lock mu, with its construction-time collaborators. The lock is the Service's:
// the supervisor's settle book (decision_supervisor_reply.go) holds it over its look at a kept message, so a choice
// waiting on the message is claimed in the same step as the message's drop. A nil mu is a lock of the book's own.
func New(h Host, mu *sync.Mutex, opts ...Option) *Component {
	if mu == nil {
		mu = new(sync.Mutex)
	}
	c := &Component{host: hostDeps{Host: h}, undelivered: undeliveredBook{mu: mu}}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
