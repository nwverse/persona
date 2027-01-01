package convswitch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// One conversation's switch, chosen while it works (docs/protocol/protocol.md "Queuing a switch behind the current
// work"). It is an ordinary batch of one item, marked UserQueued, so the book saves it before anything runs, starts it
// once the conversation settled and recovers it after a restart. What is added here is the person's side: the last
// choice replaces the one before, the choice can be seen and cancelled, and a message sent while it waits is never
// delivered to a connection its sender did not expect.

// Why a person's queued switch ended without failing.
const (
	codeCancelled = "cancelled"
	codeReplaced  = "replaced"
)

// Reasons kept on a switch operation this file cancels, so a pass that finds the operation rejected knows why.
const (
	cancelledReason = "cancelled before the switch finished"
	replacedReason  = "replaced by a later choice"
)

// Phases of a queued switch that its operation does not have.
const (
	phaseQueued    = "queued"
	phaseSwitching = "switching"
	phaseFailed    = "failed"
	phaseCancelled = "cancelled"
)

// maxEnded is how many ended choices a conversation keeps behind the newest one.
const maxEnded = 8

// ErrQueuedSwitchUnknown: the conversation has no queued switch under this operation.
var ErrQueuedSwitchUnknown = errors.New("no such queued switch")

// ErrQueuedSwitchReplaced: a later choice took its place, so there is nothing of it left to cancel.
var ErrQueuedSwitchReplaced = i18n.Err("assistant-conversation_segments.switch_replaced")

// ErrQueuedSwitchDone: the switch activated, so it can no longer be cancelled.
var ErrQueuedSwitchDone = i18n.Err("assistant-conversation_segments.switch_already_done")

// queuedSwitchView is what the apps show of a conversation's queued switch (GET .../segments, queued_switch).
type queuedSwitchView struct {
	OperationID string    `json:"operation_id"`
	Phase       string    `json:"phase"`
	MachineID   string    `json:"machine_id"`
	Launcher    string    `json:"launcher"`
	Runtime     string    `json:"runtime,omitempty"`
	Channel     string    `json:"channel,omitempty"`
	Model       string    `json:"model,omitempty"`
	Effort      string    `json:"effort,omitempty"`
	Error       string    `json:"error,omitempty"`
	At          time.Time `json:"at"`
}

func (item *ConversationSwitchItem) withdraw(code, reason string) {
	item.Outcome, item.Phase, item.Code, item.Reason = Refused, "rejected", code, reason
}

func (item ConversationSwitchItem) withdrawn() bool {
	return item.Outcome == Refused && (item.Code == codeCancelled || item.Code == codeReplaced)
}

// receipt projects a saved item that has no operation of its own yet.
func (item ConversationSwitchItem) receipt() Receipt {
	r := Receipt{id: item.OperationID, epoch: item.ExpectedEpoch, phase: phaseQueued}
	switch item.Outcome {
	case Switching:
		r.phase = cmp.Or(item.Phase, "preparing")
	case Switched:
		r.phase = "accepted"
	case Refused:
		r.phase, r.reason = "rejected", item.Reason
	}
	return r
}

// userQueued finds the newest person's switch match accepts, with its batch.
func (s ConversationSwitchState) userQueued(match func(ConversationSwitchItem) bool) (*ConversationSwitchBatch, *ConversationSwitchItem) {
	for i := len(s.Batches) - 1; i >= 0; i-- {
		b := &s.Batches[i]
		if b.UserQueued && len(b.Items) == 1 && match(b.Items[0]) {
			return b, &b.Items[0]
		}
	}
	return nil, nil
}

func (c *Component) isFor(item ConversationSwitchItem, machine, id string) bool {
	return item.ConversationID == id && c.sameMachine(item.Machine, machine)
}

func (c *Component) waiting(state ConversationSwitchState, machine, id string) (*ConversationSwitchBatch, *ConversationSwitchItem) {
	return state.userQueued(func(item ConversationSwitchItem) bool { return item.pending() && c.isFor(item, machine, id) })
}

// othersWait says a switch other than operation over waits for conversation id in the book.
func (c *Component) othersWait(state ConversationSwitchState, machine, id, over string) bool {
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.pending() && c.isFor(item, machine, id) && (over == "" || item.OperationID != over) {
				return true
			}
		}
	}
	return false
}

