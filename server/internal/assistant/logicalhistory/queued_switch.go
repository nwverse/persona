package logicalhistory

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a person's queued switch asks of one conversation, apart from any other switch (convswitch/queued.go): whether it
// is settled, whether the target can take it, and what becomes of the messages kept for it when it fails.

// CurrentConnectionListed reports whether machine's present connection has told its sessions: the rows of an earlier one
// stay until then. True without a devices layer.
func (sw *Component) CurrentConnectionListed(machine string) bool {
	physical := sw.PhysicalDevices()
	if physical == nil {
		return true
	}
	if live, ok := physical.(CurrentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, known := physical.Summary(machine)
	if !known || !sum.Online {
		return false
	}
	shown, ok := physical.Shown(machine)
	return ok && shown.Listed && shown.Until.IsZero()
}

// unreported asks the devices layer, whose rows still say that they only stand in for a conversation no computer has
// listed. One whose connection was prepared but never used is known to do nothing.
func (sw *Component) unreported(ctx context.Context, machine, id string, c *db.LogicalConversation) bool {
	layer := sw.devices.DeviceLayer()
	if layer == nil {
		return false
	}
	var row proto.Session
	var ok bool
	var err error
	if d, logical := layer.(*LogicalDevices); logical {
		row, ok, err = d.ReadSession(machine, id, false)
	} else {
		row, ok = layer.Session(machine, id)
	}
	if err == nil && ok && !row.LogicalPlaceholder {
		return false
	}
	if c != nil {
		if a, ok := c.Active(); ok && sw.IsZeroTurnPreparedSegment(ctx, c, a) {
			return false
		}
	}
	return true
}

// AtRest leaves what is wrong with the conversation itself for the start to say.
func (sw *Component) AtRest(ctx context.Context, machine, id string) bool {
	machine, c, err := sw.SwitchSource(ctx, sw.switchStore(), machine, id)
	if err != nil {
		return true
	}
	if c != nil {
		a, ok := c.Active()
		if !ok || sw.IsZeroTurnPreparedSegment(ctx, c, a) {
			return true
		}
		machine, id = a.MachineID, a.SessionID
	}
	return sw.CurrentConnectionListed(machine) && !sw.segmentWorks(ctx, machine, id)
}

// checkTarget checks that p's computer and launcher can take conversation id, and fills its config directory.
func (sw *Component) checkTarget(ctx context.Context, machine, id string, p convswitch.LogicalSwitchRequest) (convswitch.LogicalSwitchRequest, error) {
	target, err := sw.models.LogicalTarget(ctx, p.MachineID, p.Launcher, "")
	if err != nil {
		return p, err
	}
	if health, bad := convswitch.UnusableForSwitchStart(ctx, sw.models.Models(), p.MachineID, p.Launcher); bad {
		return p, convswitch.UnhealthyTargetRefusal(ctx, sw.models.Models(), p.MachineID, p.Launcher, health)
	}
	p.ConfigDir, err = sw.models.Models().SwitchConfigDir(ctx, target.Engine, p.ConfigDir)
	if err != nil {
		return p, err
	}
	role, err := sw.LogicalRoleRequired(ctx, machine, id)
	if err != nil {
		return p, err
	}
	if (role || p.AllowOfflineSource) && !target.SupervisionPolicy {
		return p, sw.supervision.SupervisionRuntimeRefusal(ctx, p.MachineID)
	}
	return p, nil
}

// Admit adopts the conversation at once: a message sent while the switch waits then has a durable queue to wait in.
func (sw *Component) Admit(ctx context.Context, machine, id string, p convswitch.LogicalSwitchRequest) (string, convswitch.LogicalSwitchRequest, error) {
	if !sw.platform.SegmentsEnabled(ctx) {
		return "", p, sw.host.Refusal(ctx, "disabled")
	}
	machine, c, err := sw.SwitchSource(ctx, sw.switchStore(), machine, id)
	if err != nil {
		return "", p, err
	}
	if p, err = sw.specSwitchRequest(ctx, p); err != nil {
		return "", p, err
	}
	row, known := sw.host.Session(ctx, machine, id)
	if p.MachineID == "" || p.Launcher == "" || !known || !row.Assistant || row.PaneID != "" {
		return "", p, sw.host.Refusal(ctx, "unavailable")
	}
	if sw.supervision.IsConfirmedVisitor(ctx, machine, id) {
		return "", p, sw.host.Refusal(ctx, convswitch.ReasonVisitorSession)
	}
	if p, err = sw.checkTarget(ctx, machine, id, p); err != nil {
		return "", p, err
	}
	if c == nil {
		if _, err = sw.AdoptLogicalSwitchSource(ctx, sw.switchStore(), machine, id, row, known, false); err != nil {
			return "", p, err
		}
		sw.LogicalChanged()
	}
	return machine, p, nil
}

// Withhold ends the wait of the owner's messages kept for a queued switch that failed: each shows as not sent, with
// Retry. Any other message stays queued, for the connection the conversation has.
func (sw *Component) Withhold(ctx context.Context, k convswitch.OperationKey, p convswitch.LogicalSwitchRequest, reason string) error {
	m, id, operation, epoch := k.Address()
	if root, err := sw.SwitchMachine(ctx, m, id); err == nil {
		m = root
	}
	store, ok := sw.switchStore().(interface {
		WithholdConversationInputs(ctx context.Context, machine, session string) ([]string, error)
	})
	if !ok {
		return sw.host.Refusal(ctx, "unavailable")
	}
	kept, err := store.WithholdConversationInputs(ctx, m, id)
	if err != nil {
		return err
	}
	for _, msg := range kept {
		sw.LogicalInputFailed(ctx, sw.switchStore(), m, id, msg)
	}
	// A switch that began says itself why it was undone; one that never began has nobody else to say it.
	if op, err := sw.switchStore().ConversationSwitch(ctx, m, id, operation); err == nil && op == nil {
		if c, err := sw.switchStore().LogicalConversation(ctx, m, id); err == nil && c != nil && !c.Deleted {
			request, _ := json.Marshal(p)
			sw.LogicalSwitchRejectedNotice(ctx, c, &db.ConversationSwitch{OperationID: operation, ExpectedEpoch: epoch, Request: request}, reason)
		}
	}
	sw.LogicalChanged()
	sw.historyFeed.PublishSoon()
	return nil
}

// withholdLate ends the wait of a claimed input that reached the queue only after its switch had failed, however long
// after and whatever the person chose since: it was meant for that connection, and for no other. It reports whether it did.
func (sw *Component) withholdLate(ctx context.Context, c *db.LogicalConversation, input db.ConversationInput) (bool, error) {
	failed, err := sw.platform.Convswitch().FailedFor(ctx, c.MachineID, c.SessionID, convswitch.KeptForSwitch(input.Payload))
	if err != nil || !failed {
		return false, err
	}
	store, ok := sw.switchStore().(interface {
		ResolveClaimedConversationDelivery(ctx context.Context, machine, session string, epoch int64, input db.ConversationInput, operation, outcome string) error
	})
	if !ok {
		return false, sw.host.Refusal(ctx, "unavailable")
	}
	if err := store.ResolveClaimedConversationDelivery(ctx, c.MachineID, c.SessionID, c.Epoch, input, "", db.ConversationDeliverySwitchFailed); err != nil {
		return false, err
	}
	sw.LogicalInputFailed(ctx, sw.switchStore(), c.MachineID, c.SessionID, input.ClientMsgID)
	sw.historyFeed.HistoryWake()
	return true, nil
}
