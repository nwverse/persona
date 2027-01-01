package larkext

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The package drain covers the event socket and sync loop as well as RPCs.
// A refused change can resume this same process after its old socket closes.
type workers struct {
	gate ext.DrainGate
	mu   sync.Mutex
	base context.Context
	run  func(context.Context)
	stop context.CancelFunc
	done chan struct{}
}

func (w *workers) start(ctx context.Context, run func(context.Context)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.base, w.run = ctx, run
	w.launch()
}
func (w *workers) launch() {
	ctx, stop := context.WithCancel(w.base)
	done := make(chan struct{})
	w.stop, w.done = stop, done
	go func() { defer close(done); w.run(ctx) }()
}
func (w *workers) guard(call ext.Handler) ext.Handler {
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		release, ok := w.gate.Begin()
		if !ok {
			return nil, errors.New("Lark is draining")
		}
		defer release()
		return call(ctx, method, raw)
	}
}
func (w *workers) drain(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Action == wire.DrainActionDrain && w.stop != nil {
		w.stop()
		w.stop = nil
	}
	if w.stop == nil && w.done != nil {
		select {
		case <-w.done:
			if req.Action == wire.DrainActionResume {
				w.launch()
			}
		case <-ctx.Done():
			return wire.DrainResult{}, ctx.Err()
		}
	}
	return w.gate.Handler()(ctx, req)
}
