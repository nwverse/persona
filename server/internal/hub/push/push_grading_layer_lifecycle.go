package push

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	pushGradingReconcileRetryBase = time.Second
	pushGradingReconcileRetryMax  = 30 * time.Second
)

// layerReconciler coalesces per-manager extension lifecycle reports
// off the bus read loop and serializes singleton layer writes with pruning so
// stale reports cannot delete a newer claim after re-enable.
type layerReconciler struct {
	writeMu        sync.Mutex
	mu             sync.Mutex
	pending        map[string][]string
	deferred       map[string][]string
	running        bool
	idle           chan struct{}
	retryScheduled bool
	retryDelay     time.Duration
	retryBase      time.Duration
	retryMax       time.Duration
}

func (p *Pusher) layerStoreTimeout() time.Duration {
	if p.storeTimeout > 0 {
		return p.storeTimeout
	}
	return DeviceStoreTimeout
}

func (p *Pusher) gradingNow() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *Pusher) gradingOwnerStatus() (ownerEnabled bool, attentionMode string) {
	if p == nil {
		return false, ""
	}
	return p.GradingOn(), p.attentionNow().Mode
}

func (p *Pusher) withLayerWrite(ctx context.Context, fn func(context.Context) error) error {
	if p == nil || p.store == nil {
		return errors.New("push grading storage is not available")
	}
	release, ok := p.gate.Acquire(ctx)
	if !ok {
		return i18n.Err("hub-selfupdate.err_quiesced")
	}
	defer release()
	p.layer.writeMu.Lock()
	defer p.layer.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, p.layerStoreTimeout())
	defer cancel()
	return fn(wctx)
}

func (p *Pusher) readLayer(ctx context.Context) (*Layer, error) {
	if p == nil || p.store == nil {
		return nil, errors.New("push grading storage is not available")
	}
	rctx, cancel := context.WithTimeout(ctx, p.layerStoreTimeout())
	defer cancel()
	snapshot, err := readPushGradingSnapshot(rctx, p.store)
	if err != nil {
		return nil, err
	}
	return snapshot.Layer, nil
}

func (p *Pusher) writeLayer(ctx context.Context, layer Layer) (saved Layer, err error) {
	err = p.withLayerWrite(ctx, func(wctx context.Context) (werr error) {
		saved, werr = writePushGradingLayer(wctx, p.store, layer)
		return werr
	})
	return saved, err
}

func (p *Pusher) deleteLayer(ctx context.Context, manager, source string, revision int64) (removed bool, err error) {
	err = p.withLayerWrite(ctx, func(wctx context.Context) (derr error) {
		removed, derr = deletePushGradingLayer(wctx, p.store, manager, source, revision)
		return derr
	})
	return removed, err
}

func (p *Pusher) clearLayer(ctx context.Context, manager, source string) (removed bool, err error) {
	err = p.withLayerWrite(ctx, func(wctx context.Context) (cerr error) {
		removed, cerr = clearPushGradingLayer(wctx, p.store, manager, source)
		return cerr
	})
	return removed, err
}

// ReconcileLayer schedules pruning of the singleton hub.push_grading_layer
// entry for manager when its owning extension is no longer in activeExtensions
// (disabled, uninstalled, incompatible, or no longer granted push.grading).
func (p *Pusher) ReconcileLayer(manager string, activeExtensions []string) {
	if p == nil || p.store == nil {
		return
	}
	mgr := NormalizeManager(manager)
	active := slices.Clone(activeExtensions)
	if active == nil {
		active = []string{}
	}
	rec := &p.layer
	rec.mu.Lock()
	if rec.pending == nil {
		rec.pending = map[string][]string{}
	}
	rec.pending[mgr] = active
	delete(rec.deferred, mgr)
	if rec.running {
		rec.mu.Unlock()
		return
	}
	rec.running = true
	if rec.idle == nil {
		rec.idle = make(chan struct{})
	}
	p.workers.Add(1)
	rec.mu.Unlock()
	go p.runLayerReconcile()
}