// reported: the row is what the conversation's computer says of it now, working or not. After a restart or a lost link the row is missing, a
// stand-in or unknown, and its turn may still run.
func reported(row proto.Session, known bool) bool {
	if !known || row.LogicalPlaceholder {
		return false
	}
	switch row.Status {
	case proto.StatusUnknown, "":
		return false
	}
	return true
}

// reportedNow says the conversation's computer reports it, for a switch p that may begin at once.
func (c *Component) reportedNow(ctx context.Context, switches ConversationSwitch, machine, id string, p LogicalSwitchRequest) bool {
	row, known := c.host.Session(ctx, machine, id)
	if !reported(row, known) {
		return false
	}
	now, err := switches.Inspect(ctx, OperationKey{ref: assistantwire.SessionRef{MachineID: machine, SessionID: id}, id: p.OperationID, epoch: p.ExpectedEpoch}, row)
	return err != nil || !now.unreported // Begin says better what is wrong
}

// Codes of a person's queued switch whose words are chosen for each reader; the item keeps them in the owner's language.
const (
	codeOffline     = "switch_computer_offline"
	codeOvertaken   = "switch_overtaken"
	codeUnavailable = "unavailable"
)

func (item *ConversationSwitchItem) because(ctx context.Context, h Host, code string) {
	item.Code, item.Reason = code, h.Refusal(ctx, code).Error()
}

// words is why item waits or ended, for ctx's reader.
func (item ConversationSwitchItem) words(ctx context.Context, h Host) string {
	switch item.Code {
	case codeOffline, codeOvertaken, codeUnavailable:
		return h.Refusal(ctx, item.Code).Error()
	}
	return item.Reason
}

// waitForRow keeps item until its conversation's computer reports it again, unless the conversation is gone.
func (c *Component) waitForRow(ctx context.Context, switches ConversationSwitch, item *ConversationSwitchItem, known bool) bool {
	if known {
		return false
	}
	_, err := switches.Inspect(ctx, item.operation(), offlineRow(item.operation().ref, item.Before))
	if goneFor(err) {
		item.Outcome, item.Phase = Refused, "rejected"
		item.because(ctx, c.host, codeUnavailable)
		return true
	}
	return false
}

// goneFor says err is about a conversation that will not come back.
func goneFor(err error) bool {
	var refusal interface{ RefusalCode() string }
	return errors.Is(err, db.ErrConversationDeleted) || errors.Is(err, errUnavailable) || errors.As(err, &refusal) && refusal.RefusalCode() == "private_segment"
}

// queuedPatience is how long a queued switch tries a computer that is out of reach before it gives up: a computer that
// restarts, or a link that drops as the turn ends, is no failure.
var queuedPatience = 5 * time.Minute

func (c *Component) waitForComputer(ctx context.Context, item *ConversationSwitchItem, now time.Time) bool {
	switch {
	case item.AwaySince == nil:
		item.AwaySince = new(now.UTC())
		item.because(ctx, c.host, codeOffline)
		return true
	case now.Sub(*item.AwaySince) < queuedPatience:
		return false
	}
	item.Outcome, item.Phase = Refused, "rejected"
	item.because(ctx, c.host, codeOffline)
	return true
}

func byOperation(id, operation string) func(ConversationSwitchItem) bool {
	return func(item ConversationSwitchItem) bool {
		return item.ConversationID == id && item.OperationID == operation
	}
}

// retryBusy runs step again while another writer holds what it needs, for a moment.
func (c *Component) retryBusy(ctx context.Context, step func() (Receipt, error)) (Receipt, error) {
	for try := range 8 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return Receipt{}, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		if r, err := step(); !errors.Is(err, db.ErrConversationSwitchBusy) {
			return r, err
		}
	}
	return Receipt{}, c.host.Refusal(ctx, "busy")
}

