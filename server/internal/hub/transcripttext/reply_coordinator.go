package transcripttext

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReplySessionLookup uses the hub's assistant classification for this machine.
type ReplySessionLookup func(sessionID string) bool

type ReplyManagerCaller func(managerID string) ManagerCall
type ReplyOwnerFunc func(machineID, sessionID string) string
type ReplySubscribers func(machineID, sessionID string) bool
type ReplySender func(raw json.RawMessage)
type ReplyFrameBuilder func(sessionID string, item proto.Item) (json.RawMessage, error)

// ReplyCoordinator owns the pending-placeholder index for one machine and sends only changed items.
type ReplyCoordinator struct {
	assistant  ReplySessionLookup
	state      *ReplyPlaceholderState
	machineID  string
	managerID  ReplyOwnerFunc
	caller     ReplyManagerCaller
	subscribed ReplySubscribers
	nodeCall   NodeCall
	send       ReplySender
	frames     ReplyFrameBuilder
}

func NewReplyCoordinator(
	machineID string,
	assistant ReplySessionLookup,
	owner ReplyOwnerFunc,
	caller ReplyManagerCaller,
	subscribed ReplySubscribers,
	nodeCall NodeCall,
	send ReplySender,
	frames ReplyFrameBuilder,
) *ReplyCoordinator {
	return &ReplyCoordinator{
		assistant: assistant, state: NewReplyPlaceholderState(), machineID: machineID,
		managerID: owner, caller: caller, subscribed: subscribed,
		nodeCall: nodeCall, send: send, frames: frames,
	}
}

func (c *ReplyCoordinator) Record(sid string, items []proto.Item) {
	if c == nil || c.assistant == nil {
		return
	}
	if !c.assistant(sid) {
		return
	}
	c.state.Record(c.machineID, sid, items)
}

func (c *ReplyCoordinator) MarkLatest(ctx context.Context, sid string, items []proto.Item) []proto.Item {
	if c == nil || c.caller == nil || c.assistant == nil || len(items) == 0 {
		return items
	}
	if !c.assistant(sid) {
		return items
	}
	c.state.Record(c.machineID, sid, items)
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	marked, changed := MarkSettledChanged(callCtx, c.machineID, sid, items, c.caller(c.managerID(c.machineID, sid)))
	if changed {
		if id := c.state.LatestID(c.machineID, sid); id != "" {
			c.state.Remove(c.machineID, sid, id)
		}
	}
	return marked
}

func (c *ReplyCoordinator) MarkIncremental(
	ctx context.Context,
	sid string,
	items []proto.Item,
	pendingID string,
) []proto.Item {
	if c == nil || c.caller == nil || c.assistant == nil {
		return items
	}
	if !c.assistant(sid) {
		return items
	}
	c.state.Record(c.machineID, sid, items)
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return MarkIncremental(callCtx, c.state, c.machineID, sid, items, pendingID,
		c.caller(c.managerID(c.machineID, sid)),
		func(ctx context.Context, querySID string) {
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if err := c.nodeCall(ctx, "session.items", map[string]any{
				"session_id": querySID, "turns": 2, "lazy_images": true,
			}, &page); err != nil {
				return
			}
			c.Record(querySID, page.Items)
		})
}

func (c *ReplyCoordinator) Refresh(ctx context.Context, sid, ownerID string) {
	if c == nil || c.caller == nil || c.send == nil || !c.subscribed(c.machineID, sid) {
		return
	}
	pending, ok := c.state.Latest(c.machineID, sid)
	if !ok || ownerID != "" && pending.owner.ID != ownerID {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	item, settled := MarkItemWithOwner(callCtx, c.machineID, sid, pending.item, pending.owner, c.caller(c.managerID(c.machineID, sid)))
	if !settled {
		return
	}
	c.state.Remove(c.machineID, sid, pending.item.ID)
	raw, err := c.frames(sid, item)
	if err != nil || len(raw) == 0 {
		return
	}
	c.send(raw)
}
