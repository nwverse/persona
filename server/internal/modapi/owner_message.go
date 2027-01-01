package modapi

import (
	"context"

	"github.com/nwverse/persona/server/internal/wireids"
)

// OwnerMessageRouter is implemented by a built-in module that says who should take a message the owner sends while the
// main conversation works (#52083). The core asks it while it dispatches the message, which an extension's program
// cannot answer in time. It decides and does nothing: the core keeps the message, the claim on it and its delivery.
type OwnerMessageRouter interface {
	RouteOwnerMessage(ctx context.Context, m OwnerMessage) OwnerMessageRoute
}

// OwnerMessage is one message and everything a decision about it may use. The core lists only leads the main
// conversation may reach.
type OwnerMessage struct {
	Text string
	// Doing is what the main conversation works on now, "" when not known.
	Doing string
	Leads []OwnerMessageLead
	// Ask is one call of the assistant.reception model with a JSON answer. ctx bounds it.
	Ask func(ctx context.Context, system, input string, out any) error
}

// OwnerMessageLead is a direction lead a message may go to.
type OwnerMessageLead struct {
	ID             wireids.ConversationID
	Title, Project string
}

// Who takes an owner's message.
const (
	OwnerMessageAnswer = "answer" // answered beside the main conversation, from what can be read
	OwnerMessageLeadTo = "route"  // handed to Lead
	OwnerMessageSteer  = "steer"  // into the running turn
	OwnerMessageMain   = "main"   // the main conversation's queue: everything else, and any doubt
)

// OwnerMessageRoute is the decision. Lead is set for OwnerMessageLeadTo alone. By says what decided, for the metrics:
// never any of the message's words.
type OwnerMessageRoute struct {
	Outcome string
	Lead    wireids.ConversationID
	By      string
}