// Queue switches conversation id at once when it is settled, as Begin does, and otherwise saves p to run when its
// current work ends. The last choice wins: a switch still waiting is replaced in the same write.
func (c *Component) Queue(ctx context.Context, machine, id string, p LogicalSwitchRequest) (Receipt, error) {
	switches := c.host.ConversationSwitch()
	if switches == nil || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch < 1 || p.FreshSegment {
		return Receipt{}, c.host.Refusal(ctx, "unavailable")
	}
	r, err := c.retryBusy(ctx, func() (Receipt, error) { return c.queueOnce(ctx, switches, machine, id, p) })
	if err == nil {
		c.host.LogicalChanged()
		c.host.HistoryWake()
	}
	return r, err
}

func (c *Component) queueOnce(ctx context.Context, switches ConversationSwitch, machine, id string, p LogicalSwitchRequest) (Receipt, error) {
	state, _, err := c.Load(ctx)
	if err != nil {
		return Receipt{}, err
	}
	if _, saved := state.userQueued(byOperation(id, p.OperationID)); saved != nil {
		return saved.receipt(), nil // a retry after a lost answer
	}
	priorBatch, prior := c.waiting(state, machine, id)
	if prior == nil {
		// Only a conversation its computer reports can be known to be settled.
		if c.reportedNow(ctx, switches, machine, id, p) && switches.AtRest(ctx, machine, id) {
			if r, err := switches.Begin(ctx, machine, id, p); !conversationSwitchBusyError(err) && !errors.Is(err, db.ErrConversationSwitchBusy) {
				return r, err
			}
		}
	}
	root, p, err := switches.Admit(ctx, machine, id, p)
	if err != nil {
		return Receipt{}, err
	}
	row, known := c.host.Session(ctx, root, id)
	if !known {
		return Receipt{}, c.host.Refusal(ctx, "unavailable")
	}
	item := ConversationSwitchItem{Machine: root, ConversationID: id, ExpectedEpoch: p.ExpectedEpoch, OperationID: p.OperationID, Outcome: Queued,
		Target: models.ConversationExecution{Machine: p.MachineID, Runtime: p.Runtime, Channel: p.Channel, Launcher: p.Launcher,
			Model: p.Model, Effort: p.Effort, PermissionMode: p.PermissionMode}}
	var replaced itemStep
	if prior != nil {
		// A pass that is starting the earlier choice finishes first, so its operation shows in what is inspected here. One
		// that comes later reads this write.
		if !c.conversationSwitches.tryStart(prior.OperationID) {
			return Receipt{}, db.ErrConversationSwitchBusy
		}
		defer c.conversationSwitches.finishStart(prior.OperationID)
		replaced = prior.step(priorBatch.ID)
	}
	source, err := switches.Inspect(ctx, item.operation(), row)
	if err != nil {
		return Receipt{}, err
	}
	if source.epoch != p.ExpectedEpoch {
		return Receipt{}, db.ErrConversationEpoch
	}
	// An activated switch that waits for its first message (a usage-limit backup) gives way: this one keeps that message
	// back. One still on its way does not, unless it is the choice this one replaces.
	over := ""
	if source.pending.phase == "active" && (prior == nil || prior.OperationID != source.pending.id) {
		over = source.pending.id
	}
	if source.pending.id != "" && over == "" && (prior == nil || !source.canCancel(prior.operation())) || prior == nil && c.othersWait(state, root, id, over) {
		return Receipt{}, c.host.Refusal(ctx, ReasonPendingSwitch)
	}
	item.Before, item.PickRevision, item.PickedAt = source.execution, new(source.pick.Revision), source.pickedAt
	batch := ConversationSwitchBatch{ID: randomHex(16), CreatedAt: time.Now().UTC(), UserQueued: true, Items: []ConversationSwitchItem{item}}
	err = c.update(ctx, &state, func(current *ConversationSwitchState) (bool, error) {
		nowBatch, now := c.waiting(*current, root, id)
		if (now == nil) != (prior == nil) || now != nil && now.step(nowBatch.ID) != replaced || now == nil && c.othersWait(*current, root, id, over) {
			return false, db.ErrConversationSwitchBusy
		}
		if now != nil {
			now.withdraw(codeReplaced, replacedReason)
			now.Version++
		}
		// A conversation keeps its last choices, so that an old request coming again is no new choice.
		seq, failed := c.lastQueued(*current, root, id)
		batch.Items[0].Seq, batch.Items[0].FailedThrough = seq+1, failed
		current.Batches = slices.DeleteFunc(current.Batches, func(b ConversationSwitchBatch) bool {
			return b.UserQueued && len(b.Items) == 1 && c.isFor(b.Items[0], root, id) && b.Items[0].Seq+maxEnded <= seq
		})
		current.Batches = append(current.Batches, batch)
		return true, nil
	})
	return item.receipt(), err // saved: the next pass, which Queue wakes, goes on
}

