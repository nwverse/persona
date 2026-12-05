package extmgr

// Regression tests for the round-controller blocking findings on PR #23098 (slice T13402-9):
//
//   - TestScheduleSettleOffPauseWinsBehindArmGate: the atomic pause/re-arm fencing race. settleOff used to read the
//     rows before taking opMu and skip its Pause when that stale snapshot showed the row already paused; a
//     reconcile Arm blocked inside the store call (holding opMu) could clear the pause first, after which the
//     disable hook consumed the stale flag and returned from SetEnabled(false) with the row unpaused. The hook now
//     issues the idempotent pause unconditionally for every off/identity-changed key under the opMu ordering.
//   - TestScheduleReadinessUnknownKeepsDurableRetry: a one-shot secret-store error during the post-call readiness
//     read used to look like a non-empty Registry.Missing (not runnable), so planFinish dropped the durable retry
//     and Finish cleared run_id/attempt. Readiness is now tri-state; unknown keeps the durable occurrence open and
//     the next due claim re-dispatches the same run id at attempt 2.
//   - TestScheduleReadinessUnknownBlocksPreCallClaim: an unknown readiness answer at the runDue fence skips the
//     claim entirely (no call, no row mutation, no pause/close) and dispatch proceeds once readiness recovers.
//   - TestScheduleReconcileUnknownReadinessLeavesRowsUntouched: reconcile must not pause or re-arm rows of an
//     extension whose readiness read failed transiently; the next healthy reconcile rebinds.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// schedulePauseRaceGateStore wraps the in-memory schedule store and deterministically orders the finding-1
// interleaving: the first target Arm after installation parks after signaling armEntered (the reconcile holds
// opMu while parked); the wrapper's second full-list call is the disable hook's pre-lock settleOff list, which
// closes settleListed while the Arm is still blocked and the row is still paused in the store.
type schedulePauseRaceGateStore struct {
	*memScheduleStore
	target        db.ExtensionScheduleKey
	armOnce       sync.Once
	armEntered    chan struct{}
	releaseArm    chan struct{}
	settleListed  chan struct{}
	fullListCalls atomic.Int32
}

func (g *schedulePauseRaceGateStore) ExtensionSchedules(ctx context.Context, extension string) ([]db.ExtensionScheduleRow, error) {
	rows, err := g.memScheduleStore.ExtensionSchedules(ctx, extension)
	if extension == "" && g.fullListCalls.Add(1) == 2 {
		close(g.settleListed)
	}
	return rows, err
}

func (g *schedulePauseRaceGateStore) ArmExtensionSchedule(ctx context.Context, row db.ExtensionScheduleRow) error {
	if row.ExtensionScheduleKey == g.target {
		g.armOnce.Do(func() {
			close(g.armEntered)
			<-g.releaseArm
		})
	}
	return g.memScheduleStore.ArmExtensionSchedule(ctx, row)
}

