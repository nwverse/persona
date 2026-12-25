package runtimeextras

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Hold is the message in carries, held until a rewind is done.
func (in TurnInput) Hold(text string, images []proto.Image, supervision bool, skillOwner string) assistantwire.RewindHeld {
	return assistantwire.RewindHeld{ID: newHeldID(), Text: text, Images: images, Supervision: supervision, SkillOwner: skillOwner, ClientMsgID: wireids.ClientMsgID(in.clientMsgID), OnceID: in.onceID}
}

// newHeldID is a held message's id, a UUID: Claude Code takes the message in under it (TurnInput.MessageID).
func newHeldID() assistantwire.RewindHeldID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return assistantwire.RewindHeldID(fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

// HeldTurnInput is m as its first send named it.
func HeldTurnInput(m assistantwire.RewindHeld) TurnInput {
	return InputNamed(string(m.ClientMsgID), m.OnceID)
}

type sendingHeldKey struct{}

// SendingHeld says ctx is a held message's send (SendHeld), which waits for none of them.
func SendingHeld(ctx context.Context) bool { return heldIDOf(ctx) != "" }

func heldIDOf(ctx context.Context) assistantwire.RewindHeldID {
	id, _ := ctx.Value(sendingHeldKey{}).(assistantwire.RewindHeldID)
	return id
}

// HeldEdit runs one change of a conversation's held messages, which are stored when it says that it changed them.
type HeldEdit func(change func(held *[]assistantwire.RewindHeld) bool)

// A held message ends in one of two ways, once: it went in, or the manager keeps it with the owner's undelivered messages. Until
// then the stored list has it. It is sent while it has no Refused, in its order. Refused, once stored, is final: the message is
// never sent again, whatever becomes of the call that gives it to the manager, so nothing behind it waits for that call.

// next is the first message still to be sent. A message from before they had ids gets one.
func (edit HeldEdit) next() (m assistantwire.RewindHeld, ok bool) {
	edit(func(held *[]assistantwire.RewindHeld) (named bool) {
		for i := range *held {
			if (*held)[i].ID == "" {
				if !named {
					*held = slices.Clone(*held)
				}
				(*held)[i].ID, named = newHeldID(), true
			}
		}
		if i := slices.IndexFunc(*held, func(h assistantwire.RewindHeld) bool { return h.Refused == "" }); i >= 0 {
			m, ok = (*held)[i], true
		}
		return named
	})
	return m, ok
}

// change edits message id with with, or drops it. It says whether the message is held.
func (edit HeldEdit) change(id assistantwire.RewindHeldID, with func(*assistantwire.RewindHeld) (changed, drop bool)) (held bool) {
	edit(func(list *[]assistantwire.RewindHeld) bool {
		i := slices.IndexFunc(*list, func(h assistantwire.RewindHeld) bool { return h.ID == id })
		if held = i >= 0; !held {
			return false
		}
		m := (*list)[i]
		changed, drop := with(&m)
		if drop {
			*list = slices.Concat((*list)[:i], (*list)[i+1:])
		} else if changed {
			*list = slices.Clone(*list)
			(*list)[i] = m
		}
		return changed || drop
	})
	return held
}

func (edit HeldEdit) has(id assistantwire.RewindHeldID) bool {
	return edit.change(id, func(*assistantwire.RewindHeld) (bool, bool) { return false, false })
}

// drop forgets message id: it went in, or the manager has it.
func (edit HeldEdit) drop(id assistantwire.RewindHeldID) {
	edit.change(id, func(*assistantwire.RewindHeld) (bool, bool) { return false, true })
}

func (edit HeldEdit) refuse(id assistantwire.RewindHeldID, reason string) {
	edit.change(id, func(m *assistantwire.RewindHeld) (bool, bool) {
		m.Refused = cmp.Or(reason, "refused")
		return true, false
	})
}

// heldGiveUp is how long a message that keeps failing holds up the ones behind it, from its first try on.
const heldGiveUp = 5 * time.Minute

// exhausted notes that a try of message id begun at started failed, and says whether it has been tried for long enough.
func (edit HeldEdit) exhausted(id assistantwire.RewindHeldID, started time.Time) (done bool) {
	edit.change(id, func(m *assistantwire.RewindHeld) (first, _ bool) {
		if first = m.FailedAt == 0; first {
			m.FailedAt = started.Unix()
		}
		done = time.Since(time.Unix(m.FailedAt, 0)) >= heldGiveUp
		return first, false
	})
	return done
}

// HeldWaits says whether any of held is still to be sent.
func HeldWaits(held []assistantwire.RewindHeld) bool {
	return slices.ContainsFunc(held, func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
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

// PopHeld takes the message ctx sends out of held, in the write that says it went in. It says whether ctx sends one.
func PopHeld(ctx context.Context, held *[]assistantwire.RewindHeld) (popped bool) {
	if id := heldIDOf(ctx); id != "" {
		HeldEdit(func(change func(*[]assistantwire.RewindHeld) bool) { popped = change(held) }).drop(id)
	}
	return popped
}

const (
	heldSendTimeout = 150 * time.Second // as a lost task's message
	heldKeepTimeout = 30 * time.Second
)

// SendHeld sends conversation session its held messages (edit), one at a time and in order, while the connection conn lasts (nil:
// the node never served), and gives the manager on peer the ones that never go in. It returns nil only when none is left; after an
// error the caller tries again (sessionexec.Again). send returns nil for a message that is in already. Never sent are Persona's own
// automatic "Continue", since the rewind cut or stopped the turn it is for and nobody's words are lost with it, and one that the
// conversation refuses for good, that may have arrived, or that has not gone in for heldGiveUp.
func SendHeld(conn context.Context, peer *rpc.Peer, session string, edit HeldEdit, send func(context.Context, assistantwire.RewindHeld) error) error {
	if conn == nil {
		conn = context.Background()
	}
	return errors.Join(edit.sendAll(conn, send), edit.handOver(conn, peer, session))
}

func (edit HeldEdit) sendAll(conn context.Context, send func(context.Context, assistantwire.RewindHeld) error) error {
	for m, ok := edit.next(); ok; m, ok = edit.next() {
		if conn.Err() != nil {
			return conn.Err()
		}
		if strings.HasPrefix(string(m.ClientMsgID), "model-retry:") {
			edit.drop(m.ID)
			continue
		}
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.WithValue(conn, sendingHeldKey{}, m.ID), heldSendTimeout)
		err := send(ctx, m)
		cancel()
		switch {
		case err == nil, !edit.has(m.ID): // recorded as in, whatever failed after that
			edit.drop(m.ID)
		case conn.Err() != nil:
			return conn.Err()
		case heldRefused(err), sessionexec.MaybeDelivered(err), edit.exhausted(m.ID, started):
			edit.refuse(m.ID, reasonOf(err))
		default:
			return err
		}
	}
	return nil
}

// handOver gives the manager every message that is refused. The manager knows one it has already by its id, so a call whose answer
// was lost is made again. The context is its own: the one of the send is over when that is why the message is given up.
func (edit HeldEdit) handOver(conn context.Context, peer *rpc.Peer, session string) error {
	var refused []assistantwire.RewindHeld
	edit(func(held *[]assistantwire.RewindHeld) bool {
		refused = slices.DeleteFunc(slices.Clone(*held), func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
		return false
	})
	if len(refused) == 0 {
		return nil
	}
	if peer == nil {
		return errors.New("no manager to keep the refused messages")
	}
	ctx, cancel := context.WithTimeout(conn, heldKeepTimeout)
	defer cancel()
	for _, m := range refused {
		q := assistantwire.HeldRefused{SessionID: wireids.SessionID(session), Message: m, Reason: m.Refused}
		if err := peer.Call(ctx, assistantwire.NodeHeldRefused, q, nil); err != nil {
			return fmt.Errorf("the manager did not keep a refused message: %w", err)
		}
		edit.drop(m.ID)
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

func reasonOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}