// overtakeReplaced makes way for item when the switch under way is an earlier choice it replaced after that one had
// started. The replacement is saved first, so a restart between the two still ends here. An earlier choice that activated
// in the meantime holds an unused connection, which item takes over from its epoch. With stop the pass leaves item for the
// next one: source no longer says how the conversation stands. changed says item has to be saved.
func (c *Component) overtakeReplaced(ctx context.Context, switches ConversationSwitch, state ConversationSwitchState, item *ConversationSwitchItem, source SwitchSnapshot) (stop, changed bool) {
	_, old := state.userQueued(func(o ConversationSwitchItem) bool {
		return o.OperationID == source.pending.id && o.Code == codeReplaced && c.isFor(o, item.Machine, item.ConversationID)
	})
	if old == nil {
		return false, false
	}
	if source.pending.phase != "active" {
		if _, err := switches.CancelBeforeActivation(ctx, old.operation(), replacedReason); err != nil {
			c.host.Logf("queued switch %s: cancel the one it replaced: %v", item.OperationID, err)
		}
		c.host.HistoryWake() // cancelled, or it activated just now: look again at once
		return true, false
	}
	if item.ExpectedEpoch == source.epoch {
		return false, false
	}
	item.ExpectedEpoch, item.Before, item.PickRevision, item.PickedAt = source.epoch, source.execution, new(source.pick.Revision), source.pickedAt
	return true, true
}

// cancelOperation cancels a started operation that has not activated. A lock held for a moment is tried again.
func (c *Component) cancelOperation(ctx context.Context, switches ConversationSwitch, key OperationKey, reason string) error {
	_, err := c.retryBusy(ctx, func() (Receipt, error) {
		r, err := switches.CancelBeforeActivation(ctx, key, reason)
		switch {
		case err != nil:
			return r, err
		case r.phase == "":
			return r, db.ErrConversationSwitchBusy
		case r.phase != "accepted":
			return r, ErrQueuedSwitchDone
		}
		return r, nil
	})
	return err
}

func (c *Component) endQueued(ctx context.Context, operation, code, reason string) error {
	var state ConversationSwitchState
	return c.update(ctx, &state, func(current *ConversationSwitchState) (bool, error) {
		_, item := current.userQueued(func(item ConversationSwitchItem) bool { return item.OperationID == operation && item.pending() })
		if item == nil {
			return false, nil
		}
		item.withdraw(code, reason)
		item.Version++
		return true, nil
	})
}

// CancelQueued withdraws a queued switch that has not activated, or dismisses one that failed.
func (c *Component) CancelQueued(ctx context.Context, id, operation string) (Receipt, error) {
	switches := c.host.ConversationSwitch()
	if switches == nil {
		return Receipt{}, c.host.Refusal(ctx, "unavailable")
	}
	r, err := c.retryBusy(ctx, func() (Receipt, error) { return c.cancelOnce(ctx, switches, id, operation) })
	if err == nil {
		c.host.LogicalChanged()
		c.host.HistoryWake() // messages kept for the switch go to the current connection now
	}
	return r, err
}

