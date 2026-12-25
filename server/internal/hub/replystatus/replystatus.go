//persona:layer library

// Package replystatus projects interrupted-reply placeholders without pulling whole tool turns.
package replystatus

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionLookup reads the assistant-session flag from the hub's machine list.
type SessionLookup func(sessionID string) (proto.Session, bool)

type ManagerCaller func(managerID string) transcripttext.ManagerCall
type OwnerFunc func(machineID, sessionID string) string
type Subscribers func(machineID, sessionID string) bool
type Sender func(raw json.RawMessage)

// Coordinator owns the pending-placeholder index for one machine and sends only changed items.
type Coordinator struct {
	state      *transcripttext.ReplyPlaceholderState
	machineID  string
	managerID  OwnerFunc
	caller     ManagerCaller
	subscribed Subscribers
	send       Sender
	nodeCall   NodeCall
	frames     FrameBuilder
}

type NodeCall func(ctx context.Context, method string, params any, out any) error
type FrameBuilder func(sid string, item proto.Item) (json.RawMessage, error)

func New(machineID string, owner OwnerFunc, caller ManagerCaller, subscribed Subscribers, nodeCall NodeCall, send Sender, frames FrameBuilder) *Coordinator {
	return &Coordinator{
		state: transcripttext.NewReplyPlaceholderState(), machineID: machineID,
		managerID: owner, caller: caller, subscribed: subscribed, nodeCall: nodeCall, send: send, frames: frames,
	}
}

func (c *Coordinator) Record(lookup SessionLookup, sid string, items []proto.Item) {
	if c == nil || lookup == nil {
		return
	}
	row, ok := lookup(sid)
	if !ok || !row.Assistant {
		return
	}
	c.state.Record(c.machineID, sid, items)
}

func (c *Coordinator) MarkLatest(ctx context.Context, lookup SessionLookup, sid string, items []proto.Item) []proto.Item {
	if c == nil || c.caller == nil || lookup == nil || len(items) == 0 {
		return items
	}
	row, ok := lookup(sid)
	if !ok || !row.Assistant {
		return items
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	marked, changed := transcripttext.MarkSettledChanged(callCtx, c.machineID, sid, items, c.caller(c.managerID(c.machineID, sid)))
	if changed {
		if id := c.state.LatestID(c.machineID, sid); id != "" {
			c.state.Remove(c.machineID, sid, id)
		}
	}
	return marked
}

func (c *Coordinator) MarkIncremental(ctx context.Context, lookup SessionLookup, sid string, items []proto.Item, pendingID string) []proto.Item {
	if c == nil || c.caller == nil || lookup == nil {
		return items
	}
	row, ok := lookup(sid)
	if !ok || !row.Assistant {
		return items
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return transcripttext.MarkIncremental(callCtx, c.state, c.machineID, sid, items, pendingID,
		c.caller(c.managerID(c.machineID, sid)),
		func(ctx context.Context, querySID, itemID string) (proto.Item, bool) {
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if err := c.nodeCall(ctx, "session.items", map[string]any{
				"session_id": querySID, "turns": 2, "lazy_images": true,
			}, &page); err != nil {
				return proto.Item{}, false
			}
			c.Record(lookup, querySID, page.Items)
			return c.state.Owner(c.machineID, querySID, itemID)
		})
}

func (c *Coordinator) Refresh(ctx context.Context, sid, ownerID string) {
	if c == nil || c.caller == nil || c.send == nil || !c.subscribed(c.machineID, sid) {
		return
	}
	pending, ok := c.state.Latest(c.machineID, sid)
	if !ok || ownerID != "" && pending.Owner.ID != ownerID {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	item, settled := transcripttext.MarkItemWithOwner(callCtx, c.machineID, sid, proto.Item{
		ID: pending.ItemID, Seq: pending.Seq, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}, pending.Owner, c.caller(c.managerID(c.machineID, sid)))
	if !settled {
		return
	}
	c.state.Remove(c.machineID, sid, pending.ItemID)
	raw, err := c.frames(sid, item)
	if err != nil || len(raw) == 0 {
		return
	}
	c.send(raw)
}
