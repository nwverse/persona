package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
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

// SendingHeld says ctx is a held message's send (SendHeld), which waits for none of them.
func SendingHeld(ctx context.Context) bool { return ctx.Value(sendingHeldKey{}) == true }

// HeldEdit runs one change of a conversation's held messages, which are stored when it says that it changed them.
type HeldEdit func(change func(held *[]assistantwire.RewindHeld) bool)

func (edit HeldEdit) all() (held []assistantwire.RewindHeld) {
	edit(func(h *[]assistantwire.RewindHeld) bool { held = *h; return false })
	return held
}

// heldGiveUp is how long a message that keeps failing holds up the ones behind it, from its first failure on.
const heldGiveUp = 5 * time.Minute

// exhausted notes at now that m, the first held message, did not go in, and says whether it has been tried for long enough.
func (edit HeldEdit) exhausted(m assistantwire.RewindHeld, now time.Time) (done bool) {
	edit(func(held *[]assistantwire.RewindHeld) bool {
		if len(*held) == 0 || (*held)[0].Text != m.Text || (*held)[0].ClientMsgID != m.ClientMsgID {
			return false // it went in after all
		}
		if m.FailedAt != 0 {
			done = now.Sub(time.Unix(m.FailedAt, 0)) >= heldGiveUp
			return false
		}
		*held = slices.Clone(*held)
		(*held)[0].FailedAt = now.Unix()
		return true
	})
	return done
}

// BeginBehindHeld is begin, the turn of a newer message at conversation's input, once nothing is held any more: messages may
// be held again while it waits for its turn. replay sends them; while they do not go in, neither does the newer one: it is refused
// as busy, which the manager keeps for later. waits says whether any is held that it has to stay behind.
func BeginBehindHeld(waits func() bool, replay func() error, begin func() (func(), error), lang i18n.Lang) (func(), error) {
	for {
		if err := replay(); err != nil && waits() {
			data, _ := json.Marshal(map[string]any{"delivered": "none", "reason": assistantwire.BusyReasonTurn, "retryable": true})
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: i18n.T(lang, "rpc-errors.assistant_held_ahead"), Data: data}
		}
		release, err := begin()
		if err != nil || !waits() {
			return release, err
		}
		release()
	}
}

// PopHeld takes the first message out of held: it went in, or never will.
func PopHeld(held *[]assistantwire.RewindHeld) bool {
	if len(*held) == 0 {
		return false
	}
	*held = slices.Clone((*held)[1:])
	return true
}

// SendHeld sends conversation session its held messages (edit), the first one each time, while the connection conn lasts (nil: the
// node never served). It returns nil only when none is left. A message that went in is out of them once send returns. Two are taken
// out without going in: Persona's own automatic "Continue", since the rewind cut or stopped the turn it is for and nobody's words are
// lost with it, and one the conversation refuses for good or has not taken for heldGiveUp, once the manager on peer has it for the
// owner to see, so that the ones behind it can go in.
func SendHeld(conn context.Context, peer *rpc.Peer, session string, edit HeldEdit, send func(context.Context, assistantwire.RewindHeld) error) error {
	if conn == nil {
		conn = context.Background()
	}
	one := func(m assistantwire.RewindHeld) error {
		if strings.HasPrefix(string(m.ClientMsgID), "model-retry:") {
			edit(PopHeld)
			return nil
		}
		ctx, cancel := context.WithTimeout(context.WithValue(conn, sendingHeldKey{}, true), 150*time.Second) // as a lost task's message
		defer cancel()
		err := send(ctx, m)
		if err == nil || !heldRefused(err) && (conn.Err() != nil || !edit.exhausted(m, time.Now())) {
			return err
		}
		if kept := keepHeldRefused(ctx, peer, session, m, err); kept != nil {
			return errors.Join(err, kept)
		}
		edit(PopHeld)
		return nil
	}
	for held := edit.all(); len(held) > 0; held = edit.all() {
		if conn.Err() != nil {
			return conn.Err()
		}
		if err := one(held[0]); err != nil {
			return err
		}
	}
	return nil
}

// heldRefused says err refuses the message itself, and would every time: the conversation takes no more input, a file or skill
// it names is gone, or the refusal says that a retry does not help. Anything else (a start that failed, a manager that does not
// answer) passes, and the message waits.
func heldRefused(err error) bool {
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

// keepHeldRefused gives the manager on peer the message m that conversation session refuses with why, for the owner to see.
func keepHeldRefused(ctx context.Context, peer *rpc.Peer, session string, m assistantwire.RewindHeld, why error) error {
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