func (c *Component) cancelOnce(ctx context.Context, switches ConversationSwitch, id, operation string) (Receipt, error) {
	state, _, err := c.Load(ctx)
	if err != nil {
		return Receipt{}, err
	}
	batch, item := state.userQueued(byOperation(id, operation))
	if item == nil {
		return Receipt{}, ErrQueuedSwitchUnknown
	}
	done := Receipt{id: operation, epoch: item.ExpectedEpoch, phase: phaseCancelled}
	switch {
	case item.Outcome == Refused && item.Code == codeReplaced:
		return Receipt{}, ErrQueuedSwitchReplaced
	case item.withdrawn():
		return done, nil
	case item.Outcome == Switched:
		return Receipt{}, ErrQueuedSwitchDone
	case item.Outcome != Refused:
		if !c.conversationSwitches.tryStart(operation) {
			return Receipt{}, db.ErrConversationSwitchBusy
		}
		defer c.conversationSwitches.finishStart(operation)
		// The operation can be durable before the book says so.
		r, err := switches.Observe(ctx, item.operation())
		if err != nil {
			return Receipt{}, err
		}
		if r.phase == "active" || r.phase == "accepted" {
			return Receipt{}, ErrQueuedSwitchDone
		}
		if r.phase != "" && r.phase != "rejected" {
			if err := c.cancelOperation(ctx, switches, item.operation(), cancelledReason); err != nil {
				return Receipt{}, err
			}
		}
	}
	step := item.step(batch.ID)
	err = c.update(ctx, &state, func(current *ConversationSwitchState) (bool, error) {
		b, now := current.userQueued(byOperation(id, operation))
		if now == nil {
			return false, nil
		}
		if now.step(b.ID) != step {
			return false, db.ErrConversationSwitchBusy
		}
		now.withdraw(codeCancelled, cancelledReason)
		now.Version++
		return true, nil
	})
	return done, err
}

// replaceQueued ends a waiting switch after the person chose another connection directly.
func (c *Component) replaceQueued(ctx context.Context, machine, id, operation string) {
	state, _, err := c.Load(ctx)
	if err != nil {
		c.host.Logf("queued switch of %s: read after a direct switch: %v", id, err)
		return
	}
	if _, item := c.waiting(state, machine, id); item != nil && item.OperationID != operation {
		_, err := c.retryBusy(ctx, func() (Receipt, error) {
			if !c.conversationSwitches.tryStart(item.OperationID) {
				return Receipt{}, db.ErrConversationSwitchBusy
			}
			defer c.conversationSwitches.finishStart(item.OperationID)
			return Receipt{}, c.endQueued(ctx, item.OperationID, codeReplaced, replacedReason)
		})
		if err != nil {
			// A pass can hold the guard for as long as a slow computer takes to answer. Its result no longer matches once this
			// is saved, and the messages must not stay held for a choice that was given up.
			err = c.endQueued(ctx, item.OperationID, codeReplaced, replacedReason)
		}
		if err != nil {
			c.host.Logf("queued switch %s: replace: %v", item.OperationID, err)
		}
	}
}

// stillWaiting reads the book again right before an item starts: a cancel or a later choice may have been saved since
// this pass read it.
func (c *Component) stillWaiting(ctx context.Context, batch string, item ConversationSwitchItem) bool {
	state, _, err := c.Load(ctx)
	if err != nil {
		return false
	}
	b := state.batch(batch)
	return b != nil && len(b.Items) == 1 && b.Items[0].step(b.ID) == item.step(batch)
}

// settleQueued finishes a person's switch that this pass ended. A failure first sets aside every message kept for it,
// so none can reach the earlier connection by itself. It reports false when that could not be saved; the item then stays
// pending, which keeps the messages held, and the next pass tries again.
//
// The caller holds the item's start guard until the outcome is saved, and before is the item as this pass read it: a
// cancel or a later choice that got in first keeps its messages.
func (c *Component) settleQueued(ctx context.Context, switches ConversationSwitch, batch string, before ConversationSwitchItem, item *ConversationSwitchItem) bool {
	ctx = i18n.With(ctx, c.host.Lang(ctx))
	if item.Outcome != Refused {
		return true
	}
	switch item.Reason {
	case cancelledReason:
		item.Code = codeCancelled
	case replacedReason:
		item.Code = codeReplaced
	case errChanged.Error(), db.ErrConversationEpoch.Error():
		item.because(ctx, c.host, codeOvertaken)
	}
	if item.withdrawn() {
		return true
	}
	if !c.stillWaiting(ctx, batch, before) {
		return false
	}
	item.EndedEpoch = item.ExpectedEpoch
	key := item.operation()
	if now, err := switches.Inspect(ctx, key, offlineRow(key.ref, item.Before)); err == nil {
		item.EndedEpoch = now.epoch // a refused first message takes the conversation back at a later epoch
	} else if !goneFor(err) {
		c.host.Logf("queued switch %s: which epoch it ended in: %v", item.OperationID, err)
		return false // with the wrong one the failure would not be shown
	}
	if err := switches.Withhold(ctx, item.operation(), item.request(), item.Reason); err != nil {
		c.host.Logf("queued switch %s: set its messages aside: %v", item.OperationID, err)
		return false
	}
	item.FailedThrough = max(item.FailedThrough, item.Seq) // saved with the outcome, and it outlives the notice
	return true
}

