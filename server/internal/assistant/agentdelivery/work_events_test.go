package agentdelivery

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type eventRecorder struct {
	t       *testing.T
	batches [][]db.WorkEvent
	block   <-chan struct{}
}

func (s *eventRecorder) AddWorkEvent(context.Context, db.WorkEvent) error {
	s.t.Error("unexpected single event write")
	return nil
}

func (s *eventRecorder) AddWorkEvents(ctx context.Context, events []db.WorkEvent) error {
	if db.PoolRoleFromContext(ctx) != db.PoolBackground {
		s.t.Error("foreground event write")
	}
	s.batches = append(s.batches, events)
	if s.block != nil {
		<-s.block
	}
	return nil
}

func TestWorkEventBatchDelayAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		q.Start()
		var writes sync.WaitGroup
		st := &eventRecorder{t: t}
		send := func(kind string) bool {
			return q.Enqueue(t.Context(), st, db.WorkEvent{Kind: kind}, &writes, t.Errorf)
		}
		send("first")
		<-time.After(499 * time.Millisecond)
		send("second")
		synctest.Wait()
		if len(st.batches) != 0 {
			t.Fatal("early partial batch")
		}
		<-time.After(time.Millisecond)
		synctest.Wait()
		if len(st.batches) != 1 || len(st.batches[0]) != 2 || st.batches[0][1].Kind != "second" {
			t.Fatalf("timed batch: %v", st.batches)
		}
		send("last")
		before := time.Now()
		q.Drain()
		q.Drain()
		writes.Wait()
		if send("late") || len(st.batches) != 2 || st.batches[1][0].Kind != "last" || time.Since(before) != 0 {
			t.Fatal("drain did not flush immediately and stop admission")
		}
		q.Start()
		if !send("restarted") {
			t.Fatal("restarted service rejected an event")
		}
		q.Drain()
	})
}

func TestWorkEventFullBatchAndOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		q.Start()
		var writes sync.WaitGroup
		release := make(chan struct{})
		st := &eventRecorder{t: t, block: release}
		send := func() bool { return q.Enqueue(t.Context(), st, db.WorkEvent{Kind: "observed"}, &writes, t.Errorf) }
		for range 32 {
			if !send() {
				t.Fatal("first batch rejected")
			}
		}
		synctest.Wait()
		if len(st.batches) != 1 || len(st.batches[0]) != 32 {
			t.Fatal("full batch waited for timer")
		}
		for range workQueueSize {
			if !send() {
				t.Fatal("premature overflow")
			}
		}
		if send() {
			t.Fatal("overflow was accepted")
		}
		done := make(chan struct{})
		go func() { q.Drain(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("drain skipped active write")
		default:
		}
		close(release)
		<-done
		writes.Wait()
		count := 0
		for _, b := range st.batches {
			if len(b) > 32 {
				t.Fatal("oversized batch")
			}
			count += len(b)
		}
		if count != workQueueSize+32 {
			t.Fatalf("drained %d events", count)
		}
	})
}
