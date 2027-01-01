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
	// AnswerOwnerMessage answers a message that was routed to OwnerMessageAnswer from what m can read. "" is no answer:
	// the message is then the main conversation's.
	AnswerOwnerMessage(ctx context.Context, m OwnerMessage) string
}

// OwnerMessage is one message and everything a decision about it may use. The core lists only leads the main
// conversation may reach.
type OwnerMessage struct {
	Text string
	// Doing is what the main conversation works on now, "" when not known.
	Doing string
	Leads []OwnerMessageLead
	// Earlier are the latest messages that were answered this way or handed to one of Leads, oldest first.
	Earlier []OwnerMessageAnswered
	// Read is what the main conversation itself may read, as text for the model, "" when there is nothing. query is for
	// OwnerMessageNotes alone.
	Read func(ctx context.Context, what OwnerMessageRead, query string) string
	// Ask is one call of the assistant.reception model with a JSON answer. ctx bounds it.
	Ask func(ctx context.Context, system, input string, out any) error
}

// OwnerMessageAnswered is a message and the answer it had, or the lead it went to.
type OwnerMessageAnswered struct {
	Said, Answer string
	Lead         wireids.ConversationID
}

// OwnerMessageRead is something an answer may read. There is nothing here that writes.
type OwnerMessageRead string

const (
	OwnerMessageNow       OwnerMessageRead = "now"       // the owner's date and time
	OwnerMessageTodos     OwnerMessageRead = "todos"     // the open to-dos and how they stand
	OwnerMessageFollowups OwnerMessageRead = "followups" // what is scheduled
	OwnerMessageNotes     OwnerMessageRead = "notes"     // the knowledge base, searched for query
)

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
	OwnerMessageSplit  = "split"  // two requests, each with an outcome of its own (only OwnerMessageRoute.Counted says so)
)

// OwnerMessageRoute is the decision. Lead is set for OwnerMessageLeadTo alone. By says what decided, for the metrics:
// never any of the message's words.
type OwnerMessageRoute struct {
	Outcome string
	Lead    wireids.ConversationID
	By      string
	// Then is a second request in the same message that has nothing to do with the first. Outcome and Lead are then the
	// first one's.
	Then OwnerMessageThen
}

// OwnerMessageThen is who takes what the message says from byte At on. At 0 is no second request.
type OwnerMessageThen struct {
	At      int
	Outcome string
	Lead    wireids.ConversationID
}

// Counted is the outcome as the metrics have it.
func (r OwnerMessageRoute) Counted() string {
	if r.Then.At > 0 {
		return OwnerMessageSplit
	}
	return r.Outcome
}