func (item ConversationSwitchItem) request() LogicalSwitchRequest {
	t := item.Target
	return LogicalSwitchRequest{OperationID: item.OperationID, ExpectedEpoch: item.ExpectedEpoch, MachineID: t.Machine,
		Runtime: t.Runtime, Channel: t.Channel, Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, PermissionMode: t.PermissionMode}
}

// Hold is the queued switch a message of the owner waits for: its operation, and its place among the conversation's
// queued switches. Only what the person typed carries one: any other message is for the conversation, whatever it runs on.
//
// A send notes its Hold before it writes the message, so the message can reach the queue after the switch failed and its
// other messages were set aside, and even after the failure was put away or another switch was queued. FailedThrough
// decides then, so it is one number for each conversation and not a list of what failed: a choice that is replaced ends
// as the choice after it does, and a later failure sets aside every message of the owner still queued for one.
type Hold struct {
	operation string
	seq       uint64
}

// holdWire is a Hold as the book and a queued message keep it.
type holdWire struct {
	Operation string `json:"operation"`
	Seq       uint64 `json:"seq"`
}

// lastQueued is the place of conversation id's newest queued switch, and the last one that failed.
func (c *Component) lastQueued(state ConversationSwitchState, machine, id string) (seq, failed uint64) {
	for _, b := range state.Batches {
		if b.UserQueued && len(b.Items) == 1 && c.isFor(b.Items[0], machine, id) {
			seq, failed = max(seq, b.Items[0].Seq), max(failed, b.Items[0].FailedThrough)
		}
	}
	return seq, failed
}

// sentIntent is a message its owner sent while a queued switch of the conversation waited. The message can be refused as
// busy and kept, or come again from its app, long after that switch ended and over a restart: it is still for the choice
// of then. With no switch waiting it is for the connection the conversation has, which a failed switch leaves as it is,
// so nothing is noted.
type sentIntent struct {
	Machine string   `json:"machine"`
	Message string   `json:"message"`
	Hold    holdWire `json:"hold"`
}

// maxIntents bounds what one conversation's Sends holds. A message leaves it once the conversation's queue has it,
// which never takes the same one twice, so only messages that got nowhere add up. None makes way for its age: an app can
// send one again after any time. When it is full, a message sent while a switch waits is refused.
const maxIntents = 64

var errManyIntents = errors.New("too many messages wait for the conversation's switches")

type inputOwners interface {
	ConversationInputOwners(ctx context.Context, session, id string) ([]string, error)
}

// intent is what Intend noted for message msg of conversation id.
func (c *Component) intent(state ConversationSwitchState, machine, id, msg string) (Hold, bool) {
	for _, i := range state.Sends[id] {
		if msg != "" && i.Message == msg && c.sameMachine(i.Machine, machine) {
			return Hold{i.Hold.Operation, i.Hold.Seq}, true
		}
	}
	return Hold{}, false
}

// Intend notes the owner's message msg to conversation id when the manager first hears of it, before anything is sent
// or kept. What is noted stays, however often the message comes again. One that cannot be noted is refused as busy.
func (c *Component) Intend(ctx context.Context, machine, id, msg string) error {
	if err := c.intend(ctx, machine, id, msg); err != nil {
		c.host.Logf("message %s to %s is not taken, its connection could not be noted: %v", textfmt.Short(msg), textfmt.Short(id), err)
		return c.host.Refusal(ctx, "busy")
	}
	return nil
}

// IntendParams is Intend for a send's params. Only what a person sent is noted.
func (c *Component) IntendParams(ctx context.Context, machine, id string, params map[string]any, owner bool) error {
	msg, _ := params["client_msg_id"].(string)
	if !owner {
		return nil
	}
	return c.Intend(ctx, machine, id, msg)
}

