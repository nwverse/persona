package runtimeextras

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// HeldMessage is a message a rewind took back from Claude Code before it had started: it goes in again after the rewind, ahead of
// anything newer. The conversation's stored state keeps it until then, so neither a restart nor a lost connection drops it.
type HeldMessage struct {
	Text        string                    `json:"text,omitempty"`
	Images      []proto.Image             `json:"images,omitempty"`
	Supervision bool                      `json:"supervision,omitempty"`
	ClientMsgID string                    `json:"client_msg_id,omitempty"`
	OnceID      assistantwire.RelayOnceID `json:"once_id,omitempty"`
}

// Hold is the message in carries, held.
func Hold(text string, images []proto.Image, supervision bool, in TurnInput) HeldMessage {
	return HeldMessage{Text: text, Images: images, Supervision: supervision, ClientMsgID: in.clientMsgID, OnceID: in.onceID}
}

// Input is the message as its first send named it.
func (m HeldMessage) Input() TurnInput { return InputNamed(m.ClientMsgID, m.OnceID) }

type sendingHeldKey struct{}

// WithSendingHeld marks the send of a held message, which waits for none of them.
func WithSendingHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, sendingHeldKey{}, true)
}

// SendingHeld says ctx is WithSendingHeld's.
func SendingHeld(ctx context.Context) bool { return ctx.Value(sendingHeldKey{}) == true }
