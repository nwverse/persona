package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// dueIn is how long until the digest scheduler would take g again at now, with no gather window and no cooldown
// after the last message: only the signal's own hold counts.
func dueIn(t *testing.T, g superviseSignal, now time.Time) time.Duration {
	t.Helper()
	wait, ok := digestWait(now, time.Time{}, []superviseSignal{g}, superviseTimings{})
	if !ok {
		t.Fatalf("no due time for %+v", g)
	}
	return wait
}

func pendingSignal(s *Service, g superviseSignal) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.pending[g.id()]
	return cur, ok
}

// An idle that screening puts back because its Agent's native wakeup is still to come must not be due again at once:
// restoring it also gives back the last-message time, so without a hold the digest timer takes it straight back,
// rechecks the same wake and puts it back again, many times a second for as long as the wake is away.
func TestScreenedIdleWithFutureWakeIsHeld(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	wake := now.Add(time.Hour)
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: wake}
	f.setSessions("box", c)
	s.todos.mu.Lock()
	copy := copyTodoLocked(&todo)
	s.todos.todos[todo.ID] = &copy
	s.todos.mu.Unlock()
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID, At: now.Add(-time.Minute)}
	report := superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "report-1", Machine: "box", Session: c.SessionID, At: now.Add(-time.Minute)}

	got := s.screenMechanicalSignals(context.Background(), []superviseSignal{report, idle}, now, now.Add(-time.Minute))
	if len(got) != 1 || got[0].Kind != sigReport {
		t.Fatalf("the future wakeup did not defer the report's idle sibling: %+v", got)
	}
	held, ok := pendingSignal(s, idle)
	if !ok {
		t.Fatal("the deferred idle was not put back for a later recheck")
	}
	if wait := dueIn(t, held, now); wait < superviseDeferMin {
		t.Fatalf("the deferred idle is due again in %s, want a hold of at least %s", wait, superviseDeferMin)
	}
	if wait := dueIn(t, held, now); wait > time.Hour {
		t.Fatalf("the hold %s outlasts the wake at %s", wait, wake)
	}

	// The watch raising the same stretch again must not clear the hold.
	s.signalReplacing(nil, idle)
	again, ok := pendingSignal(s, idle)
	if !ok {
		t.Fatal("the re-raised idle is not pending")
	}
	if wait := dueIn(t, again, now); wait < superviseDeferMin {
		t.Fatalf("raising the same idle again released it after %s", wait)
	}
}

// While the wakeup's own turn runs the recheck has no wake time to wait for (retry is now): each attempt backs off,
// doubling, so the idle is neither due at once nor rechecked at a fixed rapid rate.
func TestScreenedIdleDuringWakeupTurnBacksOff(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	c.Status, c.State = proto.StatusWorking, proto.StateWorking
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-5 * time.Second)}
	f.setSessions("box", c)
	s.todos.mu.Lock()
	copy := copyTodoLocked(&todo)
	s.todos.todos[todo.ID] = &copy
	s.todos.mu.Unlock()
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID, At: now.Add(-time.Minute)}

	var holds []time.Duration
	at := now
	for range 3 {
		cur, ok := pendingSignal(s, idle)
		if !ok {
			cur = idle
		}
		if got := s.screenMechanicalSignals(context.Background(), []superviseSignal{cur}, at, at.Add(-time.Minute)); len(got) != 0 {
			t.Fatalf("the stale idle was released during its wakeup turn: %+v", got)
		}
		held, ok := pendingSignal(s, idle)
		if !ok {
			t.Fatal("the wakeup turn's stale idle was not put back for a later recheck")
		}
		wait := dueIn(t, held, at)
		holds = append(holds, wait)
		at = at.Add(wait)
	}
	if holds[0] < superviseDeferMin || holds[1] <= holds[0] || holds[2] <= holds[1] || holds[2] > superviseDeferMax {
		t.Fatalf("holds %v: want a backoff from %s doubling up to %s", holds, superviseDeferMin, superviseDeferMax)
	}
}

// A signal that needs delivery-time revalidation is put back untold while its recipient is busy. It waits out a
// backoff instead of being due again at once, which kept the digest retrying (and writing the outbox) in a tight loop
// until the recipient's turn ended.
func TestBusyRecipientRevalidationSignalIsHeld(t *testing.T) {
	s, f, task := newPRConflictTask(t, &memStore{})
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := context.Background()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	if err := s.applyPRStatus(ctx, task, TodoPRStatus{
		URL: task.PRURL, State: "open", HeadOID: "head-busy", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	g, ok := pendingPRConflict(s, task.ID)
	if !ok {
		t.Fatal("no pending PR conflict signal")
	}
	now := time.Now()
	if s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", now, time.Time{}) {
		t.Fatal("a revalidation signal went to a busy recipient")
	}
	if q := s.queuedFor("conv1"); q != 0 {
		t.Fatalf("the revalidation signal was queued: %d", q)
	}
	held, ok := pendingPRConflict(s, task.ID)
	if !ok {
		t.Fatal("the revalidation signal was not put back")
	}
	if wait := dueIn(t, held, now); wait < superviseDeferMin {
		t.Fatalf("the put-back signal is due again in %s, want a hold of at least %s", wait, superviseDeferMin)
	}

	// Listed still in its turn, the recipient keeps the hold; listed out of it, the hold ends at once rather than
	// after the backoff.
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	s.drainRelays("server", []proto.Session{busy})
	if g, _ := pendingPRConflict(s, task.ID); dueIn(t, g, now) < superviseDeferMin {
		t.Fatal("a recipient still in its turn released the hold")
	}
	idle := busy
	idle.Status = proto.StatusIdle
	s.drainRelays("server", []proto.Session{idle})
	released, ok := pendingPRConflict(s, task.ID)
	if !ok {
		t.Fatal("the held signal is no longer pending")
	}
	if wait := dueIn(t, released, now); wait != 0 {
		t.Fatalf("the recipient's turn ended but the signal still waits %s", wait)
	}
}
