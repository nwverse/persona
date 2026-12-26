package tuisubmit

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WaitingType is the bridge's line about the owner's messages it has not started typing, after each change ("waiting"),
// with the one it took back ("withdrawn"). WithdrawRequest is the control request for the latter, by message_uuid.
const (
	WaitingType     = "persona_input_waiting"
	WithdrawRequest = "persona_withdraw_input"
)

// OwnerInput is an owner's message the node wrote to a bridge. MidTurn: while a turn ran, which ends without it.
type OwnerInput struct {
	Token, ID, Text string
	Images          []proto.Image
	MidTurn         bool
}

// Withdrawable is what of written the owner can still take back: the messages the bridge says wait. Once typed, a
// message is in Claude Code's own queue, where nothing names it. One that began a turn is not offered either: nothing
// would end that turn.
func Withdrawable(written []OwnerInput, waiting []string) []proto.QueuedInput {
	out := []proto.QueuedInput{}
	for _, in := range written {
		if in.MidTurn && slices.Contains(waiting, in.Token) {
			out = append(out, proto.QueuedInput{ClientMsgID: wireids.ClientMsgID(in.ID), Text: in.Text})
		}
	}
	return out
}

// TakeBack withdraws the message id of written. The bridge decides, between this and starting to type it. control
// sends it a request, and refuse makes a coded refusal.
func TakeBack(ctx context.Context, written []OwnerInput, id string, control func(context.Context, map[string]any) (json.RawMessage, error),
	refuse func(code, message string) error) (proto.QueueEdit, error) {
	var in OwnerInput
	for _, w := range written { // the last attempt
		if w.ID == id {
			in = w
		}
	}
	if in.Token == "" {
		return proto.QueueEdit{}, refuse("queue_changed", "the queue changed meanwhile: look again")
	}
	var answer struct {
		Withdrawn bool `json:"withdrawn"`
	}
	if in.MidTurn {
		raw, err := control(ctx, map[string]any{"subtype": WithdrawRequest, "message_uuid": in.Token})
		if err != nil {
			return proto.QueueEdit{}, err
		}
		_ = json.Unmarshal(raw, &answer)
	}
	if !answer.Withdrawn {
		return proto.QueueEdit{}, refuse("queue_taken", "Claude Code has that message already")
	}
	out := proto.QueueEdit{Queue: []string{in.Text}}
	if len(in.Images) > 0 {
		out.Images = [][]proto.Image{in.Images}
	}
	return out, nil
}
