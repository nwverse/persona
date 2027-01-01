package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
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
// conversation; with hold set it first waits there, as a slow node call does, and gives up when its context (the
// lease fence's) ends. A port on no pool keeps its journal in memory.
type handoverPort struct {
	*platformtest.FakeBase
	cards         cardbook.Book
	lease         func() context.Context // LeaseContext; nil: a manager without a writer lease
	hold, entered chan struct{}
	mu            sync.Mutex
	delivered     []JournalEntry
	sentWithin    []context.Context
}

var _ JournalPort = (*handoverPort)(nil)

func newHandoverPort(t *testing.T, pool *db.DB, held bool) *handoverPort {
	p := &handoverPort{FakeBase: platformtest.NewBase(t)}
	if pool != nil {
		p.SetStore(managerSettings{pool: pool})
	}
	if held {
		p.hold, p.entered = make(chan struct{}), make(chan struct{})
	}
	return p
}

func (p *handoverPort) LeaseContext() context.Context {
	if p.lease == nil {
		return context.Background()
	}
	return p.lease()
}

func (p *handoverPort) DeliverResult(ctx context.Context, entry JournalEntry) error {
	if p.hold != nil {
		close(p.entered)
		select {
		case <-p.hold:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delivered = append(p.delivered, entry)
	p.sentWithin = append(p.sentWithin, ctx)
	return nil
}

func (p *handoverPort) deliveries() []JournalEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]JournalEntry(nil), p.delivered...)
}

func (p *handoverPort) Cards() *cardbook.Book                                   { return &p.cards }
func (p *handoverPort) FinishRecovered(JournalEntry) error                      { return nil }
func (p *handoverPort) RevokeDetachedGrant(context.Context, JournalEntry) error { return nil }
func (p *handoverPort) RestoreInteractions(context.Context)                     {}
func (p *handoverPort) ReconcileInterrupted(context.Context)                    {}
func (p *handoverPort) HistoryTimeout() time.Duration                           { return time.Second }
func (p *handoverPort) RetainDurableWaiting(context.Context, JournalEntry) (bool, error) {
	return false, nil
}