// TestScheduleSettleOffPauseWinsBehindArmGate reproduces the Arm-gated disable→enable interleaving and pins the
// persistent-off/no-catch-up contract end to end.
func TestScheduleSettleOffPauseWinsBehindArmGate(t *testing.T) {
	h, _ := extensionTestHub(t)
	h.opts.Timezone = func() string { return "UTC" }
	s, mem, clk := newTestScheduleScheduler(t, h)
	const id = "sched-pause-race"
	key := bindScheduleFixture(t, h, s, id,
		`[{"id":"job","title":"Job","every_minutes":5}]`, scheduleRunFixtureOpts{})
	ctx := context.Background()

	// Leave the row paused from a real disable, then enabled again so the next reconcile has a paused row to Arm.
	if err := h.extensions.reg.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if row := memScheduleRow(t, mem, key); row.PausedAt.IsZero() {
		t.Fatalf("precondition: the disable hook must have paused the row: %+v", row)
	}

	gate := &schedulePauseRaceGateStore{
		memScheduleStore: mem,
		target:           key,
		armEntered:       make(chan struct{}),
		releaseArm:       make(chan struct{}),
		settleListed:     make(chan struct{}),
	}
	s.setStore(gate)

	reconcileDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(reconcileDone)
	}()
	select {
	case <-gate.armEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("the gated reconcile never entered Arm")
	}

	disableDone := make(chan error, 1)
	go func() { disableDone <- h.extensions.reg.SetEnabled(ctx, id, false, "test") }()
	select {
	case <-gate.settleListed:
		// The disable hook has snapshotted the still-paused row and is waiting for opMu behind the gated Arm.
	case <-time.After(10 * time.Second):
		t.Fatal("the disable hook did not list the paused row")
	}
	close(gate.releaseArm)
	waitScheduleTestDone(t, reconcileDone, "the gated reconcile")
	select {
	case err := <-disableDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SetEnabled(false) did not return after the racing settle pass")
	}

	row := memScheduleRow(t, mem, key)
	if row.PausedAt.IsZero() {
		t.Fatalf("the racing disable left the row unpaused after Arm cleared the pause: %+v", row)
	}
	if !row.NextDue.IsZero() {
		t.Fatalf("the durable pause must clear next_due: %+v", row)
	}

	// A later enable must re-arm from the enable instant, never reuse the overdue/raced next_due.
	clk.advance(10 * time.Minute)
	if err := h.extensions.reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	s.reconcile(ctx)
	row = memScheduleRow(t, mem, key)
	if !row.PausedAt.IsZero() {
		t.Fatalf("the re-enabled row must be armed (pause cleared) by reconcile: %+v", row)
	}
	if want := clk.now().Add(5 * time.Minute); !row.NextDue.Equal(want) {
		t.Fatalf("enable did not re-arm from now: next_due=%v want=%v", row.NextDue, want)
	}
}

// scheduleFlakySecretStore wraps the in-memory extension store and injects transient ExtensionSecrets failures.
// failN fails the next failN reads (one-shot regression); failAll fails every read while armed (unknown fence and
// reconcile tests). The underlying store keeps the fixture's healthy answer once the failures are consumed.
type scheduleFlakySecretStore struct {
	*extensionStore
	mu      sync.Mutex
	failN   int
	failAll bool
	failMsg string
}

func (s *scheduleFlakySecretStore) ExtensionSecrets(ctx context.Context, id string) (map[string]string, error) {
	s.mu.Lock()
	switch {
	case s.failAll:
		msg := s.failMsg
		s.mu.Unlock()
		if msg == "" {
			msg = "temporary readiness read failure"
		}
		return nil, errors.New(msg)
	case s.failN > 0:
		s.failN--
		msg := s.failMsg
		s.mu.Unlock()
		if msg == "" {
			msg = "temporary readiness read failure"
		}
		return nil, errors.New(msg)
	}
	s.mu.Unlock()
	return s.extensionStore.ExtensionSecrets(ctx, id)
}

func (s *scheduleFlakySecretStore) armOne() {
	s.mu.Lock()
	s.failN = 1
	s.mu.Unlock()
}

func (s *scheduleFlakySecretStore) armAll() {
	s.mu.Lock()
	s.failAll = true
	s.mu.Unlock()
}

func (s *scheduleFlakySecretStore) disarm() {
	s.mu.Lock()
	s.failAll = false
	s.failN = 0
	s.mu.Unlock()
}

// newReadinessScheduler builds a Manager whose registry secret store is the flaky wrapper, starts the extensions
// registry and installs/binds a durable every-5 schedule fixture. The flaky store starts healthy.
func newReadinessScheduler(t *testing.T, id, schedulesJSON string) (*Manager, *scheduler, *memScheduleStore, *scheduleTestClock, *scheduleFlakySecretStore, db.ExtensionScheduleKey) {
	t.Helper()
	h := newTestManager(t)
	flaky := &scheduleFlakySecretStore{extensionStore: newExtensionStore()}
	h.store = flaky
	h.opts.Lang = func() i18n.Lang { return i18n.En }
	h.opts.Timezone = func() string { return "UTC" }
	startTestExtensions(t, h)
	s, mem, clk := newTestScheduleScheduler(t, h)
	key := bindScheduleFixture(t, h, s, id, schedulesJSON, scheduleRunFixtureOpts{})
	return h, s, mem, clk, flaky, key
}

