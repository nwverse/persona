// Package builtinmanager is the hub's hold on the built-in manager it starts as its own child process (assistant
// mode child; internal/hub assistant_process.go superviseAssistant): the supervisor's gate that a Web development
// snapshot pauses (docs/operations/hub-update.md "Web development updates"), and the wait for the manager's first bus
// connection after the hub started (Arrival).
//
//persona:layer library
package builtinmanager

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Gate lets the supervisor be stopped and started again for a
// snapshot without ending supervision.
type Gate struct {
	mu      sync.Mutex
	paused  bool
	running bool
	resume  chan struct{} // closed on resume, replaced when paused
	exit    chan struct{} // closed when the current child returned
	cancel  context.CancelFunc
	started bool
}

// WaitResumed waits while the gate is paused; false when ctx ended first.
func (g *Gate) WaitResumed(ctx context.Context) bool {
	for {
		g.mu.Lock()
		if !g.paused {
			g.mu.Unlock()
			return true
		}
		wait := g.resume
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return false
		}
	}
}

// Register makes a starting child visible to pause. False means pause won the
// race: the caller must not start it.
func (g *Gate) Register(exit chan struct{}, cancel context.CancelFunc) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return false
	}
	g.running, g.exit, g.cancel = true, exit, cancel
	return true
}

// Unregister ends the child Register made visible; paused says a pause holds.
func (g *Gate) Unregister() (paused bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exit != nil {
		close(g.exit)
	}
	g.running, g.exit, g.cancel = false, nil, nil
	return g.paused
}

// RestartIfRunning signals the running child assistant process to stop gracefully so
// superviseAssistant restarts it. Returns false when paused or not running (#18578).
func (g *Gate) RestartIfRunning() bool {
	cancel, _ := g.RestartTarget()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// RestartTarget captures the current child so a delayed stop can never reach its replacement.
func (g *Gate) RestartTarget() (context.CancelFunc, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return nil, true
	}
	return g.cancel, false
}

// Pause stops the running child and keeps it stopped until resume.
func (g *Gate) Pause(ctx context.Context) error {
	g.mu.Lock()
	g.paused = true
	if g.resume == nil || !g.started {
		g.resume = make(chan struct{})
	}
	g.started = true
	if !g.running {
		g.mu.Unlock()
		return nil
	}
	exit, cancel := g.exit, g.cancel
	g.mu.Unlock()
	cancel()
	select {
	case <-exit:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(20 * time.Second):
		return i18n.Err("hub-selfupdate.err_quiesce_timeout")
	}
}

// Start ends a pause: the supervisor starts the child again.
func (g *Gate) Start() {
	g.mu.Lock()
	if g.paused {
		close(g.resume)
		g.resume = make(chan struct{})
		g.paused = false
	}
	g.mu.Unlock()
}
