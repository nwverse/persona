package node

import (
	"context"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// termDeps adapts the Node kernel to termhost.Deps. The terminal Manager is stateless beyond its Deps and the hub
// pointer, so one is built per call; the connection-scoped maps and locks stay on Node.
type termDeps struct{ n *Node }

// termManager returns the terminal orchestration Manager bound to this Node.
func (n *Node) termManager() *termhost.Manager { return termhost.NewManager(termDeps{n: n}) }

func (d termDeps) MachineID() string            { return d.n.machineID }
func (d termDeps) Dir() string                  { return d.n.dir }
func (d termDeps) LeaseDuration() time.Duration { return termLease }
func (d termDeps) Logf(format string, args ...any) {
	d.n.logf(format, args...)
}

func (d termDeps) ConnContext(ctx context.Context) context.Context { return rpc.ConnContext(ctx) }

func (d termDeps) TransportEpoch() (uint64, bool) {
	if d.n.peer == nil {
		return 0, false
	}
	return d.n.peer.TransportEpoch()
}

func (d termDeps) HasPeer() bool { return d.n.peer != nil }

func (d termDeps) NotifyTerminalFrame(raw []byte) {
	if d.n.peer != nil {
		_ = d.n.peer.Notify(terminalFrameEvent, rpc.Marshaled(raw))
	}
}

func (d termDeps) NotifyTerminalEnd(id, why string, control, taken, takenBack bool) {
	if d.n.peer == nil {
		return
	}
	payload := map[string]any{"session_id": id, "error": why}
	if control {
		payload["control"] = true
		payload["taken"] = taken
		if takenBack {
			payload["taken_back"] = true
		}
	}
	_ = d.n.peer.Notify("terminal.end", payload)
}

func (d termDeps) HostsAll() []host.Host { return d.n.hosts.All() }

func (d termDeps) FitterForKind(kind string) host.Fitter {
	if h := d.n.hosts.Get(kind); h != nil {
		if f, ok := h.(host.Fitter); ok {
			return f
		}
	}
	switch kind {
	case host.Orca:
		return newOrcaHost(orcahost.NewRuntime())
	}
	return nil
}

func (d termDeps) TerminalPane(ctx context.Context, id string) (string, error) {
	return d.n.terminalPane(ctx, id)
}

func (d termDeps) StreamerAt(pane string) (host.Streamer, host.PaneRef, error) {
	return paneCap[host.Streamer](d.n, pane)
}

func (d termDeps) ControllerAt(pane string) (host.Controller, host.PaneRef, error) {
	return paneCap[host.Controller](d.n, pane)
}

func (d termDeps) FitterAt(pane string) (host.Fitter, host.PaneRef, error) {
	return paneCap[host.Fitter](d.n, pane)
}

func (d termDeps) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }

func (d termDeps) TermStreamOf(id string) *termhost.Stream { return d.n.termStreamOf(id) }

func (d termDeps) SetTermStream(id string, s *termhost.Stream) { d.n.setTermStream(id, s) }

func (d termDeps) RemoveTermStreamIfCurrent(id string, s *termhost.Stream) bool {
	n := d.n
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.terms[id] == s {
		delete(n.terms, id)
		return true
	}
	return false
}

func (d termDeps) StopTermStream(s *termhost.Stream) { d.n.stopTermStream(s) }

func (d termDeps) OutputHub() *termhost.OutputHub { return &d.n.termOutput }

func (d termDeps) AnyLiveOutput(machineID string, epoch uint64) bool {
	n := d.n
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, s := range n.terms {
		if s != nil && s.Output().Live(machineID, epoch) {
			return true
		}
	}
	return false
}

func (d termDeps) OutputPaused() bool { return d.n.reload.terminalOutputPaused() }
func (d termDeps) AwaitStateLoaded(ctx context.Context) error {
	return d.n.awaitStateLoaded(ctx)
}
func (d termDeps) GuestCaller(c net.Conn) bool { return d.n.guestCaller(c) }
func (d termDeps) ClosedRuntimeWorkerCaller(c net.Conn) bool {
	return d.n.closedRuntimeWorkerCaller(c)
}

func (d termDeps) ScrubB64(data string) string   { return d.n.scrubB64(data) }
func (d termDeps) ScrubFilter(raw []byte) []byte { return d.n.handoffs().scrub.Filter(raw) }
func (d termDeps) Marshal(v any) ([]byte, error) { return rpc.Marshal(v) }
