// Package missingreply is the assistant's recovery of a missing reply: when an Assistant conversation's turn settles
// with no written answer to the owner's last message (only tool output, or a placeholder such as "No response
// requested."), it asks the conversation once to answer again (prompts' assistant/answer_again.md) and, when that
// cannot be done, leaves a notice in the conversation's feed that asks the owner to send the message again. The
// owner's last vouched app input of each conversation is kept under the assistant.reply_input/ settings, so that
// overlapping completions, a newer input and a replacement manager agree on that one attempt. It moved out of the root
// package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the
// assistant only through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package missingreply

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the recovery takes from the rest of the assistant: the platform's base, and what it asks of the other
// parts in its own words (docs/server/architecture.md "The assistant root package"). The root's missing_reply.go
// implements it.
type Host interface {
	platform.Base

	// AfterSettle runs settled for machine's conversation sid once its turn stayed still, on a timer.
	AfterSettle(ctx context.Context, settled func(context.Context, string, string), machine string, sid string)
	// AppendFeedOnce writes a line with this id to conversation's feed, once whoever writes it and however often; fresh
	// is false when the feed has it already.
	AppendFeedOnce(ctx context.Context, id string, conversation string, kind string, ref string, body any) (bool, error)
	// DecoratedSession is machine's session sid with the assistant's decorations on it; false when there is none.
	DecoratedSession(machine string, sid string) (proto.Session, bool)
	// HeldBy is the card that holds machine's conversation session's turn; nil when none does.
	HeldBy(ctx context.Context, machine string, session string) *proto.Interaction
	// HistorySource reads a conversation's history (method, a device method such as
	// assistantwire.DeviceSessionItems) from where it is kept, into out.
	HistorySource(ctx context.Context, machine string, method string, params any, out any) error
	// QueuedFor is how many messages the assistant's relay queue holds for conversation id.
	QueuedFor(id string) int
	// SendParams is the params of a message the manager writes, with what it runs on filled in. It never marks the
	// message as the owner's own words, as the Service's exported SendParams does an app's.
	SendParams(ctx context.Context, p assistantwire.SendParams) (map[string]any, error)
	// ClaimReply checks owner, the owner's input of conversation sid, against the inputs the owner sent through the
	// assistant (kept in memory), and records the one attempt to get its reply; false when the input is not one of
	// them or its reply was asked for already.
	ClaimReply(sid string, owner proto.Item) bool
}

// Component is the missing reply recovery. It holds no state of its own (the inputs it arbitrates are settings in
// the store, and the in-memory record of the owner's sends is the Host's), so the root makes one on each use.
type Component struct {
	host Host
	// ownerTurnMax is the relay's longest owner turn: an input recorded longer ago than that is no candidate for a
	// recheck.
	ownerTurnMax time.Duration
}

// New is the recovery on h; ownerTurnMax bounds how old a recorded input Recheck still looks at.
func New(h Host, ownerTurnMax time.Duration) *Component {
	return &Component{host: h, ownerTurnMax: ownerTurnMax}
}
