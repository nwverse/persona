package agentdelivery

import (
	"context"
	"maps"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	workBatchSize  = 32
	workBatchDelay = 500 * time.Millisecond
	workQueueSize  = 256
)

type eventStore interface {
	AddWorkEvent(context.Context, db.WorkEvent) error
}

type batchStore interface {
	AddWorkEvents(context.Context, []db.WorkEvent) error
}

type queuedEvent struct {
	store  eventStore
	event  db.WorkEvent
	queued time.Time
}

// WorkEventQueue owns one worker while observations are pending. Database
// calls never hold the admission lock. A full queue drops the newest event.
type WorkEventQueue struct {
	mu      sync.Mutex
	jobs    chan queuedEvent
	done    chan struct{}
	started bool
	stopped bool
}

func (q *WorkEventQueue) Start() {
	q.mu.Lock()
	if q.stopped && q.jobs != nil {
		done := q.done
		q.mu.Unlock()
		<-done
		q.mu.Lock()
	}
	q.started, q.stopped = true, false
	q.mu.Unlock()
}

func (q *WorkEventQueue) Enqueue(ctx context.Context, st eventStore, e db.WorkEvent, writes *sync.WaitGroup, logf func(string, ...any)) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || ctx.Err() != nil {
		return false
	}
	if q.jobs == nil {
		q.jobs = make(chan queuedEvent, workQueueSize)
		q.done = make(chan struct{})
		go q.run(q.jobs, writes, logf)
	}
	e.Detail = maps.Clone(e.Detail)
	writes.Add(1)
	select {
	case q.jobs <- queuedEvent{st, e, time.Now()}:
		return true
	default:
		writes.Done()
		return false
	}
}

// Drain closes admission before waking a partial batch and joins the last write.
func (q *WorkEventQueue) Drain() {
	q.mu.Lock()
	if !q.stopped && q.jobs != nil {
		close(q.jobs)
	}
	q.stopped = true
	done := q.done
	q.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (q *WorkEventQueue) run(jobs <-chan queuedEvent, writes *sync.WaitGroup, logf func(string, ...any)) {
	for first := range jobs {
		batch := make([]queuedEvent, 1, workBatchSize)
		batch[0] = first
		if _, ok := first.store.(batchStore); ok {
			timer := time.NewTimer(time.Until(first.queued.Add(workBatchDelay)))
		collect:
			for len(batch) < workBatchSize {
				select {
				case next, ok := <-jobs:
					if !ok {
						break collect
					}
					batch = append(batch, next)
				case <-timer.C:
					// After a slow write, take the backlog in full batches.
					for len(batch) < workBatchSize && len(jobs) > 0 {
						batch = append(batch, <-jobs)
					}
					break collect
				}
			}
			timer.Stop()
		}
		for len(batch) > 0 {
			n, err := writeEvents(batch)
			if err != nil && logf != nil {
				logf("work: event: %v", err)
			}
			writes.Add(-n)
			batch = batch[n:]
		}
		q.mu.Lock()
		// A standalone service may accept events without a Run lifecycle.
		if !q.started && len(jobs) == 0 {
			q.jobs = nil
			close(q.done)
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
	}
	q.mu.Lock()
	q.jobs = nil
	close(q.done)
	q.mu.Unlock()
}

func writeEvents(batch []queuedEvent) (int, error) {
	ctx, cancel := context.WithTimeout(db.Background(context.Background()), db.BackgroundWriteTimeout)
	defer cancel()
	first := batch[0]
	st, ok := first.store.(batchStore)
	if !ok {
		return 1, first.store.AddWorkEvent(ctx, first.event)
	}
	// A store swap must not redirect an already accepted observation.
	events := make([]db.WorkEvent, 1, len(batch))
	events[0] = first.event
	if reflect.ValueOf(st).Comparable() {
		for _, next := range batch[1:] {
			if next.store != first.store {
				break
			}
			events = append(events, next.event)
		}
	}
	return len(events), st.AddWorkEvents(ctx, events)
}
