// Package fastsend manages persist-first user message delivery, per-session FIFO dispatch,
// startup crash recovery, orphan operation tracking, and last-known context fallback for the Hub.
//
//persona:layer application
package fastsend

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// AcceptedBody is the immediate HTTP 200 JSON payload returned once a user message is durably persisted.
var AcceptedBody = []byte("{\"queued\":true}\n")

// Store is the durable hub_fast_sends persistence surface implemented by *db.DB.
type Store interface {
	EnqueueFastSend(ctx context.Context, s db.FastSend) (int64, bool, error)
	HasFastSend(ctx context.Context, clientMsgID string) (bool, error)
	ClaimNextFastSend(ctx context.Context, machineID, sessionID string, now time.Time) (*db.FastSend, *time.Time, error)
	RequeueFastSend(ctx context.Context, clientMsgID string, nextRetryAt time.Time, lastErr string) error
	FinishFastSend(ctx context.Context, clientMsgID, state, lastErr string) error
	RecoverFastSends(ctx context.Context) ([]db.FastSendSession, error)
	PendingFastSendSessions(ctx context.Context) ([]db.FastSendSession, error)
}

// DeliverFunc executes one claimed fast-send row asynchronously.
// When retryable is true, Queue requeues the row with capped exponential backoff; otherwise it settles the row
// to terminalState (db.FastSendStateDone, Later, Failed, or Unknown).
type DeliverFunc func(ctx context.Context, row db.FastSend) (terminalState string, retryable bool, errText string)

// Option configures a Queue.
type Option func(*Queue)

// WithContextTimeout sets the maximum wait for async SendParams context preparation before falling back
// to the last-known cached context.
func WithContextTimeout(d time.Duration) Option {
	return func(q *Queue) {
		if d > 0 {
			q.contextTimeout = d
		}
	}
}

// WithBackoff sets the initial and maximum retry backoff for transient async delivery failures.
func WithBackoff(base, maxDelay time.Duration) Option {
	return func(q *Queue) {
		if base > 0 {
			q.baseBackoff = base
		}
		if maxDelay > 0 {
			q.maxBackoff = maxDelay
		}
	}
}

// WithSweepInterval sets how often the background sweep checks for sessions with pending rows.
func WithSweepInterval(d time.Duration) Option {
	return func(q *Queue) {
		if d > 0 {
			q.sweepInterval = d
		}
	}
}

// WithMaxRetryWindow sets how long transient delivery failures keep retrying before marking failed.
func WithMaxRetryWindow(d time.Duration) Option {
	return func(q *Queue) {
		if d > 0 {
			q.maxRetryWindow = d
		}
	}
}

// Queue durably persists user messages and delivers them asynchronously in strict per-session FIFO order.
type Queue struct {
	store          Store
	deliver        DeliverFunc
	logf           func(string, ...any)
	contextTimeout time.Duration
	baseBackoff    time.Duration
	maxBackoff     time.Duration
	sweepInterval  time.Duration
	maxRetryWindow time.Duration

	contexts ContextCache

	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
	running map[[2]string]bool
	pending map[[2]string]bool
	wg      sync.WaitGroup
}

// New constructs a fast-send Queue backed by store and deliver.
func New(store Store, deliver DeliverFunc, logf func(string, ...any), opts ...Option) *Queue {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	q := &Queue{
		store:          store,
		deliver:        deliver,
		logf:           logf,
		contextTimeout: 8 * time.Second,
		baseBackoff:    250 * time.Millisecond,
		maxBackoff:     10 * time.Second,
		sweepInterval:  5 * time.Second,
		maxRetryWindow: 10 * time.Minute,
		running:        map[[2]string]bool{},
		pending:        map[[2]string]bool{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(q)
		}
	}
	return q
}

// ContextTimeout returns the bounded wait for async context preparation.
func (q *Queue) ContextTimeout() time.Duration { return q.contextTimeout }

// RememberContext saves safe reusable SendParams fields for (machineID, sessionID).
func (q *Queue) RememberContext(machineID, sessionID string, prepared map[string]any) {
	q.contexts.Remember(machineID, sessionID, prepared)
}

// ApplyCachedContext merges the last-known cached context for (machineID, sessionID) into params.
func (q *Queue) ApplyCachedContext(machineID, sessionID string, params map[string]any) bool {
	return q.contexts.Apply(machineID, sessionID, params)
}

// Start reconciles any rows left in delivering by a prior process crash, wakes all sessions with queued rows,
// and starts the background sweep loop.
func (q *Queue) Start(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	sessions, err := q.store.RecoverFastSends(ctx)
	if err != nil {
		cancel()
		return err
	}
	q.mu.Lock()
	q.ctx = ctx
	q.cancel = cancel
	q.started = true
	q.mu.Unlock()

	for _, s := range sessions {
		q.Wake(s.MachineID, s.SessionID)
	}
	q.wg.Add(1)
	go q.sweepLoop(ctx)
	return nil
}

// Stop cancels all background workers and waits for them to exit.
func (q *Queue) Stop() {
	q.mu.Lock()
	cancel := q.cancel
	q.started = false
	q.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	q.wg.Wait()
}