func (c *Component) intend(ctx context.Context, machine, id, msg string) error {
	if msg == "" || c.host.ConversationSwitch() == nil {
		return nil
	}
	state, _, err := c.Load(ctx)
	if err != nil {
		return err
	}
	_, item := c.waiting(state, machine, id)
	if _, noted := c.intent(state, machine, id, msg); noted || item == nil {
		return nil
	}
	queued := map[string]bool{}
	if store, ok := c.host.Store().(inputOwners); ok {
		for _, i := range state.Sends[id] {
			owners, err := store.ConversationInputOwners(ctx, id, i.Message)
			if err != nil {
				return err
			}
			queued[i.Message] = slices.ContainsFunc(owners, func(m string) bool { return c.sameMachine(m, i.Machine) })
		}
	}
	return c.update(ctx, &state, func(current *ConversationSwitchState) (bool, error) {
		if _, noted := c.intent(*current, machine, id, msg); noted {
			return false, nil
		}
		sends := slices.DeleteFunc(slices.Clone(current.Sends[id]), func(i sentIntent) bool { return queued[i.Message] })
		if len(sends) >= maxIntents {
			return false, errManyIntents
		}
		if current.Sends == nil {
			current.Sends = map[string][]sentIntent{}
		}
		current.Sends[id] = append(sends, sentIntent{Machine: item.Machine, Message: msg, Hold: holdWire{item.OperationID, item.Seq}})
		return true, nil
	})
}

// HoldOf is what Intend noted for message msg of conversation id, or none. Only a send has one.
func (c *Component) HoldOf(ctx context.Context, machine, id, msg string, send bool) (Hold, error) {
	if !send || msg == "" || c.host.ConversationSwitch() == nil {
		return Hold{}, nil
	}
	state, _, err := c.Load(ctx)
	hold, _ := c.intent(state, machine, id, msg)
	return hold, err
}

// HoldRetry has the owner's retry of an unsent message, made with the context it returns, keep to the queued switch of
// now: with one waiting the message waits for that one, whatever it waited for before. With a book that cannot be read
// nobody can say so, and the message ends as unsent again.
func (c *Component) HoldRetry(ctx context.Context, id string) context.Context {
	state, _, err := c.Load(ctx)
	hold := Hold{operation: "unknown"}
	if err == nil {
		hold = Hold{}
		if _, item := state.userQueued(func(item ConversationSwitchItem) bool { return item.pending() && item.ConversationID == id }); item != nil {
			hold = Hold{item.OperationID, item.Seq}
		}
	}
	return db.WithConversationInputHold(ctx, hold.mark())
}

// mark is what db stores of h with a message, nil for none.
func (h Hold) mark() json.RawMessage {
	if h.operation == "" {
		return nil
	}
	raw, _ := json.Marshal(holdWire{h.operation, h.seq})
	return raw
}

// HoldsInput says messages to conversation id wait for a queued switch. They go in as usual when none is waiting, or
// when it activated its connection, which then takes them.
func (c *Component) HoldsInput(ctx context.Context, machine, id string) (bool, error) {
	state, _, err := c.Load(ctx)
	if err != nil {
		return false, err
	}
	_, item := c.waiting(state, machine, id)
	if item == nil {
		return false, nil
	}
	switches := c.host.ConversationSwitch()
	if switches == nil {
		return true, nil
	}
	r, err := switches.Observe(ctx, item.operation())
	return err != nil || r.phase != "active" && r.phase != "accepted", err
}

// RefuseHeld refuses another agent's message as busy while messages to conversation id wait for a queued switch: its
// sender tries again, and finds the connection the person chose.
func (c *Component) RefuseHeld(ctx context.Context, machine, id string, agents bool) error {
	if !agents {
		return nil
	}
	waits, err := c.HoldsInput(ctx, machine, id)
	if err == nil && waits {
		return c.host.Refusal(ctx, "busy")
	}
	return err
}

// Queues says the send of params goes into the conversation's queue rather than to its computer: it does so already, a
// queued switch waits, or the one that hold names failed, and the queue then sets it aside (withholdLate). msg is the
// owner's message, "" for any other.
func (c *Component) Queues(ctx context.Context, machine, id string, hold Hold, msg string, params map[string]any, already bool) (bool, error) {
	if interject, _ := params["interject_background"].(bool); already || interject && msg == "" { // a relay read in the running turn starts none
		return already, nil
	}
	if waits, err := c.HoldsInput(ctx, machine, id); err != nil || waits {
		return waits, err
	}
	return c.FailedFor(ctx, machine, id, hold)
}

