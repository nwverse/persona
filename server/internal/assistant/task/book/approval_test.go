package book

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type approvalCardReader struct {
	mu            sync.Mutex
	calls         int
	entered       chan struct{}
	release       chan struct{}
	secondEntered chan struct{}
	secondRelease chan struct{}
	published     *atomic.Bool
	early         atomic.Bool
}

func newApprovalCardReader() *approvalCardReader {
	return &approvalCardReader{
		entered:       make(chan struct{}),
		release:       make(chan struct{}),
		secondEntered: make(chan struct{}),
		secondRelease: make(chan struct{}),
	}
}

func (r *approvalCardReader) PendingPlanCards() []proto.Interaction {
	r.mu.Lock()
	r.calls++
	call := r.calls
	r.mu.Unlock()

	if call == 1 {
		close(r.entered)
		<-r.release
		return []proto.Interaction{{Kind: proto.IxPlan, MachineID: "box", SessionID: "s1"}}
	}
	if call == 2 {
		if !r.published.Load() {
			r.early.Store(true)
		}
		close(r.secondEntered)
		<-r.secondRelease
	}
	return nil
}

type approvalChanges struct {
	mu             sync.Mutex
	notifications  int
	published      *atomic.Bool
	firstOnce      sync.Once
	firstPublished chan struct{}
}

func (c *approvalChanges) TodosChanged(context.Context) {
	c.mu.Lock()
	c.notifications++
	c.mu.Unlock()
	c.published.Store(true)
	c.firstOnce.Do(func() { close(c.firstPublished) })
}

func TestApprovalSerializesCardScanAndPublish(t *testing.T) {
	at := time.Now().UTC()
	b := New(Config{})
	b.rows = map[string]*Todo{
		"active": {
			ID: "active", Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", LinkedAt: at}},
		},
		"released": {
			ID: "released", Agents: []TodoAgent{{
				MachineID: "box", SessionID: "s1", LinkedAt: at, ReleasedAt: &at,
			}},
		},
		"dismissed": {
			ID: "dismissed", Agents: []TodoAgent{{
				MachineID: "box", SessionID: "s1", LinkedAt: at, DismissedAt: &at,
			}},
		},
		"other": {
			ID: "other", Agents: []TodoAgent{{MachineID: "box", SessionID: "s2", LinkedAt: at}},
		},
	}

	cards := newApprovalCardReader()
	published := &atomic.Bool{}
	cards.published = published
	changes := &approvalChanges{
		published:      published,
		firstPublished: make(chan struct{}),
	}

	firstDone := make(chan struct{})
	go func() {
		b.RefreshPlanApproval(context.Background(), cards, changes)
		close(firstDone)
	}()
	<-cards.entered

	secondDone := make(chan struct{})
	go func() {
		b.RefreshPlanApproval(context.Background(), cards, changes)
		close(secondDone)
	}()
	waitBookFor(t, "second approval reader at the serialization boundary", func() bool {
		select {
		case <-cards.secondEntered:
			return true // the mutation without planApprovalMu reaches its second card read now
		default:
		}
		for _, stack := range bookGoroutineStacks() {
			if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, "(*Book).RefreshPlanApproval") {
				return true
			}
		}
		return false
	})

	close(cards.release)
	<-changes.firstPublished
	if got := changes.notifications; got != 1 {
		t.Fatalf("notifications after pending card = %d, want 1", got)
	}
	for id, want := range map[string]bool{"active": true, "released": false, "dismissed": false, "other": false} {
		got, ok := b.Resident(id)
		if !ok {
			t.Fatalf("missing row %s", id)
		}
		if got.PlanPending != want {
			t.Fatalf("%s PlanPending = %v, want %v", id, got.PlanPending, want)
		}
	}

	<-firstDone
	<-cards.secondEntered
	if cards.early.Load() {
		t.Fatalf("second reader entered before publish")
	}
	close(cards.secondRelease)
	<-secondDone
	if got := changes.notifications; got != 2 {
		t.Fatalf("notifications after clearing card = %d, want 2", got)
	}
	for id := range b.rows {
		got, _ := b.Resident(id)
		if got.PlanPending {
			t.Fatalf("%s remained pending after no cards", id)
		}
	}

	b.RefreshPlanApproval(context.Background(), cards, changes)
	if got := changes.notifications; got != 2 {
		t.Fatalf("same-state refresh notified %d times, want 2", got)
	}
}
