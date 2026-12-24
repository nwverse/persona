package runtimeextras

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Hold is the message in carries, held until a rewind is done.
func (in TurnInput) Hold(text string, images []proto.Image, supervision bool) assistantwire.RewindHeld {
	return assistantwire.RewindHeld{Text: text, Images: images, Supervision: supervision, ClientMsgID: wireids.ClientMsgID(in.clientMsgID), OnceID: in.onceID}
}

// HeldTurnInput is m as its first send named it.
func HeldTurnInput(m assistantwire.RewindHeld) TurnInput {
	return InputNamed(string(m.ClientMsgID), m.OnceID)
}

type sendingHeldKey struct{}

// WithSendingHeld marks the send of a held message, which waits for none of them.
func WithSendingHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, sendingHeldKey{}, true)
}

// SendingHeld says ctx is WithSendingHeld's.
func SendingHeld(ctx context.Context) bool { return ctx.Value(sendingHeldKey{}) == true }