// A manager that starts to stop while it hands an approval result over keeps its writer lease until it has released
// it, so the next manager can neither take the lease nor deliver the same result again from the journal: the
// conversation is told the result once.
func TestJournalResultDeliveredOnceAcrossAStoppingManager(t *testing.T) {
	oldPool, nextPool := twoManagerPools(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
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
	stopRenewal, fence := dbpools.RenewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, ttl, sigterm, t.Logf)
	defer stopRenewal()
	old := newHandoverPort(t, oldPool, true)
	old.lease = fence.Context
	var oldJournal JournalFlow
	oldJournal.mu.Lock()
	if !oldJournal.loadLocked(old, ctx) {
		t.Fatal("the old manager could not load its journal")
	}
	oldJournal.journal.SetList([]JournalEntry{{ID: "ix_handover", MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval ix_handover is applied.", Finalized: true, UpdatedAt: time.Now().UTC()}})
	err = oldJournal.saveLocked(old, ctx)
	oldJournal.mu.Unlock()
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
		t.Fatalf("approval result delivered %d times (old manager %d, next manager %d), want once", got, len(old.deliveries()), len(next.deliveries()))
	}
}

// twoManagerPools opens two pools on one migrated database, as two manager processes on the same store have them.
func twoManagerPools(t *testing.T) (*db.DB, *db.DB) {
	t.Helper()
	url := pooltest.Migrated(t, db.ManagerSet, false)
	open := func() *db.DB {
		pool, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	return open(), open()
}

// An approval is applying when the old manager loses its writer lease. The next manager recovers the journal entry
// and tells the conversation the outcome is uncertain; when the old manager's operation then finishes, its result
// cannot be saved, so it must not be delivered either: two contradicting results (failed, then approved, under
// different once_ids no node can match up) would reach the same conversation. The old book keeps what is durable.
func TestJournalFinishedAfterTheLeaseWasLostDeliversNothing(t *testing.T) {
	oldPool, nextPool := twoManagerPools(t)
	ctx := t.Context()
	const ttl = 300 * time.Millisecond
	oldLease, err := dbpools.AcquireWriterLease(ctx, oldPool.AcquireManagerWriterLease, "old", ttl, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldPool.SetWriterLease(oldLease)
	run, sigterm := context.WithCancel(ctx)
	stopRenewal, fence := dbpools.RenewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, ttl, sigterm, t.Logf)
	defer stopRenewal()

	now := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{ID: "ix_lost_apply", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, Summary: "Deploy change", CreatedAt: now}
	old := newHandoverPort(t, oldPool, false)
	old.lease = fence.Context
	var oldJournal JournalFlow
	if err := oldJournal.Start(old, ctx, ix, time.Time{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := oldJournal.Applying(old, ctx, ix); err != nil {
		t.Fatalf("Applying: %v", err)
	}
	sigterm() // the old manager stops while the approved operation runs

	nextLease, err := nextPool.TakeoverManagerWriterLease(ctx, "next", ttl)
	if err != nil || nextLease.Epoch != oldLease.Epoch+1 {
		t.Fatalf("takeover: lease %+v, err %v", nextLease, err)
	}
	nextPool.SetWriterLease(nextLease)
	next := newHandoverPort(t, nextPool, false)
	var nextJournal JournalFlow
	nextJournal.recover(next, ctx)
	nextJournal.sends.Wait()

	oldJournal.Finished(old, ctx, ix, "approved", "Applied cleanly!", true)
	oldJournal.sends.Wait()
	oldJournal.DeliverResults(old) // a later pass (the retry timer) delivers nothing either

	if got := old.deliveries(); len(got) != 0 {
		t.Errorf("the old manager delivered %d result(s) it could not save: %+v", len(got), got)
	}
	if got := next.deliveries(); len(got) != 1 || got[0].Status != "failed" || !strings.Contains(got[0].Result, "outcome is uncertain") {
		t.Errorf("the next manager delivered %+v, want the one uncertain-outcome result", got)
	}
	oldJournal.mu.Lock()
	kept, found := oldJournal.journal.Record(ix)
	handled := oldJournal.journal.Handled(ix.ID)
	oldJournal.mu.Unlock()
	if !found || kept.Status != "applying" || kept.Result != "" || handled {
		t.Errorf("the old book after the refused save: entry %+v (found %v), handled %v; want the durable applying entry", kept, found, handled)
	}
}

// A result the store refuses is rolled back from the book and not delivered, by Finished or any later pass.
func TestJournalFinishedThatCannotSaveRollsBack(t *testing.T) {
	p := newHandoverPort(t, nil, false)
	ctx := t.Context()
	ix := proto.Interaction{ID: "ix_refused", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, Summary: "Deploy change",
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	var flow JournalFlow
	if err := flow.Start(p, ctx, ix, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := flow.Applying(p, ctx, ix); err != nil {
		t.Fatal(err)
	}
	flow.mu.Lock()
	before := slices.Clone(flow.journal.List())
	flow.mu.Unlock()

	p.MemStore().FailPuts(db.ErrWriterLeaseLost)
	flow.Finished(p, ctx, ix, "approved", "Applied!", true)
	flow.sends.Wait()
	p.MemStore().FailPuts(nil)
	flow.DeliverResults(p)

	flow.mu.Lock()
	after, handled := slices.Clone(flow.journal.List()), flow.journal.Handled(ix.ID)
	flow.mu.Unlock()
	if !reflect.DeepEqual(after, before) || handled {
		t.Errorf("the book after a refused save: %+v (handled %v), want it as before: %+v", after, handled, before)
	}
	if got := p.deliveries(); len(got) != 0 {
		t.Errorf("a result the store refused was delivered: %+v", got)
	}
}

// Every send first checks the lease fence and runs within it: once the fence ended, the result stays in the journal for
// the next manager.
func TestJournalDeliverResultsChecksTheLeaseFence(t *testing.T) {
	p := newHandoverPort(t, nil, false)
	ctx := t.Context()
	var flow JournalFlow
	flow.mu.Lock()
	if !flow.loadLocked(p, ctx) {
		t.Fatal("load")
	}
	flow.journal.SetList([]JournalEntry{{ID: "ix_fenced", MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval ix_fenced is applied.", Finalized: true, UpdatedAt: time.Now().UTC()}})
	if err := flow.saveLocked(p, ctx); err != nil {
		t.Fatal(err)
	}
	flow.mu.Unlock()

	gone, end := context.WithCancelCause(ctx)
	end(db.ErrWriterLeaseLost)
	p.lease = func() context.Context { return gone }
	flow.DeliverResults(p)
	if got := p.deliveries(); len(got) != 0 {
		t.Fatalf("delivered past an ended fence: %+v", got)
	}
	if _, found, err := flow.find(p, ctx, func(a JournalEntry) bool { return a.ID == "ix_fenced" }); err != nil || !found {
		t.Fatalf("the fenced result left the journal: found %v, err %v", found, err)
	}

	held, release := context.WithCancel(ctx)
	defer release()
	p.lease = func() context.Context { return held }
	flow.DeliverResults(p)
	if got := p.deliveries(); len(got) != 1 || p.sentWithin[0] != held {
		t.Fatalf("with the lease held: %d deliveries, want one within the fence's context", len(got))
	}
	if _, found, _ := flow.find(p, ctx, func(a JournalEntry) bool { return a.ID == "ix_fenced" }); found {
		t.Fatal("a delivered result stayed in the journal")
	}
}

// flakySettings is managerSettings whose next settings write fails with the error failNext gave, once.
type flakySettings struct {
	managerSettings
	mu   sync.Mutex
	fail error
}

func (s *flakySettings) failNext(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

func (s *flakySettings) PutSetting(ctx context.Context, key string, v any) error {
	s.mu.Lock()
	err := s.fail
	s.fail = nil
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.managerSettings.PutSetting(ctx, key, v)
}

// A result whose save fails for another reason than a lost lease (a busy pool, a dropped connection) stays in the book:
// the manager, which still holds its lease, delivers it once, and retiring it leaves nothing behind that the next
// manager would recover and report as an uncertain outcome.
func TestJournalFinishedThatFailsToSaveStillDelivers(t *testing.T) {
	pool, nextPool := twoManagerPools(t)
	ctx := t.Context()
	const ttl = 300 * time.Millisecond
	lease, err := dbpools.AcquireWriterLease(ctx, pool.AcquireManagerWriterLease, "running", ttl, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	pool.SetWriterLease(lease)
	run, stop := context.WithCancel(ctx)
	stopRenewal, fence := dbpools.RenewWriterLease(run, pool.RenewManagerWriterLease, pool.ReclaimManagerWriterLease, lease, ttl, stop, t.Logf)
	defer stopRenewal()
	st := &flakySettings{managerSettings: managerSettings{pool: pool}}
	p := newHandoverPort(t, nil, false)
	p.SetStore(st)
	p.lease = fence.Context

	ix := proto.Interaction{ID: "ix_flaky_save", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, Summary: "Deploy change",
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	var flow JournalFlow
	if err := flow.Start(p, ctx, ix, time.Time{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := flow.Applying(p, ctx, ix); err != nil {
		t.Fatalf("Applying: %v", err)
	}
	st.failNext(errors.Join(db.ErrPoolSaturated, errors.New("connection reset")))
	flow.Finished(p, ctx, ix, "approved", "Applied cleanly!", true)
	flow.sends.Wait()
	flow.DeliverResults(p) // a later pass delivers nothing more

	if got := p.deliveries(); len(got) != 1 || got[0].Status != "approved" || !strings.Contains(got[0].Result, "Applied cleanly!") {
		t.Fatalf("the running manager delivered %+v after a save that failed once, want the approved result once", got)
	}

	stop()
	stopRenewal()
	if err := pool.ReleaseManagerWriterLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	pool.SetWriterLease(nil)
	nextLease, err := dbpools.AcquireWriterLease(ctx, nextPool.AcquireManagerWriterLease, "next", ttl, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	nextPool.SetWriterLease(nextLease)
	next := newHandoverPort(t, nextPool, false)
	var nextJournal JournalFlow
	nextJournal.recover(next, ctx)
	nextJournal.sends.Wait()
	if got := next.deliveries(); len(got) != 0 {
		t.Errorf("the next manager delivered %+v for an approval already reported", got)
	}
}

// The delivery passes may be waited for while a result finishes and starts one (a stopping manager's drain does so):
// the race detector checks that this is safe.
func TestJournalSendsAwaitedWhileAResultFinishes(t *testing.T) {
	ctx := t.Context()
	for i := range 200 {
		p := newHandoverPort(t, nil, false)
		ix := proto.Interaction{ID: fmt.Sprintf("ix_wait_%d", i), MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
			Summary: "Deploy change", CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
		var flow JournalFlow
		if err := flow.Start(p, ctx, ix, time.Time{}); err != nil {
			t.Fatal(err)
		}
		var both sync.WaitGroup
		both.Go(func() { flow.Finished(p, ctx, ix, "approved", "Applied!", true) })
		both.Go(flow.sends.Wait)
		both.Wait()
		flow.sends.Wait()
		if got := p.deliveries(); len(got) != 1 {
			t.Fatalf("round %d: %d deliveries, want 1", i, len(got))
		}
	}
}

// Once the stop began, no delivery pass starts: a result that finishes then stays in the journal, durable, for the next
// manager to deliver.
func TestJournalSendsStartNoneOnceStopped(t *testing.T) {
	p := newHandoverPort(t, nil, false)
	ctx := t.Context()
	ix := proto.Interaction{ID: "ix_after_stop", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, Summary: "Deploy change",
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	var flow JournalFlow
	if err := flow.Start(p, ctx, ix, time.Time{}); err != nil {
		t.Fatal(err)
	}
	flow.sends.Stop()
	flow.Finished(p, ctx, ix, "approved", "Applied!", true)
	flow.sends.Wait()
	if got := p.deliveries(); len(got) != 0 {
		t.Fatalf("delivered after the stop began: %+v", got)
	}
	var stored []JournalEntry
	if _, err := p.MemStore().Setting(ctx, JournalSetting, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].Status != "approved" || !strings.Contains(stored[0].Result, "Applied!") {
		t.Fatalf("the journal holds %+v, want the approved result for the next manager", stored)
	}
}

type failingSettingStore struct {
	platform.Store
}

func (s *failingSettingStore) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("journal read failed")
}

type gateFinishPort struct {
	*handoverPort
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *gateFinishPort) FinishRecovered(JournalEntry) error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	return nil
}

func TestRecoveryRetryOpensDeliveryOnlyAfterFirstBatch(t *testing.T) {
	ctx := context.Background()

	failing := newHandoverPort(t, nil, false)
	failing.SetStore(&failingSettingStore{})
	var failedRead JournalFlow
	failedRead.recover(failing, ctx)
	failedRead.mu.Lock()
	recovering, done, retry := failedRead.recovering, failedRead.recoveryDone, failedRead.recoveryRetry
	failedRead.mu.Unlock()
	if !recovering || done || !retry {
		t.Fatalf("failed first read flags = recovering:%v done:%v retry:%v, want true/false/true", recovering, done, retry)
	}

	port := &gateFinishPort{
		handoverPort: newHandoverPort(t, nil, false),
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	var flow JournalFlow
	flow.mu.Lock()
	if !flow.loadLocked(port, ctx) {
		flow.mu.Unlock()
		t.Fatal("load journal")
	}
	flow.journal.SetList([]JournalEntry{{
		ID: "ix_recovery_gate", MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval ix_recovery_gate is applied.", Finalized: true, UpdatedAt: time.Now().UTC(),
	}})
	if err := flow.saveLocked(port, ctx); err != nil {
		flow.mu.Unlock()
		t.Fatal(err)
	}
	flow.mu.Unlock()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		flow.recover(port, ctx)
	}()
	select {
	case <-port.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach the batch finish")
	}
	if got := port.deliveries(); len(got) != 0 {
		t.Fatalf("delivery opened before the whole batch finished: %d results", len(got))
	}
	close(port.release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not finish after releasing the batch")
	}
	if got := port.deliveries(); len(got) != 1 || got[0].ID != "ix_recovery_gate" {
		t.Fatalf("deliveries = %+v, want the one recovered result", got)
	}
	flow.mu.Lock()
	recovering, done = flow.recovering, flow.recoveryDone
	flow.mu.Unlock()
	if recovering || !done {
		t.Fatalf("recovery flags after batch: recovering:%v done:%v, want false/true", recovering, done)
	}
}
