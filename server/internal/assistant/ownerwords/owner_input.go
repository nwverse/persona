package ownerwords

import "strings"

// The owner-input record (#22076): the work event the manager writes for each message the owner's own app sent an
// Agent, kept in session_work_events for 30 days. The weekly review reads its words; the queue's backfill reads them
// with the send's client message id, so it names a send as the writer at arrival does (AgentSend).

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
