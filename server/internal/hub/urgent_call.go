package hub

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Urgent calls (docs/assistant/urgent-call.md): a manager decides a matter may ring the owner's phone and asks the
// hub (call.ring); the hub only delivers the ring, a VoIP push to every phone that registered a PushKit token, and,
// when the manager says the computers ring too, to the computers that ring (urgent_call_web.go). The phone opens it,
// reports the call and asks the manager for the matter. The hub keeps no state about calls.

func init() {
	handleTypedBus(assistantwire.CallRingMethod, assistantwire.MethodCallRing+": ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.CallRingRequest) (assistantwire.CallRingResult, error) {
		if h.admin.dr.Quarantined() {
			return assistantwire.CallRingResult{}, &rpc.Error{Code: h.admin.dr.ErrorCode(), Message: "hub is in DR quarantine safe mode"}
		}
		if p.Call.ID == "" || p.Call.Title == "" {
			return assistantwire.CallRingResult{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: assistantwire.MethodCallRing + ": id and title are required"}
		}
		return h.ringCall(ctx, c.managerID(), p.Call), nil
	})
	// A manager's tools changed (urgent_call comes with its switch): asked for again, so the conversations it starts
	// from now on list them.
	handleBusEvent(assistantwire.EventToolsChanged, func(h *Hub, c *busConn, _ json.RawMessage) {
		id := c.managerID()
		if id != assistantwire.AssistantID {
			h.managerReconnected(id) // its tools are asked for when next needed
			return
		}
		go h.refreshAssistantTools()
	})
}

// refreshAssistantTools asks the assistant for its tools again and keeps them (assistantConnected does it on connect).
func (h *Hub) refreshAssistantTools() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := buswire.Call(ctx, h.managerCaller(assistantwire.AssistantID), assistantwire.ToolsMethod, assistantwire.SessionRef{})
	if err != nil {
		h.logf("assistant: tools: %v", err)
		return
	}
	a := &h.assistant
	a.toolsMu.Lock()
	a.tools = res.Tools
	a.toolsMu.Unlock()
}
