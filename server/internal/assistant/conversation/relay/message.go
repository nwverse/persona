package relay

import (
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"time"
)

// The tools and senders a message is known by.
const (
	AskAnswerTool = "ask_answer"
	// ChatReplyTool is the relay kind of a chat's new messages told to a conversation that wrote there as the user.
	ChatReplyTool = "chat_reply"
	// RefusedTool marks the line that tells a conversation its message was refused for good (Message.Tool).
	RefusedTool = "relay_refused"
	// SpawnNoticeTool is the relay kind of a spawned conversation's notice to the one that opened it.
	SpawnNoticeTool = "spawn_notice"
	// TaskEndTool is the relay kind of a task's end told to the conversation that planned it (taskEndedNotice).
	TaskEndTool = "task_end"
	// PrFollowupTool is the relay kind of a post-closure delivery-PR event told to the closed to-do's original
	// supervisor conversation (pr_followup.go). Like task_end it is a record, not a push of its own and no hop.
	PrFollowupTool = "pr_followup"
	// PushDeliveryFailedTool marks the manager's follow-up note sent to wake a conversation after a notify_user
	// push finishes with zero accepted devices. Refused in turn, it leaves delivery without emitting another push.
	PushDeliveryFailedTool = "push_delivery_failed"
	// ExtensionEventTool marks a queued extension event (Message.Tool). Message.From is then the extension's id and
	// Message.Key the event's key.
	ExtensionEventTool = "extension_event"
	ExternalQuietTool  = "external_quiet_note"
	// ApprovalResultFrom starts the From of an approval result's relay message (approval_journal.go), which is otherwise a
	ApprovalResultFrom = "approval-result-"
	// NoticeTool marks a queued task notice (Message.Tool). Message.From is then the todo id.
	NoticeTool = "task_notice"
	// SuperviseTool marks a queued supervision message (Message.Tool).
	SuperviseTool = "supervise"
)

// Stored is a message as the database keeps it, with what this package puts into its generic parts.
type Stored = db.RelayMessage[quoteverify.Request, ChatReply]

// Message is one message to a conversation that waits in its queue, or is kept for it.
type Message Stored

// ChatReply is what a chat_reply message tells, kept with it so that a later batch of the same chat merges.
type ChatReply = chatReplyRecord

type chatReplyRecord struct {
	Thread string    `json:"thread"`
	Title  string    `json:"title,omitempty"`
	Group  bool      `json:"group,omitempty"`  // a group chat; else a direct one
	Sender string    `json:"sender,omitempty"` // who wrote the newest message
	Sent   time.Time `json:"sent"`             // the conversation's latest send there
	IDs    []string  `json:"ids"`              // the messages it tells, by the connector's ids
	// Earlier: Context also has messages a chat_reply that went in before told.
	Earlier bool   `json:"earlier,omitempty"`
	Context string `json:"context"`
}

// MessageID is the once_id every try of message msg to conversation to goes under: made from the message, so
// the same after the manager restarts and for messages queued before ids existed, and different for any other one.
// A detached continuation's text may change when its grant is consumed; its occurrence metadata, not that text,
// identifies the delivery. load pins the old text hash on pre-upgrade queued continuations. The pure identity
// rules live in relayfold.
func MessageID(to string, msg Message) string {
	return relayfold.MessageID(to, identity(msg))
}

// LegacyMessageID is the identity used before continuation text became
// non-identifying. It is retained only when loading an existing queue.
func LegacyMessageID(to string, msg Message) string {
	return relayfold.LegacyMessageID(to, identity(msg))
}

// SameLegacyContinuation recognizes the journal occurrence of a queued
// pre-upgrade continuation even after its retry text becomes a no-retry notice.
// Its pinned OnceID deliberately remains the old text hash, so comparing only
// the newly computed ID would append the same journal result again.
func SameLegacyContinuation(a, b Message) bool {
	return relayfold.SameLegacyContinuation(identity(a), identity(b))
}

// identity projects the identity-relevant fields of a message for the
// relayfold identity rules.
func identity(msg Message) relayfold.Identity {
	return relayfold.NewIdentity(msg.OnceID, msg.From, msg.Tool, msg.State, msg.At, msg.Text,
		msg.Continuation, msg.ContinuationDigest)
}

// MessageIDText is the once_id of a message whose identity is text, whatever it says.
func MessageIDText(to string, msg Message, text string) string {
	return relayfold.MessageIDText(to, msg.From, msg.Tool, msg.State, msg.At, text)
}

// SameValue compares persisted values, independent of JSON-cloned pointers and time locations or monotonic clocks.
func SameValue(a, b Message) bool {
	normalize := func(m Message) Message {
		supervisequeue.NormalizeTimes((*Stored)(&m))
		if m.Quote != nil {
			q := *m.Quote
			q.At = q.At.Round(0).UTC()
			m.Quote = &q
		}
		if m.Chat != nil {
			c := *m.Chat
			c.Sent = c.Sent.Round(0).UTC()
			m.Chat = &c
		}
		return m
	}
	return reconcile.SettingJSONEqual(normalize(a), normalize(b))
}

// SameHeadContent compares the message generation, ignoring only the attempt progress the draining writer saves
func SameHeadContent(a, b Message) bool {
	a.ClearAttemptState()
	b.ClearAttemptState()
	a.QueueAlerted, b.QueueAlerted, a.InterruptAttempted, b.InterruptAttempted = false, false, false, false
	return SameValue(a, b)
}
