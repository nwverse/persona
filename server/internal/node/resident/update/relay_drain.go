package update

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
)

// RelayDrain tracks an optional process-long ModelRelayProxy during resident reload preparation.
// It wakes Prepare when the proxy's active HTTP/SSE request count drops to zero and coordinates
// admission pause/resume so short probes cannot indefinitely extend a handover drain.
//
// The zero value is ready to use (representing a node without a ModelRelayProxy).
type RelayDrain struct {
	mu    sync.Mutex
	proxy *netdiag.ModelRelayProxy
	idle  chan struct{}
}

// Set attaches proxy (or nil to detach) and installs an idle-state callback on it.
func (d *RelayDrain) Set(proxy *netdiag.ModelRelayProxy) {
	if d == nil {
		return
	}
	d.mu.Lock()
	prev := d.proxy
	if prev == proxy {
		d.mu.Unlock()
		return
	}
	d.proxy = proxy
	d.signalIdleLocked()
	d.mu.Unlock()
	if prev != nil {
		prev.SetIdleNotifier(nil)
	}
	if proxy != nil {
		proxy.SetIdleNotifier(d.onIdle)
		if proxy.ActiveRequests() == 0 {
			d.onIdle()
		}
	}
}

func (d *RelayDrain) onIdle() {
	d.mu.Lock()
	d.signalIdleLocked()
	d.mu.Unlock()
}

func (d *RelayDrain) signalIdleLocked() {
	if d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

// TryFreeze atomically pauses model relay admission when onlyIdle is false or when no relay requests are active.
// Returns true when no proxy is attached.
func (d *RelayDrain) TryFreeze(onlyIdle bool) bool {
	if d == nil {
		return true
	}
	d.mu.Lock()
	proxy := d.proxy
	d.mu.Unlock()
	if proxy == nil {
		return true
	}
	return proxy.TryFreezeAdmission(onlyIdle)
}

// Pause freezes new model relay request admission unconditionally (called when Prepare begins draining).
func (d *RelayDrain) Pause() {
	if d == nil {
		return
	}
	d.mu.Lock()
	proxy := d.proxy
	d.mu.Unlock()
	if proxy != nil {
		proxy.PauseAdmission()
	}
}

// Resume re-enables model relay request admission after a canceled or rolled-back reload handover.
func (d *RelayDrain) Resume() {
	if d == nil {
		return
	}
	d.mu.Lock()
	proxy := d.proxy
	d.mu.Unlock()
	if proxy != nil {
		proxy.ResumeAdmission()
	}
}

// WaitStep arms an idle-change channel and blocks until either rpcIdle closes, the attached proxy becomes idle,
// the bounded poll timer fires (respecting deadline when non-zero), or ctx is canceled.
func (d *RelayDrain) WaitStep(ctx context.Context, deadline time.Time, rpcIdle <-chan struct{}) error {
	var relayIdle chan struct{}
	var proxy *netdiag.ModelRelayProxy
	if rpcIdle == nil && d != nil {
		d.mu.Lock()
		proxy = d.proxy
		if proxy != nil {
			if d.idle == nil {
				d.idle = make(chan struct{})
			}
			relayIdle = d.idle
		}
		d.mu.Unlock()
		if proxy != nil && proxy.ActiveRequests() == 0 {
			return nil
		}
	}
	wait := 200 * time.Millisecond
	if !deadline.IsZero() {
		wait = min(time.Until(deadline), wait)
		if wait <= 0 {
			return nil
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-rpcIdle:
		return nil
	case <-relayIdle:
		return nil
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