// resumeLayerReconcile restarts any layer reconciliation deferred
// while a snapshot paused hub writes (quiesce.go) or after a transient store error.
func (p *Pusher) resumeLayerReconcile() {
	if p == nil || p.store == nil {
		return
	}
	rec := &p.layer
	rec.mu.Lock()
	if len(rec.deferred) > 0 {
		if rec.pending == nil {
			rec.pending = map[string][]string{}
		}
		for mgr, active := range rec.deferred {
			if _, exists := rec.pending[mgr]; !exists {
				rec.pending[mgr] = active
			}
			delete(rec.deferred, mgr)
		}
	}
	if len(rec.pending) == 0 || rec.running {
		rec.mu.Unlock()
		return
	}
	rec.running = true
	if rec.idle == nil {
		rec.idle = make(chan struct{})
	}
	p.workers.Add(1)
	rec.mu.Unlock()
	go p.runLayerReconcile()
}

func (rec *layerReconciler) stopLocked() {
	rec.running = false
	if rec.idle != nil {
		close(rec.idle)
		rec.idle = nil
	}
}

func (p *Pusher) runLayerReconcile() {
	defer p.workers.Done()
	rec := &p.layer
	for {
		rec.mu.Lock()
		if len(rec.pending) == 0 {
			rec.stopLocked()
			rec.mu.Unlock()
			return
		}
		rec.mu.Unlock()

		release, ok := p.gate.AcquireOrDefer(context.Background(), func() {
			rec.mu.Lock()
			rec.stopLocked()
			rec.mu.Unlock()
		})
		if !ok {
			return
		}

		rec.writeMu.Lock()
		rec.mu.Lock()
		var mgr string
		var active []string
		for k := range rec.pending {
			if mgr == "" || k < mgr {
				mgr = k
			}
		}
		if mgr != "" {
			active = rec.pending[mgr]
			delete(rec.pending, mgr)
		}
		rec.mu.Unlock()

		var pruned bool
		var err error
		if mgr != "" {
			if store := p.store; store != nil {
				ctx, cancel := context.WithTimeout(context.Background(), p.layerStoreTimeout())
				pruned, err = prunePushGradingLayer(ctx, store, mgr, active)
				cancel()
			}
		}
		if err == nil && pruned {
			p.invalidatePushGradingCache()
		}
		rec.writeMu.Unlock()
		if err == nil && pruned {
			p.gradingChanged()
		}

		// Record any transient failure before releasing the quiesce slot so a
		// concurrent pause/resume cannot observe an empty deferred map and skip retry.
		var retryDelay time.Duration
		if err != nil {
			p.logf("push grading: reconcile layer for %s: %v", mgr, err)
			rec.mu.Lock()
			if _, superseded := rec.pending[mgr]; !superseded {
				if rec.deferred == nil {
					rec.deferred = map[string][]string{}
				}
				rec.deferred[mgr] = active
			}
			if len(rec.deferred) > 0 && !rec.retryScheduled && p.life != nil && p.life.Err() == nil {
				base := rec.retryBase
				if base <= 0 {
					base = pushGradingReconcileRetryBase
				}
				maxDelay := rec.retryMax
				if maxDelay <= 0 {
					maxDelay = pushGradingReconcileRetryMax
				}
				if maxDelay < base {
					maxDelay = base
				}
				if rec.retryDelay <= 0 {
					rec.retryDelay = base
				} else {
					rec.retryDelay = min(rec.retryDelay*2, maxDelay)
				}
				retryDelay = rec.retryDelay
				rec.retryScheduled = true
				p.workers.Add(1)
			}
			rec.mu.Unlock()
		} else {
			rec.mu.Lock()
			if len(rec.deferred) == 0 {
				rec.retryDelay = 0
			}
			rec.mu.Unlock()
		}

		release()
		if retryDelay > 0 {
			go p.waitAndResumeLayerReconcile(retryDelay)
		}
	}
}

func (p *Pusher) waitAndResumeLayerReconcile(delay time.Duration) {
	defer p.workers.Done()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-p.life.Done():
		rec := &p.layer
		rec.mu.Lock()
		rec.retryScheduled = false
		rec.mu.Unlock()
		return
	case <-timer.C:
	}
	rec := &p.layer
	rec.mu.Lock()
	rec.retryScheduled = false
	hasDeferred := len(rec.deferred) > 0
	rec.mu.Unlock()
	if hasDeferred && p.life.Err() == nil {
		p.resumeLayerReconcile()
	}
}
