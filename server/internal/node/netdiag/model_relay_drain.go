package netdiag

import "context"

// ActiveRequests returns the number of in-flight model relay HTTP/SSE requests currently being proxied.
func (p *ModelRelayProxy) ActiveRequests() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// SetIdleNotifier registers a callback invoked (outside p.mu) whenever the in-flight request count drops to zero.
// Pass nil to clear the notifier.
func (p *ModelRelayProxy) SetIdleNotifier(fn func()) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.onIdleState = fn
	p.mu.Unlock()
}

// PauseAdmission freezes new model relay request admission (returning 503 with Retry-After: 2 for newly arriving
// requests) so a resident reload can drain existing in-flight requests without overlapping turns or short probes
// starving the drain window. Existing in-flight requests continue until they complete or the proxy closes.
func (p *ModelRelayProxy) PauseAdmission() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.paused = true
	p.mu.Unlock()
}

// ResumeAdmission re-enables new model relay request admission after a canceled or rolled-back reload handover.
func (p *ModelRelayProxy) ResumeAdmission() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.paused = false
	p.mu.Unlock()
}

// TryFreezeAdmission pauses new relay request admission atomically when onlyIdle is false or when no relay requests
// are currently in flight. Returns false without pausing if onlyIdle is true and at least one relay request is active.
func (p *ModelRelayProxy) TryFreezeAdmission(onlyIdle bool) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if onlyIdle && p.active > 0 {
		return false
	}
	p.paused = true
	return true
}

// WaitIdle blocks until all currently active model relay requests complete (active == 0) or ctx is canceled.
func (p *ModelRelayProxy) WaitIdle(ctx context.Context) error {
	if p == nil {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		if p.active == 0 {
			p.mu.Unlock()
			return nil
		}
		idle := p.activeIdle
		p.mu.Unlock()
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p *ModelRelayProxy) enterRelayRequest() (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.paused {
		return nil, false
	}
	if p.active == 0 {
		p.activeIdle = make(chan struct{})
	}
	p.active++
	return p.leaveRelayRequest, true
}

func (p *ModelRelayProxy) leaveRelayRequest() {
	p.mu.Lock()
	if p.active <= 0 {
		p.mu.Unlock()
		return
	}
	p.active--
	var notify func()
	if p.active == 0 {
		if p.activeIdle != nil {
			close(p.activeIdle)
			p.activeIdle = nil
		}
		notify = p.onIdleState
	}
	p.mu.Unlock()
	if notify != nil {
		notify()
	}
}
