package approvaldurable

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// managerSettings is one manager process's store as the journal uses it: the settings of a real Postgres pool,
// fenced by the writer lease bound to that pool.
type managerSettings struct {
	platform.Store // nil: the journal reads and writes settings only
	pool           *db.DB
}

func (s managerSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.pool.Setting(ctx, key, out)
}

func (s managerSettings) PutSetting(ctx context.Context, key string, v any) error {
	return s.pool.PutSetting(ctx, key, v)
}

// handoverPort is one manager generation's journal port. DeliverResult records each result handed to its
// conversation; with hold set it first waits there, as a slow node call does.
type handoverPort struct {
	*platformtest.FakeBase
	hold, entered chan struct{}
	mu            sync.Mutex
	delivered     []string
}

var _ JournalPort = (*handoverPort)(nil)

func newHandoverPort(t *testing.T, pool *db.DB, held bool) *handoverPort {
	p := &handoverPort{FakeBase: platformtest.NewBase(t)}
	p.SetStore(managerSettings{pool: pool})
	if held {
		p.hold, p.entered = make(chan struct{}), make(chan struct{})
	}
	return p
}

func (p *handoverPort) DeliverResult(entry JournalEntry) error {
	if p.hold != nil {
		close(p.entered)
		<-p.hold
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delivered = append(p.delivered, entry.ID)
	return nil
}

func (p *handoverPort) deliveries() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.delivered...)
}

func (p *handoverPort) FinishRecovered(JournalEntry) error                      { return nil }
func (p *handoverPort) RevokeDetachedGrant(context.Context, JournalEntry) error { return nil }
func (p *handoverPort) OwnsDetachedWaiting(JournalEntry) bool                   { return false }
func (p *handoverPort) OwnsDurableWaiting(JournalEntry) bool                    { return false }
func (p *handoverPort) RestoreInteractions(context.Context)                     {}
func (p *handoverPort) ReconcileInterrupted(context.Context)                    {}
func (p *handoverPort) HistoryTimeout() time.Duration                           { return time.Second }
func (p *handoverPort) RetainDetachedWaiting(context.Context, JournalEntry) (bool, error) {
	return false, nil
}
func (p *handoverPort) RetainDurableWaiting(context.Context, JournalEntry) (bool, error) {
	return false, nil
}

// A manager that starts to stop while it hands an approval result over keeps its writer lease until it has released
// it, so the next manager can neither take the lease nor deliver the same result again from the journal: the
// conversation is told the result once.
func TestJournalResultDeliveredOnceAcrossAStoppingManager(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	own, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(done)
	open := func() *db.DB {
		pool, err := db.Open(ctx, own, db.ManagerSet)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	oldPool, nextPool := open(), open()
	const ttl = 300 * time.Millisecond
	takeLease := func(ctx context.Context, pool *db.DB, holder string) (*db.ManagerWriterLease, error) {
		lease, err := dbpools.AcquireWriterLease(ctx, pool.AcquireManagerWriterLease, holder, ttl, 10*time.Millisecond, nil)
		if err == nil {
			pool.SetWriterLease(lease)
		}
		return lease, err
	}

	// The old manager runs with its lease renewed as assistant/main.go renews it, and an approval's result is durable.
	oldLease, err := takeLease(ctx, oldPool, "old")
	if err != nil {
		t.Fatal(err)
	}
	run, sigterm := context.WithCancel(ctx)
	stopRenewal := dbpools.RenewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, ttl, sigterm, t.Logf)
	defer stopRenewal()
	old := newHandoverPort(t, oldPool, true)
	var oldJournal JournalFlow
	oldJournal.Mu.Lock()
	if !oldJournal.LoadLocked(old, ctx) {
		t.Fatal("the old manager could not load its journal")
	}
	oldJournal.Journal.SetList([]JournalEntry{{ID: "ix_handover", MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval ix_handover is applied.", Finalized: true, UpdatedAt: time.Now().UTC()}})
	err = oldJournal.SaveLocked(old, ctx)
	oldJournal.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Its delivery is on the way to the node when the manager is told to stop.
	delivering := make(chan struct{})
	go func() {
		defer close(delivering)
		oldJournal.DeliverResults(old)
	}()
	<-old.entered
	sigterm()

	// The next manager waits for the lease while the old one is still stopping.
	wait, cancelWait := context.WithTimeout(ctx, 6*ttl)
	early, waitErr := takeLease(wait, nextPool, "next")
	cancelWait()

	// The node answers: the old manager retires the result, finishes its stop and releases the lease last.
	close(old.hold)
	<-delivering
	stopRenewal()
	if err := oldPool.ReleaseManagerWriterLease(ctx, oldLease); err != nil {
		t.Fatal(err)
	}
	oldPool.SetWriterLease(nil)
	if early == nil {
		if !errors.Is(waitErr, context.DeadlineExceeded) {
			t.Fatalf("waiting for the lease: %v", waitErr)
		}
		if _, err := takeLease(ctx, nextPool, "next"); err != nil {
			t.Fatal(err)
		}
	}

	// The next manager delivers what its journal still holds.
	next := newHandoverPort(t, nextPool, false)
	var nextJournal JournalFlow
	nextJournal.DeliverResults(next)

	if early != nil {
		t.Errorf("the next manager took the writer lease (epoch %d) while the old manager (epoch %d) was still stopping", early.Epoch, oldLease.Epoch)
	}
	if got := len(old.deliveries()) + len(next.deliveries()); got != 1 {
		t.Fatalf("approval result delivered %d times (old manager %q, next manager %q), want once", got, old.deliveries(), next.deliveries())
	}
}