// TestScheduleReadinessUnknownKeepsDurableRetry is the one-shot readiness-error regression: the attempt-1 call
// returns an unknown interruption while the post-call readiness read hits a transient secret-store error. The
// durable occurrence must stay open with its same run id and attempt 1 and a scheduled retry; after the error is
// consumed and the retry delay passes, runDue dispatches the same run id at attempt 2 and it succeeds.
func TestScheduleReadinessUnknownKeepsDurableRetry(t *testing.T) {
	_, s, mem, clk, flaky, key := newReadinessScheduler(t, "sched-ready-retry",
		`[{"id":"job","title":"Job","every_minutes":5,"durable":true}]`)
	base := clk.now()
	forceMemScheduleNextDue(mem, key, base)

	var calls atomic.Int32
	s.call = func(_ context.Context, _ *hubExtension, p wire.ScheduleRunParams) error {
		n := calls.Add(1)
		if n == 1 {
			// Arm the one-shot readiness failure so the post-call finalize read observes unknown.
			flaky.armOne()
			if p.Attempt != 1 || p.Run == "" {
				t.Fatalf("attempt-1 params = %+v", p)
			}
			return errors.New("interrupted transport")
		}
		if p.Attempt != 2 {
			t.Fatalf("retry params attempt = %d, want 2 (run %s)", p.Attempt, p.Run)
		}
		return nil
	}

	s.runDue(context.Background())
	row := waitScheduleRowRecords(t, s, mem, key, 1)
	if calls.Load() != 1 {
		t.Fatalf("attempt-1 calls = %d, want 1", calls.Load())
	}
	if row.RunID == "" || row.Attempt != 1 {
		t.Fatalf("unknown readiness must retain the durable occurrence (run id/attempt 1): %+v", row)
	}
	runID := row.RunID
	if want := base.Add(scheduleRetryAfter); !row.NextDue.Equal(want) {
		t.Fatalf("retry next_due = %v, want %v", row.NextDue, want)
	}
	if row.LeaseToken != "" {
		t.Fatalf("the fenced finish must release the lease: %+v", row)
	}
	recs := scheduleDecodeRecords(t, row.Runs)
	if len(recs) != 1 || recs[0].Status != extwire.ExtensionScheduleRunStatusInterrupted || recs[0].Attempt != 1 {
		t.Fatalf("attempt-1 record = %s", row.Runs)
	}

	// Readiness recovered (the one-shot error was consumed); the retry delay has passed.
	clk.advance(scheduleRetryAfter + time.Second)
	s.runDue(context.Background())
	row = waitScheduleRowRecords(t, s, mem, key, 2)
	if calls.Load() != 2 {
		t.Fatalf("total calls = %d, want 2 (attempt 1 interrupted + attempt 2 ok)", calls.Load())
	}
	recs = scheduleDecodeRecords(t, row.Runs)
	if len(recs) != 2 {
		t.Fatalf("history = %s", row.Runs)
	}
	if recs[0].Run != extwire.ExtensionScheduleRunID(runID) || recs[0].Attempt != 2 ||
		recs[0].Status != extwire.ExtensionScheduleRunStatusOk {
		t.Fatalf("attempt-2 record = %+v, want ok attempt 2 of retained run %s", recs[0], runID)
	}
	if recs[1].Run != extwire.ExtensionScheduleRunID(runID) || recs[1].Attempt != 1 ||
		recs[1].Status != extwire.ExtensionScheduleRunStatusInterrupted {
		t.Fatalf("attempt-1 record = %+v, want interrupted attempt 1 of %s", recs[1], runID)
	}
}

