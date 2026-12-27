package updateprogram

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// AssistantGate lets the supervisor be stopped and started again for a
// snapshot, or before a switch, without ending supervision.
type AssistantGate struct {
	mu      sync.Mutex
	paused  bool
	running bool
	resume  chan struct{} // closed on resume, replaced when paused
	exit    chan struct{} // closed when the current child returned
	cancel  context.CancelFunc
	started bool
	asked   bool // Asked
}

// WaitResumed waits until the child may run. False: ctx ended.
func (g *AssistantGate) WaitResumed(ctx context.Context) bool {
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

// Register makes a starting child visible to Pause. False means Pause won the
// race: the caller must not start it.
func (g *AssistantGate) Register(exit chan struct{}, cancel context.CancelFunc) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return false
	}
	g.running, g.exit, g.cancel = true, exit, cancel
	return true
}

// Unregister says that the child returned, and whether a pause holds the next one back.
func (g *AssistantGate) Unregister() (paused bool) {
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
func (g *AssistantGate) RestartIfRunning() bool {
	cancel, _ := g.RestartTarget()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// RestartTarget captures the current child so a delayed stop can never reach its replacement.
func (g *AssistantGate) RestartTarget() (context.CancelFunc, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return nil, true
	}
	return g.cancel, false
}

// Pause stops the running child and keeps it stopped until resume.
func (g *AssistantGate) Pause(ctx context.Context) error {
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

// Start lets the child run again after Pause.
func (g *AssistantGate) Start() {
	g.mu.Lock()
	if g.paused {
		close(g.resume)
		g.resume = make(chan struct{})
		g.paused = false
	}
	g.asked = false
	g.mu.Unlock()
}

// Ask is for an update that stops the assistant before its switch: the assistant's computers can only be asked through
// it, so they have to answer, and take no new work, right before it stops. Pause comes next. An answer that is no
// leaves everything as it was. Without a child nothing is asked: Pause stops nothing then, and the switch's own
// question still reaches the computers of an assistant that runs elsewhere.
func (g *AssistantGate) Ask(ask func() error) error {
	g.mu.Lock()
	running := g.running
	g.mu.Unlock()
	if !running {
		return nil
	}
	if err := ask(); err != nil {
		return err
	}
	g.mu.Lock()
	g.asked = true
	g.mu.Unlock()
	return nil
}

// Asked says that the assistant is stopped, or about to be, and that its computers were idle right before.
// Stopping it was all that the switch could interrupt there, so nobody has to ask them again.
func (g *AssistantGate) Asked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked
}
