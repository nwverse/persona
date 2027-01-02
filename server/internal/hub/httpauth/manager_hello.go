package httpauth

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ManagerHelloWait bounds each realtime handshake independently. Exhausting it
// never makes a later handshake treat an unknown capability list as authoritative.
const ManagerHelloWait = 5 * time.Second

type managerHelloStore interface {
	BusIdentityByID(context.Context, string) (*db.BusIdentity, error)
}

// ManagerHello guards the first realtime hello, independently of slot admission.
// Its zero value serves explicit no-manager fixtures without waiting. Configure
// before serving requests; Changed never calls back into the hub or holds its locks.
// P is the hub's live presence type; readiness only needs its live/held verdict.
type ManagerHello[P any] struct {
	mu       sync.Mutex
	changed  chan struct{}
	required bool
	owner    func(context.Context) (string, error)
	store    managerHelloStore
	live     func(string) (P, bool, []string)
}

// Configure expects a local child or independent built-in service when required.
// Otherwise, a registered default manager is expected, including external managers.
// No registered default and no configured built-in means there is nothing to await.
func (g *ManagerHello[P]) Configure(required bool, owner func(context.Context) (string, error), store managerHelloStore, live func(string) (P, bool, []string)) {
	g.required, g.owner, g.store, g.live = required, owner, store, live
}

// Changed must follow publication of an accepted manager hello, outside bus locks.
func (g *ManagerHello[P]) Changed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// Await returns false on timeout/cancellation, without releasing other waiters.
// Live capabilities and the existing bounded hold are the only usable snapshots;
// neither persisted extension reports nor a timer expiring can manufacture one.
func (g *ManagerHello[P]) Await(ctx context.Context) bool {
	if g.owner == nil {
		return ctx.Err() == nil
	}
	ctx, cancel := context.WithTimeout(ctx, ManagerHelloWait)
	defer cancel()
	for ctx.Err() == nil {
		// Subscribe before reading state so an arrival during the read is not lost.
		g.mu.Lock()
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()
		if g.ready(ctx) {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
	return false
}

func (g *ManagerHello[P]) ready(ctx context.Context) bool {
	id, err := g.owner(ctx)
	if err != nil || id == "" {
		return false
	}
	if _, online, held := g.live(id); online || len(held) > 0 {
		return true
	}
	if g.required {
		return false
	}
	if g.store == nil {
		return true
	}
	identity, err := g.store.BusIdentityByID(ctx, id)
	return err == nil && identity == nil
}
