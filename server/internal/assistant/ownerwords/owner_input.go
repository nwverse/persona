package ownerwords

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The owner-input record (#22076): the work event the manager writes for each message the owner sent their Agents
// from their own app, kept in session_work_events for 30 days. The weekly review reads it as the owner's words
// (OwnerAgentWords), so only their own app's send counts: the Agent-message route is open to every full device and
// cannot prove who wrote what it delivers (#22055), and Persona's own sends to an Agent carry their source instead.
//
// The hub tells the manager before the message is delivered (session.user_spoke), so there is no transcript line to
// point at yet. The node's link from a send to the line it became lives a day at most and only while that computer is
// connected, and a review reads a whole week, so an event that only pointed at the line would read as empty most of
// the time. The event therefore keeps the words, clipped, beside the Agents' own turn lines and under the same 30-day
// pruning (db.PruneSessionWork). The queue's backfill reads them with the send's client message id, so it names a
// send as the writer at arrival does (AgentSend).

// OwnerInput is the owner's words in a message sent to an Agent through source, trimmed; false when the record leaves
// it out: anything but the owner's own app (another Agent through the Agent-message route, Persona's own notices and
// relays, an extension), a command, and a message carrying someone else's provenance, the way the chat search index
// leaves those out of what the owner wrote to Persona (chatsearch.IndexText, #22046).
func OwnerInput(text, source string) (string, bool) {
	text = strings.TrimSpace(text)
	if source != assistantwire.OwnerInputApp || text == "" || strings.HasPrefix(text, "/") ||
		prompts.DeliveredSource(text) != nil || prompts.ParseInjected(text) != nil {
		return "", false
	}
	return text, true
}

// OwnerInputEvent is the kind of the work event that records one such message.
const OwnerInputEvent = "owner_input"

// The keys of an owner-input event's detail.
const (
	inputText        = "text"
	inputClientMsgID = "client_msg_id"
)

// OwnerInputDetail is an owner-input event's detail: the words, as the record keeps them (the caller clips them), and
// the send's client message id when it has one.
func OwnerInputDetail(text, clientMsgID string) map[string]any {
	detail := map[string]any{inputText: text}
	if clientMsgID != "" {
		detail[inputClientMsgID] = clientMsgID
	}
	return detail
}

// OwnerInputText is the owner's words an owner-input event's detail holds; "" for anything else.
func OwnerInputText(detail map[string]any) string {
	text, _ := detail[inputText].(string)
	return strings.TrimSpace(text)
}

// OwnerInputClientMsgID is the client message id an owner-input event's detail holds; "" when it has none (an event
// from before the queue, or a send without one).
func OwnerInputClientMsgID(detail map[string]any) string {
	id, _ := detail[inputClientMsgID].(string)
	return id
}
