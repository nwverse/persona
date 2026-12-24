package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Hold is the message in carries, held until a rewind is done.
func (in TurnInput) Hold(text string, images []proto.Image, supervision bool, skillOwner string) assistantwire.RewindHeld {
	return assistantwire.RewindHeld{Text: text, Images: images, Supervision: supervision, SkillOwner: skillOwner, ClientMsgID: wireids.ClientMsgID(in.clientMsgID), OnceID: in.onceID}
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

// HeldRetry says m is Persona's own automatic "Continue" for a failed turn. The rewind cut or stopped that turn, so there is
// nothing left to continue and nobody's words are lost with it.
func HeldRetry(m assistantwire.RewindHeld) bool {
	return strings.HasPrefix(string(m.ClientMsgID), "model-retry:")
}

// HeldRefused says err refuses the message itself, and would every time: the conversation takes no more input, a file or skill
// it names is gone, or the refusal says that a retry does not help. Anything else (a start that failed, a manager that does not
// answer) passes, and the message waits.
func HeldRefused(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case "conversation_retired", "file_unavailable", "skill_unavailable", proto.CodeLauncherIncompatible:
		return true
	}
	var data struct {
		Retryable *bool `json:"retryable"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Retryable != nil && !*data.Retryable
}

// KeepHeldRefused gives the manager on peer the message m that conversation session refuses with why, for the owner to see.
func KeepHeldRefused(ctx context.Context, peer *rpc.Peer, session string, m assistantwire.RewindHeld, why error) error {
	if peer == nil {
		return errors.New("no manager to keep the refused message")
	}
	var re *rpc.Error
	reason := why.Error()
	if errors.As(why, &re) {
		reason = re.Message
	}
	q := assistantwire.HeldRefused{SessionID: wireids.SessionID(session), Message: m, Reason: reason}
	if err := peer.Call(ctx, assistantwire.NodeHeldRefused, q, nil); err != nil {
		return fmt.Errorf("the manager did not keep the refused message: %w", err)
	}
	return nil
}
