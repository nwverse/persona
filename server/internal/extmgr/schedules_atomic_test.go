package extmgr

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// scheduleListGateStore wraps the in-memory schedule store and parks the first full-list call (extension == "")
// after signaling listed. It reproduces the uninstall/rename interleaving the round-3 GPT review found
// (#22929): reconcile has taken its registry snapshot — the extension still looks runnable — but has not yet
// read the rows when the registry change hook deletes them. The gate blocks inside the list call, before
// reconcile takes its operation lock, so the uninstall's delete runs in the snapshot/list gap exactly as in
// production.
type scheduleListGateStore struct {
	*memScheduleStore
	once    sync.Once
	listed  chan struct{}
	release chan struct{}
}

func (g *scheduleListGateStore) ExtensionSchedules(ctx context.Context, extension string) ([]db.ExtensionScheduleRow, error) {
	if extension == "" {
		g.once.Do(func() {
			close(g.listed)
			<-g.release
		})
	}
	return g.memScheduleStore.ExtensionSchedules(ctx, extension)
}

// scheduleArmGateStore wraps the in-memory store and parks the first Arm for the target key after signaling
// armEntered. It lets a test observe reconcile while it holds the scheduler's operation lock inside the arm phase.
type scheduleArmGateStore struct {
	*memScheduleStore
	once       sync.Once
	armExt     string
	armContrib string
	armEntered chan struct{}
	releaseArm chan struct{}
}

func (g *scheduleArmGateStore) ArmExtensionSchedule(ctx context.Context, row db.ExtensionScheduleRow) error {
	if row.Extension == g.armExt && row.Contribution == g.armContrib {
		g.once.Do(func() {
			close(g.armEntered)
			<-g.releaseArm
		})
	}
	return g.memScheduleStore.ArmExtensionSchedule(ctx, row)
}

// waitScheduleTestDone waits for a goroutine driving a scheduler call to finish, failing the test on a bounded
// timeout instead of hanging the package. It uses a channel select, never a fixed sleep (the sleep ratchet holds
// this package's new test files at zero time.Sleep calls).
func waitScheduleTestDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestScheduleReconcileUninstallDeleteAtomic retains the blocking interleaving from the #22929 round-3 review.
// An in-flight reconcile snapshots an installed schedule extension, then the real uninstall route runs the
// registry Change hook and deletes the extension's rows before reconcile lists them. Before the fix reconcile
// re-armed its stale snapshot and resurrected a live extension_schedules row after the successful uninstall; the
// next reconciliation only paused that orphan, so it persisted. The fix revalidates the live registry before
// arming and serializes the arm/pause phase with the delete on the scheduler's operation lock, so the delete is
// the authoritative transition and no row survives.
func TestScheduleReconcileUninstallDeleteAtomic(t *testing.T) {
	h, _ := extensionTestHub(t)
	s, mem, _ := newTestScheduleScheduler(t, h)
	const id = "sched-atomic-uninstall"
	installScheduleForTest(t, h, id, `[{"id":"job","title":"Job","every_minutes":5}]`)
	ctx := context.Background()
	key := scheduleKey(id, "job")

	// Arm the stable row first, as in a running hub.
	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[key]; !ok {
		t.Fatal("setup reconcile did not arm the job")
	}

	gate := &scheduleListGateStore{
		memScheduleStore: mem,
		listed:           make(chan struct{}),
		release:          make(chan struct{}),
	}
	s.setStore(gate)

	recDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(recDone)
	}()
	<-gate.listed // the snapshot walk is done; reconcile is parked at the row list

	// The real uninstall: it removes the registry entry and invokes the Change hook whose delete must win.
	code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/"+id+"/-/", h.cfg.Token, "")
	if code != 200 {
		t.Fatalf("uninstall: %d %v", code, out)
	}

	close(gate.release)
	waitScheduleTestDone(t, recDone, "the in-flight reconcile after the list gate released")

	if rows, err := mem.ExtensionSchedules(ctx, id); err != nil {
		t.Fatal(err)
	} else if len(rows) != 0 {
		t.Fatalf("uninstall rows were resurrected by the in-flight reconcile: %+v", rows)
	}
	if rows := scheduleRowMap(t, mem); len(rows) != 0 {
		t.Fatalf("no schedule row may survive the uninstall, got %+v", rows)
	}
}

// TestScheduleReconcileDeleteSerializesWithReconcile proves the dedicated operation lock: while reconcile is
// inside its arm phase (blocked in the instrumented Arm and therefore holding opMu), the uninstall/rename delete
// path blocks on the same lock. The test observes the held lock with TryLock, releases the arm, and joins both
// paths; the delete then runs last and leaves no row. This is the same delete call the rename hook makes for the
// old id, so the rename ordering is serialized by the same guarantee.
func TestScheduleReconcileDeleteSerializesWithReconcile(t *testing.T) {
	h, _ := extensionTestHub(t)
	s, mem, _ := newTestScheduleScheduler(t, h)
	const id = "sched-atomic-lock"
	installScheduleForTest(t, h, id, `[{"id":"job","title":"Job","every_minutes":5}]`)
	ctx := context.Background()
	key := scheduleKey(id, "job")

	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[key]; !ok {
		t.Fatal("setup reconcile did not arm the job")
	}
	// Remove the row so the racing reconcile takes the no-row arm path and reaches the gated Arm.
	if err := mem.DeleteExtensionSchedules(ctx, id); err != nil {
		t.Fatal(err)
	}

	gate := &scheduleArmGateStore{
		memScheduleStore: mem,
		armExt:           id,
		armContrib:       "job",
		armEntered:       make(chan struct{}),
		releaseArm:       make(chan struct{}),
	}
	s.setStore(gate)

	recDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(recDone)
	}()
	<-gate.armEntered // reconcile is inside Arm, holding s.opMu

	delDone := make(chan struct{})
	go func() {
		h.deleteExtensionSchedules(ctx, id)
		close(delDone)
	}()

	// Deterministic mutual-exclusion check: the parked reconcile owns the operation lock.
	if s.opMu.TryLock() {
		s.opMu.Unlock()
		t.Fatal("reconcile must hold the schedule operation lock across the arm/pause phase")
	}

	close(gate.releaseArm)
	waitScheduleTestDone(t, recDone, "the locked reconcile")
	waitScheduleTestDone(t, delDone, "the serialized delete after reconcile released the lock")

	if rows := scheduleRowMap(t, mem); len(rows) != 0 {
		t.Fatalf("the serialized delete must be the last writer and remove the armed row, got %+v", rows)
	}
}