// FailedFor says a message of conversation id that waited for hold must not go in by itself: that switch failed, or
// nothing says how it ended.
func (c *Component) FailedFor(ctx context.Context, machine, id string, hold Hold) (bool, error) {
	if hold.operation == "" {
		return false, nil
	}
	state, _, err := c.Load(ctx)
	if err != nil {
		return false, err
	}
	seq, failed := c.lastQueued(state, machine, id)
	return hold.seq == 0 || hold.seq > seq || hold.seq <= failed, nil
}

// OwnsQueued says operation is a person's queued switch.
func (c *Component) OwnsQueued(ctx context.Context, operation string) bool {
	state, _, err := c.Load(ctx)
	if err != nil {
		return false
	}
	_, item := state.userQueued(func(item ConversationSwitchItem) bool { return item.OperationID == operation })
	return item != nil
}

// AddQueuedSwitch puts the queued switch the apps show for conversation id at epoch, if there is one, into view.
func (c *Component) AddQueuedSwitch(ctx context.Context, view map[string]any, machine, id string, epoch int64) error {
	waiting, err := c.QueuedSwitch(ctx, machine, id, epoch)
	if waiting != nil {
		view["queued_switch"] = waiting
	}
	return err
}

// QueuedSwitch is the queued switch the apps show for conversation id at epoch, or nil.
func (c *Component) QueuedSwitch(ctx context.Context, machine, id string, epoch int64) (*queuedSwitchView, error) {
	state, _, err := c.Load(ctx)
	if err != nil {
		return nil, err
	}
	batch, item := state.userQueued(func(item ConversationSwitchItem) bool { return c.isFor(item, machine, id) })
	if item == nil || item.withdrawn() || item.Outcome == Switched || epoch > max(item.ExpectedEpoch, item.EndedEpoch) {
		return nil, nil
	}
	t := item.Target
	v := &queuedSwitchView{OperationID: item.OperationID, Phase: phaseQueued, Error: item.words(ctx, c.host), MachineID: t.Machine, Launcher: t.Launcher, Runtime: t.Runtime,
		Channel: t.Channel, Model: t.Model, Effort: t.Effort, At: batch.CreatedAt}
	switch item.Outcome {
	case Switching:
		v.Phase = phaseSwitching
	case Refused:
		v.Phase = phaseFailed
	}
	return v, nil
}

// observe is an operation's receipt, or the book's while a queued switch has none.
func (c *Component) observe(ctx context.Context, switches ConversationSwitch, k OperationKey) (Receipt, error) {
	r, err := switches.Observe(ctx, k)
	if err != nil || r.phase != "" {
		return r, err
	}
	state, _, err := c.Load(ctx)
	if err != nil {
		return Receipt{}, err
	}
	if _, item := state.userQueued(byOperation(k.ref.SessionID, k.id)); item != nil {
		r := item.receipt()
		if r.reason != "" {
			r.reason = item.words(ctx, c.host)
		}
		return r, nil
	}
	return Receipt{}, nil
}

// Keep marks a queued input's payload, made without err, with the switch it waits for.
func (h Hold) Keep(payload json.RawMessage, err error) (json.RawMessage, error) {
	if err != nil || h.operation == "" {
		return payload, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, err
	}
	doc[db.ConversationInputAfterSwitch] = h.mark()
	return json.Marshal(doc)
}

// KeptForSwitch is the switch a claimed input waited for, or none. A mark it cannot read still names one.
func KeptForSwitch(payload json.RawMessage) Hold {
	var doc map[string]json.RawMessage
	if json.Unmarshal(payload, &doc) != nil || len(doc[db.ConversationInputAfterSwitch]) == 0 {
		return Hold{}
	}
	var hold holdWire
	if json.Unmarshal(doc[db.ConversationInputAfterSwitch], &hold) != nil || hold.Operation == "" {
		return Hold{operation: "unknown"}
	}
	return Hold{hold.Operation, hold.Seq}
}

// cancelledView is the answer of a cancel.
type cancelledView struct {
	OperationID string `json:"operation_id"`
	Phase       string `json:"phase"`
}
