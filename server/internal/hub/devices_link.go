package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The computers are the manager's (docs/server/machines.md "Who connects to computers", devicewire). The carrier
// configured by devices_owner, or the Assistant by default, connects the computers without an explicit manager.
// The hub hands it hub.json's machines as defaults (the hello's devices section, devices.config when they change),
// relays the apps' calls and streams to it (busNode: devices.call, devices.notify), and keeps what it reports
// (devices.state, devices.event) to show the apps and drive its own features. It never dials or accepts a computer;
// a Persona Link that dials the hub's address is relayed to the manager as it is (devices_relay.go).

// errManagerOffline: the manager that carries the machine is not connected; an app's call is answered 503
// assistant_offline. It counts as offline (apierr.ErrOffline) for the code that only asks that.
var errManagerOffline error = managerOfflineError{}

type nodeRequestState struct {
	mu       sync.Mutex
	Reqs     map[string]context.CancelFunc
	ReqEnded map[string]time.Time
}

func (h *Hub) nodeRequestState(key string) (pending, ended bool) {
	h.nodeRequests.mu.Lock()
	defer h.nodeRequests.mu.Unlock()
	_, pending = h.nodeRequests.Reqs[key]
	_, ended = h.nodeRequests.ReqEnded[key]
	return pending, ended
}

type managerOfflineError struct{}

func (managerOfflineError) Error() string        { return errAssistantOffline.Error() }
func (managerOfflineError) Is(target error) bool { return target == apierr.ErrOffline }

// devicesState is the hub's side of the manager's machines.

func init() {
	handleBusEvent(devicewire.EventState, func(h *Hub, c *busConn, params json.RawMessage) {
		var st devicewire.States
		if err := json.Unmarshal(params, &st); err != nil {
			h.logf("bus: [%s] %s: %v", c.ident.ID, devicewire.EventState, err)
			return
		}
		if h.busCurrent(c) {
			h.reg().ApplyDeviceReport(c.managerID(), c.busEpoch.Load(), st, h)
		}
	})
	handleBusEvent(devicewire.EventNode, func(h *Hub, c *busConn, params json.RawMessage) {
		var ev devicewire.NodeEvent
		if json.Unmarshal(params, &ev) != nil || h.reg().OwnsMachine(c, ev.MachineID) != nil || h.isMachineRevoked(wireids.MachineID(ev.MachineID), "") {
			return // only its manager speaks for a machine's node (ownership.go)
		}
		m := h.reg().MachineByID(ev.MachineID)
		if m == nil {
			return
		}
		if mux := m.portStreams(); mux != nil && mux.Event(ev.Event, ev.Params) {
			return
		}
		m.onEvent(ev.Event, ev.Params)
	})
	handleTypedBus(devicewire.RequestMethod, devicewire.MethodRequest+": ", func(h *Hub, ctx context.Context, c *busConn, p devicewire.NodeCall) (json.RawMessage, error) {
		if err := h.reg().OwnsMachine(c, p.MachineID); err != nil {
			return nil, err
		}
		if h.isMachineRevoked(wireids.MachineID(p.MachineID), "") {
			return nil, &rpc.Error{Code: "machine_revoked", Message: "machine is revoked"}
		}
		m := h.reg().MachineByID(p.MachineID)
		if m == nil {
			return nil, &rpc.Error{Code: devicewire.CodeNoDevice, Message: fmt.Sprintf("no machine %q", p.MachineID)}
		}
		args := p.Params
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		ctx, done := h.requestScope(ctx, requestKey(c, p.Request))
		defer done()
		return deviceRequestReply(m.onRequest(ctx, p.Method, args))
	})
	handleBusEvent(devicewire.EventRequestEnd, func(h *Hub, c *busConn, params json.RawMessage) {
		var p devicewire.RequestEnd
		if json.Unmarshal(params, &p) != nil || p.Request == "" {
			return
		}
		// Its own requests only (the keys are its own); an end mark kept ahead of the request only for its own machine.
		h.requestEnded(requestKey(c, p.Request), h.reg().OwnsMachine(c, p.MachineID) == nil)
	})
	handleTypedBus(devicewire.ConnectedMethod, devicewire.MethodConnected+": ", func(h *Hub, ctx context.Context, c *busConn, p devicewire.Connected) (devicewire.ConnectedReply, error) {
		if err := h.reg().OwnsMachine(c, p.MachineID); err != nil {
			return devicewire.ConnectedReply{}, err
		}
		if h.isMachineRevoked(wireids.MachineID(p.MachineID), "") {
			return devicewire.ConnectedReply{}, &rpc.Error{Code: "machine_revoked", Message: "machine is revoked"}
		}
		m := h.reg().MachineByID(p.MachineID)
		if m == nil {
			return devicewire.ConnectedReply{}, &rpc.Error{Code: devicewire.CodeNoDevice, Message: fmt.Sprintf("no machine %q", p.MachineID)}
		}
		return h.machineConnected(ctx, m, p.ConnectedAt), nil
	})
	handleTypedBus(devicewire.RevokeAliasMethod, "", func(h *Hub, ctx context.Context, c *busConn, p devicewire.RevokeAliasRequest) (buswire.None, error) {
		if p.MachineID == "" || p.MachineUID == "" || h.reg().OwnsMachine(c, string(p.MachineID)) != nil {
			return buswire.None{}, nil
		}
		if h.trust.revocations.IsRevoked("", p.MachineUID) {
			_, _ = machineremove.RevokeMachine(ctx, revokePort{h}, p.MachineID, p.MachineUID, "revoked node uid alias", "hub", "uid-alias")
		}
		return buswire.None{}, nil
	})
	// A service machine's credential goes only to the manager that carries it (ownership.go).
	handleTypedBus(devicewire.ConnectorCredMethod, "", func(h *Hub, ctx context.Context, c *busConn, p devicewire.ConnectorCredRequest) (devicewire.ConnectorCred, error) {
		if err := h.reg().OwnsMachine(c, p.MachineID); err != nil {
			return devicewire.ConnectorCred{}, err
		}
		return h.connectorCred(ctx, p.MachineID)
	})
	handleTypedBus(devicewire.ConnectorPairedMethod, "", func(h *Hub, ctx context.Context, c *busConn, p devicewire.ConnectorCred) (buswire.None, error) {
		if err := h.reg().OwnsMachine(c, p.MachineID); err != nil {
			return buswire.None{}, err
		}
		return buswire.None{}, h.keepConnectorCred(ctx, p)
	})
}

