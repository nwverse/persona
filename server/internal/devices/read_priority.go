package devices

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

const machineBackfillLimit = 1

// readPriorityGate serializes bulk history backfills and yields them to active
// foreground session reads and watches on a single target machine without
// polling or goroutine leaks. Each Machine owns its own gate so a slow or
// degraded machine never blocks foreground or background reads on another
// machine, and the gate's lifecycle ends automatically when the Machine is
// removed or replaced. The zero value is ready to use.
type readPriorityGate struct {
	mu     sync.Mutex
	fg     int
	bg     int
	notify chan struct{}
}

func (g *readPriorityGate) wakeLocked() {
	if g.notify != nil {
		close(g.notify)
		g.notify = nil
	}
}

func (g *readPriorityGate) notifyLocked() <-chan struct{} {
	if g.notify == nil {
		g.notify = make(chan struct{})
	}
	return g.notify
}

func (g *readPriorityGate) enterForeground() func() {
	g.mu.Lock()
	g.fg++
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.fg--
			if g.fg == 0 {
				g.wakeLocked()
			}
			g.mu.Unlock()
		})
	}
}

func (g *readPriorityGate) tryAcquireBackfill(limit int) (func(), <-chan struct{}) {
	if limit <= 0 {
		limit = 1
	}
	g.mu.Lock()
	if g.fg == 0 && g.bg < limit {
		g.bg++
		g.mu.Unlock()
		var once sync.Once
		return func() {
			once.Do(func() {
				g.mu.Lock()
				g.bg--
				g.wakeLocked()
				g.mu.Unlock()
			})
		}, nil
	}
	ch := g.notifyLocked()
	g.mu.Unlock()
	return nil, ch
}

func (g *readPriorityGate) acquireBackfill(ctx context.Context, limit int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if release, waitCh := g.tryAcquireBackfill(limit); release != nil {
			return release, nil
		} else {
			select {
			case <-waitCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}

type itemsProbeCheck struct {
	AfterSeq   *int `json:"after_seq"`
	BeforeSeq  int  `json:"before_seq"`
	ThroughSeq int  `json:"through_seq"`
	Turns      int  `json:"turns"`
	Limit      int  `json:"limit"`
}

func decodeItemsProbeCheck(raw json.RawMessage) (itemsProbeCheck, bool) {
	if len(raw) == 0 {
		return itemsProbeCheck{}, false
	}
	var p itemsProbeCheck
	if json.Unmarshal(raw, &p) != nil {
		return itemsProbeCheck{}, false
	}
	return p, true
}

func isBackfillRead(method string, explicitBackfill bool) bool {
	return method == "session.items" && explicitBackfill
}

func isGenerationProbeParams(raw json.RawMessage) bool {
	p, ok := decodeItemsProbeCheck(raw)
	return ok && p.BeforeSeq == 1 && p.Limit == 1 && p.AfterSeq == nil && p.Turns <= 0 && p.ThroughSeq <= 0
}

func isForegroundRelayMethod(method string, params json.RawMessage) bool {
	switch method {
	case "session.items":
		return !isGenerationProbeParams(params)
	case "session.item", "session.image", "session.watch", "session.unwatch",
		proto.MethodSessionItemsWindow, proto.MethodSessionInputPreviews:
		return true
	default:
		return false
	}
}

func isForegroundCallNodeRead(method string, params json.RawMessage) bool {
	switch method {
	case "session.watch", "session.unwatch", proto.MethodSessionItemsWindow, proto.MethodSessionInputPreviews:
		return true
	case "session.items":
		return !isGenerationProbeParams(params)
	default:
		return false
	}
}

func (d *Devices) enterForegroundRead(m *Machine) func() {
	if m == nil {
		return func() {}
	}
	return m.readSched.enterForeground()
}

func (d *Devices) acquireBackfillRead(ctx context.Context, m *Machine) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m == nil {
		return func() {}, nil
	}
	return m.readSched.acquireBackfill(ctx, machineBackfillLimit)
}
