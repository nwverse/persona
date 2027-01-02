package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"slices"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Accept takes ownership of a connection accepted by the local socket owner.
func (rh *Host) Accept(ctx context.Context, c net.Conn) {
	rh.bgWG.Go(func() { rh.serveConn(ctx, c, "") })
}

// bridgePipe keeps the host end of an in-process bridge in the same
// shutdown group as accepted socket connections. A bridge can return
// while its peer is still reconciling sessions and notifying the manager.
func (rh *Host) bridgePipe(ctx context.Context, cancel context.CancelFunc) net.Conn {
	hostEnd, bridgeEnd := net.Pipe()
	rh.bgWG.Go(func() {
		defer cancel()
		rh.serveConn(ctx, hostEnd, "")
	})
	return bridgeEnd
}

// serveConn is serve for any stream: a socket connection, or a daemon's link (daemon: its id in daemons.json).
func (rh *Host) serveConn(ctx context.Context, c io.ReadWriteCloser, daemon string) {
	pid := 0
	sameUser := false
	if nc, ok := c.(net.Conn); ok {
		pid, _ = localrpc.PeerPID(nc) // 0 where the system does not tell
		sameUser = localrpc.SameUser(nc)
	}
	// This node or an ancestor of it is a relay, not the runtime's own process: the manager's egress proxy leads an
	// extension's sandbox here (extmgr/extension_sandbox.go), and the manager may run this node, so everything the node
	// runs would descend from it.
	if pid > 0 && slices.Contains(rh.nodeLineage(), pid) {
		pid = 0
	}
	rh.serveStream(ctx, c, daemon, pid, sameUser)
}

// serveStream runs one runtime's connection with its verified peer identity.
func (rh *Host) serveStream(ctx context.Context, c io.ReadWriteCloser, daemon string, pid int, sameUser bool) {
	ctx, cancel := context.WithCancel(hooks.WithNodeLife(ctx, rh.ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer c.Close()
	peer := rpc.New("r", c)
	runtimeextras.ApplyRuntimeLimits(peer, "runtime", rh.logger.Printf)
	peer.TrackReplies = true
	peer.Cancels = map[string]bool{"launchers.check": true, "session.start": true, "session.items": true, "session.item": true, "session.image": true, "session.close": true, "session.archive_guarded": true, "driver.invoke": true}
	var procID osproc.ProcIdentity
	if pid > 0 {
		procID = osproc.Identify(pid)
	}
	h := rh.reg.Open(runtimeowner.NewOpenConn(peer).WithDrop(cancel).WithDaemon(daemon).WithPID(pid).WithProcID(procID).WithProc(nodekit.NewRuntimeProcess(toolgate.Lineage(pid, procinfo.Parent))).WithSameUser(sameUser))
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return rh.Request(ctx, h, method, params)
	}
	peer.OnEvent = func(event string, params json.RawMessage) { rh.Event(h, event, params) }
	err := peer.Serve(ctx, c)
	released := rh.reg.Remove(h)
	if binding := rh.hub.Snapshot(); binding.Current() {
		binding.Value().flights.Invalidate(h)
		binding.Value().flights.Purge(h, math.MaxUint64)
	}
	peer.Close(err)
	cancel()
	rh.remoteBridge.DetachPeer(h.Peer())
	h.StopNotifying()
	rh.scheduleSessionGateRelease(h, procID, released)
	if id := h.ID(); id != "" {
		relaunched := rh.companions.Left(h)
		if relaunched && rh.autoCompanions { // its bridge brings it back: it is restarting, not away (runtime_away)
			rh.reg.ComesBack(id, h.Label())
		}
		runtimeextras.LogRuntime(rh.logger.Printf, "left", id, h.Serial(), "", err)
	}
	binding, book := rh.snapshot()
	clearedLive := rh.reg.ReconcileLive(book)
	if n := binding.Value(); n != nil && binding.Current() {
		for _, sid := range clearedLive {
			n.lists.PushLive(sid, nil)
		}
	}
	if n := rh.current(); n != nil {
		n.lists.NotifySessions()
		if rh.autoCompanions && n.peer != nil {
			_ = n.peer.Notify("launchers.changed", map[string]any{})
		}
	}
}

func (rh *Host) registerRuntime(ctx context.Context, h *runtimeowner.Conn, hello runtimewire.Hello) (bool, error) {
	a, err := rh.companions.Prepare(ctx, runtimeowner.Incoming(h, hello))
	defer a.Release()
	claim, updateOnly := a.Registration()
	if err != nil || updateOnly {
		return updateOnly, err
	}
	stale, replacedSessions, err := rh.reg.RegisterHello(h, hello, rh.Reserved, claim)
	if err != nil {
		return false, err
	}
	a.Registered()
	rh.onRuntimeHello(hello.Runtime, hello.Instance, replacedSessions)
	n := rh.current()
	for _, old := range stale {
		rh.reg.DrainWorkersToClosed(old)
		if n != nil {
			n.flights.Invalidate(old)
			n.flights.Purge(old, math.MaxUint64)
		}
		old.End(errors.New("the runtime reconnected"))
	}
	a.Joined()
	return false, nil
}

// attachRuntimeDriver bridges a relay-origin hello into the dynamic registry.
// Direct/daemon/builtin conns keep native adapters; the Table gives builtins priority.
func (rh *Host) attachRuntimeDriver(h *runtimeowner.Conn, hello runtimewire.Hello) {
	own, ok := rh.reg.DriverOf(h)
	if !ok {
		return
	}
	if _, err := rh.remoteBridge.AttachNode(own); err != nil {
		runtimeextras.LogRuntime(rh.logger.Printf, "driver_attach_failed", hello.Runtime, h.Serial(), "", err)
	}
}