// ---- the nodes' requests ----

func deviceRequestReply(result any, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	// Use the same encoder as the RPC peer, including its HTML escaping policy.
	raw, err := rpc.Marshal(result)
	if err != nil {
		return nil, &rpc.Error{Message: err.Error()}
	}
	return raw, nil
}

// requestScope is a node's request's context: the bus connection's, ended too when the manager says the node's
// connection is gone (devices.request_end), as a node's own connection ending ends what the hub does for it.
func (h *Hub) requestScope(ctx context.Context, key string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	if key == "" {
		return ctx, cancel
	}
	d := &h.nodeRequests
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ended := d.ReqEnded[key]; ended {
		delete(d.ReqEnded, key)
		cancel()
		return ctx, cancel
	}
	if d.Reqs == nil {
		d.Reqs = map[string]context.CancelFunc{}
	}
	d.Reqs[key] = cancel
	return ctx, func() {
		d.mu.Lock()
		delete(d.Reqs, key)
		d.mu.Unlock()
		cancel()
	}
}

// requestKey is manager c's request key: one manager's keys never name another's requests.
func requestKey(c *busConn, key string) string {
	if key == "" {
		return ""
	}
	return c.managerID() + "\x00" + key
}

// requestEnded: devices.request_end. A request that is not running yet is marked ended for when it comes, if mark.
func (h *Hub) requestEnded(key string, mark bool) {
	d := &h.nodeRequests
	d.mu.Lock()
	defer d.mu.Unlock()
	if cancel := d.Reqs[key]; cancel != nil {
		delete(d.Reqs, key)
		cancel()
		return
	}
	if !mark {
		return
	}
	now := time.Now()
	for k, at := range d.ReqEnded { // its request never came (it was answered, or the bus dropped): not kept long
		if now.Sub(at) > time.Minute {
			delete(d.ReqEnded, k)
		}
	}
	if d.ReqEnded == nil {
		d.ReqEnded = map[string]time.Time{}
	}
	d.ReqEnded[key] = now
}