// Enqueue atomically persists a user message on the dedicated send pool and returns whether it was newly inserted.
func (q *Queue) Enqueue(ctx context.Context, clientMsgID, machineID, sessionID string, payload, meta json.RawMessage) (bool, error) {
	_, inserted, err := q.store.EnqueueFastSend(ctx, db.FastSend{
		ClientMsgID: clientMsgID,
		MachineID:   machineID,
		SessionID:   sessionID,
		Payload:     payload,
		Meta:        meta,
	})
	return inserted, err
}

// Has reports whether clientMsgID is already durably persisted in hub_fast_sends.
func (q *Queue) Has(ctx context.Context, clientMsgID string) (bool, error) {
	return q.store.HasFastSend(ctx, clientMsgID)
}

// Wake ensures a single per-session FIFO worker is scheduled for (machineID, sessionID).
func (q *Queue) Wake(machineID, sessionID string) {
	key := [2]string{machineID, sessionID}
	q.mu.Lock()
	if !q.started || q.ctx == nil || q.ctx.Err() != nil {
		q.mu.Unlock()
		return
	}
	if q.running[key] {
		q.pending[key] = true
		q.mu.Unlock()
		return
	}
	q.running[key] = true
	ctx := q.ctx
	q.wg.Add(1)
	q.mu.Unlock()
	go q.runSession(ctx, key)
}

// WakeMachine wakes every session with pending rows on machineID (for example, when a node reconnects).
func (q *Queue) WakeMachine(machineID string) {
	q.mu.Lock()
	started, ctx := q.started, q.ctx
	q.mu.Unlock()
	if !started || ctx == nil || ctx.Err() != nil {
		return
	}
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		sessions, err := q.store.PendingFastSendSessions(sctx)
		cancel()
		if err != nil {
			return
		}
		for _, s := range sessions {
			if machineID == "" || s.MachineID == machineID {
				q.Wake(s.MachineID, s.SessionID)
			}
		}
	}()
}

func (q *Queue) sweepLoop(ctx context.Context) {
	defer q.wg.Done()
	ticker := time.NewTicker(q.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			sessions, err := q.store.PendingFastSendSessions(sctx)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					q.logf("fastsend: sweep pending sessions: %v", err)
				}
				continue
			}
			for _, s := range sessions {
				q.Wake(s.MachineID, s.SessionID)
			}
		}
	}
}

func (q *Queue) runSession(ctx context.Context, key [2]string) {
	defer q.wg.Done()
	for {
		if ctx.Err() != nil {
			q.releaseSession(key)
			return
		}
		claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		row, waitUntil, err := q.store.ClaimNextFastSend(claimCtx, key[0], key[1], time.Now().UTC())
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				q.logf("fastsend: claim %s/%s: %v", key[0], key[1], err)
			}
			if !q.sleep(ctx, q.baseBackoff) {
				q.releaseSession(key)
				return
			}
			continue
		}
		if row == nil {
			if waitUntil != nil {
				wait := time.Until(*waitUntil)
				if wait < 10*time.Millisecond {
					wait = 10 * time.Millisecond
				}
				if !q.sleep(ctx, wait) {
					q.releaseSession(key)
					return
				}
				continue
			}
			if q.finishOrContinue(key) {
				continue
			}
			return
		}

		state, retryable, errText := q.deliver(ctx, *row)
		if ctx.Err() != nil && retryable {
			// Process is shutting down before delivery started; leave row for startup recovery.
			q.releaseSession(key)
			return
		}
		settleCtx, settleCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if retryable && time.Since(row.CreatedAt) < q.maxRetryWindow {
			delay := q.backoffFor(row.Attempts)
			if err := q.store.RequeueFastSend(settleCtx, row.ClientMsgID, time.Now().UTC().Add(delay), errText); err != nil {
				q.logf("fastsend: requeue %s: %v", row.ClientMsgID, err)
			}
			settleCancel()
			if !q.sleep(ctx, delay) {
				q.releaseSession(key)
				return
			}
			continue
		}
		if state == "" {
			state = db.FastSendStateFailed
		}
		if err := q.store.FinishFastSend(settleCtx, row.ClientMsgID, state, errText); err != nil {
			q.logf("fastsend: finish %s (%s): %v", row.ClientMsgID, state, err)
		}
		settleCancel()
	}
}

func (q *Queue) backoffFor(attempts int) time.Duration {
	delay := q.baseBackoff
	for i := 1; i < attempts; i++ {
		delay *= 2
		if delay >= q.maxBackoff {
			return q.maxBackoff
		}
	}
	if delay > q.maxBackoff {
		return q.maxBackoff
	}
	return delay
}

func (q *Queue) sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (q *Queue) releaseSession(key [2]string) {
	q.mu.Lock()
	delete(q.running, key)
	delete(q.pending, key)
	q.mu.Unlock()
}

func (q *Queue) finishOrContinue(key [2]string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending[key] {
		delete(q.pending, key)
		return true
	}
	delete(q.running, key)
	return false
}