// TestScheduleReadinessUnknownBlocksPreCallClaim proves unknown readiness at the runDue fence blocks the claim:
// no schedule.run call, no lease, no occurrence and the forced due pointer is untouched. Once the store recovers
// the same due occurrence is claimed and runs.
func TestScheduleReadinessUnknownBlocksPreCallClaim(t *testing.T) {
	_, s, mem, clk, flaky, key := newReadinessScheduler(t, "sched-ready-block",
		`[{"id":"job","title":"Job","every_minutes":5,"durable":true}]`)
	base := clk.now()
	forceMemScheduleNextDue(mem, key, base)

	var calls atomic.Int32
	s.call = func(context.Context, *hubExtension, wire.ScheduleRunParams) error {
		calls.Add(1)
		return nil
	}

	flaky.armAll()
	s.runDue(context.Background())
	if calls.Load() != 0 {
		t.Fatalf("unknown readiness authorized %d pre-call dispatch(es)", calls.Load())
	}
	if got := s.scheduleInflight(); got != 0 {
		t.Fatalf("unknown readiness left %d run slot(s) reserved", got)
	}
	row := memScheduleRow(t, mem, key)
	if row.RunID != "" || row.LeaseToken != "" || memScheduleRecordCount(t, row) != 0 {
		t.Fatalf("the blocked claim must leave the row untouched: %+v", row)
	}
	if !row.NextDue.Equal(base) {
		t.Fatalf("the due pointer moved while readiness unknown: next_due=%v want %v", row.NextDue, base)
	}

	flaky.disarm()
	s.runDue(context.Background())
	row = waitScheduleRowRecords(t, s, mem, key, 1)
	if calls.Load() != 1 {
		t.Fatalf("after recovery calls = %d, want 1", calls.Load())
	}
	recs := scheduleDecodeRecords(t, row.Runs)
	if len(recs) != 1 || recs[0].Status != extwire.ExtensionScheduleRunStatusOk || recs[0].Attempt != 1 {
		t.Fatalf("the recovered occurrence record = %s", row.Runs)
	}
}

// TestScheduleReconcileUnknownReadinessLeavesRowsUntouched pins the reconcile half of tri-state readiness: while
// the readiness store fails, reconcile must neither arm nor pause the extension's rows (the healthy row stays
// unpaused with its armed next_due); after recovery the next reconcile rebinds the job.
func TestScheduleReconcileUnknownReadinessLeavesRowsUntouched(t *testing.T) {
	_, s, mem, clk, flaky, key := newReadinessScheduler(t, "sched-ready-reconcile",
		`[{"id":"job","title":"Job","every_minutes":5}]`)
	armedDue := clk.now().Add(5 * time.Minute)
	if row := memScheduleRow(t, mem, key); !row.NextDue.Equal(armedDue) || !row.PausedAt.IsZero() {
		t.Fatalf("precondition: the fixture reconcile armed the row from now+5m: %+v", row)
	}

	flaky.armAll()
	s.reconcile(context.Background())
	row := memScheduleRow(t, mem, key)
	if !row.PausedAt.IsZero() {
		t.Fatalf("unknown readiness must not pause the healthy row: %+v", row)
	}
	if !row.NextDue.Equal(armedDue) {
		t.Fatalf("unknown readiness must not rewrite next_due: %v want %v", row.NextDue, armedDue)
	}

	flaky.disarm()
	s.reconcile(context.Background())
	if epoch := scheduleBoundEpoch(t, s, key); epoch == 0 {
		t.Fatal("the healthy reconcile after recovery must rebind the job at a non-zero epoch")
	}
	row = memScheduleRow(t, mem, key)
	if !row.PausedAt.IsZero() || !row.NextDue.Equal(clk.now().Add(5*time.Minute)) {
		t.Fatalf("the recovered reconcile must keep the armed row: %+v", row)
	}
}
