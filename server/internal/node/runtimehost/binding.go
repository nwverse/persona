package runtimehost

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// Link identifies a logical manager. Each Attach, including a rebind of the
// same manager, creates a distinct authority to update keep or detach.
type Link struct{ current atomic.Pointer[Attachment] }

func (l *Link) Load() *Attachment { return l.current.Load() }

type Attachment struct {
	host    *Host
	binding *sessionexec.Binding[*Hub]
	book    *runtimereg.Watches
}

func (a *Attachment) Watches() *runtimereg.Watches {
	if a == nil || !a.binding.Current() {
		return nil
	}
	return a.book
}
func (rh *Host) current() *Hub {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	return rh.hub.Load()
}

// A snapshot pairs the endpoint with its subscription book. A replacement
// renews both under mu and cannot lend its watches to an older callback.
func (rh *Host) snapshot() (*sessionexec.Binding[*Hub], *runtimereg.Watches) {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	return rh.hub.Snapshot(), rh.reg.Book()
}

// Attach makes n the Node serving the hub: it lists and drives the runtimes' sessions from now on. What the last hub
// connection watched is forgotten (the new one watches afresh); runtimes hear that a hub is there.
func (rh *Host) Attach(n *Hub, initialKeep []string) *Attachment {
	release, peer := n.proofs.GateReleaser(), n.peer
	rh.mu.Lock()

	if old := rh.hub.Load(); old == nil || old.link != n.link {
		rh.reg.ClearAssistantPIDs()
	}
	binding := rh.hub.Bind(n)
	rh.hubGate.Up()
	rh.hubSeq, rh.hubEpoch = rh.hubSeq+1, rh.hubEpoch+1
	seq, epoch := rh.hubSeq, rh.hubEpoch
	var keepSeq uint64
	var keepList []string
	if len(initialKeep) > 0 && !slices.Equal(rh.keepSessions, initialKeep) {
		rh.keepSessions, rh.keepSeq = slices.Clone(initialKeep), rh.keepSeq+1
		keepSeq, keepList = rh.keepSeq, slices.Clone(rh.keepSessions)
	}
	rh.reg.SetHostOff(n.local.EngineHostOff)
	rh.reg.ServeCards(peer)
	rh.reg.RenewWatches()
	a := &Attachment{host: rh, binding: binding, book: rh.reg.Book()}
	n.link.current.Store(a)
	if release != nil {
		rh.releaseGates = release
	}
	rh.mu.Unlock()
	rh.reg.FlushCards(peer)
	rh.notifyHub(seq, epoch, true)
	if keepSeq > 0 {
		rh.notifyKeep(keepSeq, keepList)
	}
	return a
}

// A delayed detach cannot remove a new generation, even on the same endpoint.
func (a *Attachment) Detach() {
	rh, binding := a.host, a.binding
	release := binding.Value().proofs.GateReleaser()
	rh.mu.Lock()
	if !binding.Release() {
		rh.mu.Unlock()
		return
	}
	if release != nil {
		rh.releaseGates = release
	}
	rh.reg.SetHostOff(nil)
	rh.reg.ServeCards(nil)
	rh.hubGate.Down(time.Now())
	rh.hubSeq++
	seq, epoch := rh.hubSeq, rh.hubEpoch
	rh.reg.ClearAssistantPIDs()
	rh.reg.RenewWatches()
	rh.mu.Unlock()
	rh.notifyHub(seq, epoch, false)
}

// awaitHub returns the serving Node, waiting out a planned hub switch within hubGate's window.
func (rh *Host) awaitHub(ctx context.Context) *Hub {
	ep, _ := runtimereg.AwaitHub(ctx, func() (*Hub, bool, <-chan struct{}, time.Duration) {
		rh.mu.Lock()
		defer rh.mu.Unlock()
		if n := rh.hub.Load(); n != nil {
			return n, true, nil, 0
		}
		back, left := rh.hubGate.WaitState(time.Now())
		return nil, false, back, left
	}, func() (*Hub, bool) {
		n := rh.current()
		return n, n != nil
	})
	return ep
}

// SetKeep records the node's kept session IDs and pushes runtime.keep to connected local runtimes.
func (a *Attachment) SetKeep(ids []string) {
	rh := a.host
	rh.mu.Lock()
	if !a.binding.Current() || rh.keepSeq > 0 && slices.Equal(rh.keepSessions, ids) {
		rh.mu.Unlock()
		return
	}
	rh.keepSessions = slices.Clone(ids)
	rh.keepSeq++
	seq, list := rh.keepSeq, slices.Clone(rh.keepSessions)
	rh.mu.Unlock()
	rh.notifyKeep(seq, list)
}

func (rh *Host) notifyKeep(seq uint64, list []string) {
	for _, h := range rh.reg.Ready() {
		if h.IsDaemon() {
			continue
		}
		h.EnqueueKeep(seq, list)
	}
}

// notifyHub schedules per-connection ordered runtime.hub notifications without blocking
// healthy runtimes behind a slow/wedged peer and without holding rh.mu across writes.
func (rh *Host) notifyHub(seq, epoch uint64, connected bool) {
	for _, h := range rh.reg.Ready() {
		h.EnqueueHub(seq, epoch, connected)
	}
}

// releaseHubAfterHello unblocks per-connection runtime.hub and runtime.keep delivery once the
// runtime.hello reply has been written to the wire, reconciling any update that raced with hello.
func (rh *Host) releaseHubAfterHello(h *runtimeowner.Conn) { h.ReleaseNotices(rh.notices()) }

// notices are what every runtime is told now: whether a hub is there, and which sessions it keeps.
func (rh *Host) notices() runtimewire.HostNotices {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	return runtimewire.HostNotices{HubSeq: rh.hubSeq, HubEpoch: rh.hubEpoch, Connected: rh.hub.Load() != nil, KeepSeq: rh.keepSeq, Keep: slices.Clone(rh.keepSessions)}
}
