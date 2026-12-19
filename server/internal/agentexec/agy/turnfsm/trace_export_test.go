package turnfsm_test

import (
	"os"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
)

// traceSnap is the before/after projection the JSONL checker reasons about.
// qlen is the strictly-queued FIFO length (the TLA `queue` variable), not the
// total ledger count.
type traceSnap struct {
	gen     int
	marker  int
	applied int
	compGen int
	qlen    int
}

func snapOf(g *turnfsm.TurnGeneration, q *turnfsm.DispatchQueue) traceSnap {
	return traceSnap{
		gen:     int(g.Current()),
		marker:  int(g.Marker().Gen),
		applied: int(g.Applied()),
		compGen: int(g.Completion().Gen),
		qlen:    len(q.QueuedOrder()),
	}
}

// TestTraceExport drives one deterministic, end-to-end lifecycle through the
// real kernel and records every edge through the optional TraceRecorder.
//
// The recorder is a no-op unless AGY_TRACE_OUT is set, so the test is safe to
// run in the ordinary suite: it still asserts the kernel invariants. The CI
// path gate runs it with AGY_TRACE_OUT pointing at a temp JSONL and then runs
// scripts/ci/agy_trace_check.py trace on the result. The scenario deliberately
// covers the #35511 defect sites: a background marker settled at generation 1
// must be atomically cleared by Steer, the Send-Now escape admits the preserved
// head, the unsafe (permission-ask) arm is the sole fixed-model rejection, and
// a crash boundary restores the in-flight head at the front of the FIFO.
func TestTraceExport(t *testing.T) {
	rec := turnfsm.NewEnvRecorder()
	if rec != nil {
		t.Cleanup(func() { _ = rec.Close() })
		// Fixed scenario tag so a violation can be replayed; AGY_TRACE_SEED
		// lets a caller override it.
		seed := int64(35511)
		if raw := os.Getenv("AGY_TRACE_SEED"); raw != "" {
			if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
				seed = parsed
			}
		}
		rec.SetSeed(seed)
	}

	emit := func(edge turnfsm.Edge, before, after traceSnap, mutate func(*turnfsm.TraceEvent)) {
		ev := turnfsm.TraceEvent{
			Edge:           edge,
			GenBefore:      turnfsm.Round(before.gen),
			GenAfter:       turnfsm.Round(after.gen),
			MarkerBefore:   turnfsm.Round(before.marker),
			MarkerAfter:    turnfsm.Round(after.marker),
			QueueLenBefore: before.qlen,
			QueueLenAfter:  after.qlen,
			AppliedBefore:  turnfsm.Round(before.applied),
			AppliedAfter:   turnfsm.Round(after.applied),
			CompletionGen:  turnfsm.Round(after.compGen),
		}
		if mutate != nil {
			mutate(&ev)
		}
		rec.Record(ev)
	}

	q := turnfsm.NewDispatchQueue()
	g := turnfsm.NewTurnGeneration()

	// --- Enqueue two inputs -------------------------------------------------
	before := snapOf(g, q)
	if _, reason := q.Enqueue("msg-01", "cm-1"); reason != turnfsm.QueueOK {
		t.Fatalf("enqueue msg-01: %v", reason)
	}
	after := snapOf(g, q)
	emit(turnfsm.EdgeEnqueue, before, after, func(ev *turnfsm.TraceEvent) { ev.FG = "idle" })

	before = snapOf(g, q)
	if _, reason := q.Enqueue("msg-02", "cm-2"); reason != turnfsm.QueueOK {
		t.Fatalf("enqueue msg-02: %v", reason)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeEnqueue, before, after, func(ev *turnfsm.TraceEvent) { ev.FG = "idle" })

	// --- Admit the fresh head (generation 1) --------------------------------
	before = snapOf(g, q)
	head, reason := q.DispatchHead()
	if reason != turnfsm.QueueOK || head.ID != "msg-01" {
		t.Fatalf("dispatch head: id=%q reason=%v", head.ID, reason)
	}
	if got := g.AdmitFresh(); got != 1 {
		t.Fatalf("AdmitFresh gen = %d, want 1", got)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeAdmitFresh, before, after, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "active", "none"
	})

	// --- Background-held settle leaves an aligned marker at gen 1 -----------
	before = snapOf(g, q)
	if marker := g.Settle(11, true); marker.Gen != 1 {
		t.Fatalf("background settle marker gen = %d, want 1", marker.Gen)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeTsSettle, before, after, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "idle", "run"
	})

	// --- Go applies the durable completion exactly once ---------------------
	before = snapOf(g, q)
	applied := g.ApplyRecorded()
	if !applied.Accepted || applied.Applied != 1 {
		t.Fatalf("ApplyRecorded = %+v, want accepted gen 1", applied)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeGoApply, before, after, func(ev *turnfsm.TraceEvent) {
		ev.Decision = "applied"
	})

	// --- Idempotent replay is a duplicate, not a second move ----------------
	before = snapOf(g, q)
	dup := g.Apply(1)
	if !dup.Accepted || !dup.Duplicate {
		t.Fatalf("re-apply = %+v, want duplicate", dup)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeGoApply, before, after, func(ev *turnfsm.TraceEvent) {
		ev.Decision, ev.Reason = "duplicate", string(turnfsm.ReasonDuplicate)
	})

	// --- Steer to msg-02: round advances and the stale marker is gone -------
	before = snapOf(g, q)
	if head, reason := q.DispatchHead(); reason != turnfsm.QueueOK || head.ID != "msg-02" {
		t.Fatalf("steer dispatch: id=%q reason=%v", head.ID, reason)
	}
	if got := g.Steer(); got != 2 {
		t.Fatalf("Steer gen = %d, want 2", got)
	}
	if g.Marker().Active() {
		t.Fatalf("Steer left stale marker %+v", g.Marker())
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeSteer, before, after, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "active", "none"
	})

	// --- A third input waits while the turn is active ----------------------
	before = snapOf(g, q)
	if _, reason := q.Enqueue("msg-03", "cm-3"); reason != turnfsm.QueueOK {
		t.Fatalf("enqueue msg-03: %v", reason)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeEnqueue, before, after, func(ev *turnfsm.TraceEvent) { ev.FG = "active" })

	// --- Send-Now escape: unsafe-but-cancellable wait cancels and admits ----
	before = snapOf(g, q)
	decision := turnfsm.DecideSendNow(turnfsm.SendNowInput{
		HasHead: true, Waiting: true, NativeOpen: true,
		HandoffEligible: false, CancelAvailable: true,
	})
	if decision.Action != turnfsm.SendNowCancelAndAdmit {
		t.Fatalf("DecideSendNow = %q, want %q", decision.Action, turnfsm.SendNowCancelAndAdmit)
	}
	if head, reason := q.DispatchHead(); reason != turnfsm.QueueOK || head.ID != "msg-03" {
		t.Fatalf("send-now dispatch: id=%q reason=%v", head.ID, reason)
	}
	if got := g.Steer(); got != 3 {
		t.Fatalf("send-now Steer gen = %d, want 3", got)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeSendNowDeliver, before, after, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "active", "none"
		ev.Decision, ev.Reason = string(decision.Action), decision.Reason
	})

	// --- Unsafe arm: an open permission ask cannot be cancelled -> busy -----
	before = snapOf(g, q)
	unsafe := turnfsm.DecideSendNow(turnfsm.SendNowInput{
		HasHead: true, Waiting: true, NativeOpen: true,
		HandoffEligible: false, CancelAvailable: false,
	})
	if unsafe.Action != turnfsm.SendNowRejectBusy || unsafe.Reason != "cancel_unavailable" {
		t.Fatalf("unsafe DecideSendNow = %+v, want reject_busy/cancel_unavailable", unsafe)
	}
	after = snapOf(g, q) // no state change
	emit(turnfsm.EdgeSendNowReject, before, after, func(ev *turnfsm.TraceEvent) {
		ev.Decision, ev.Reason = string(unsafe.Action), unsafe.Reason
	})

	// --- Redeliver is an idempotent no-op for an already-known input -------
	before = snapOf(g, q)
	if _, reason := q.Enqueue("msg-03", "cm-3"); reason != turnfsm.QueueDuplicate {
		t.Fatalf("redeliver msg-03 reason = %v, want duplicate", reason)
	}
	after = snapOf(g, q)
	emit(turnfsm.EdgeRedeliver, before, after, func(ev *turnfsm.TraceEvent) {
		ev.Decision, ev.Reason = "duplicate", "queue_duplicate"
	})

	// --- Crash boundary + reconcile: the in-flight head is restored first ---
	rq := turnfsm.NewDispatchQueue()
	rg := turnfsm.NewTurnGeneration()

	before = snapOf(rg, rq)
	if _, reason := rq.Enqueue("rec-01", "cr-1"); reason != turnfsm.QueueOK {
		t.Fatalf("enqueue rec-01: %v", reason)
	}
	after = snapOf(rg, rq)
	emit(turnfsm.EdgeEnqueue, before, after, func(ev *turnfsm.TraceEvent) { ev.FG = "idle" })

	before = snapOf(rg, rq)
	if _, reason := rq.Enqueue("rec-02", "cr-2"); reason != turnfsm.QueueOK {
		t.Fatalf("enqueue rec-02: %v", reason)
	}
	after = snapOf(rg, rq)
	emit(turnfsm.EdgeEnqueue, before, after, func(ev *turnfsm.TraceEvent) { ev.FG = "idle" })

	// Admit rec-01 and emit AdmitFresh from the pre-settle snapshot so the
	// marker-reset guard sees marker_after == 0.
	admitBefore := snapOf(rg, rq)
	if head, reason := rq.DispatchHead(); reason != turnfsm.QueueOK || head.ID != "rec-01" {
		t.Fatalf("recover dispatch: id=%q reason=%v", head.ID, reason)
	}
	if got := rg.AdmitFresh(); got != 1 {
		t.Fatalf("recover AdmitFresh gen = %d, want 1", got)
	}
	admitAfter := snapOf(rg, rq)
	emit(turnfsm.EdgeAdmitFresh, admitBefore, admitAfter, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "active", "none"
	})

	// Background settle leaves an aligned marker at gen 1.
	settleBefore := admitAfter
	if mk := rg.Settle(21, true); mk.Gen != 1 {
		t.Fatalf("recover settle marker = %+v", mk)
	}
	settleAfter := snapOf(rg, rq)
	emit(turnfsm.EdgeTsSettle, settleBefore, settleAfter, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "idle", "run"
	})

	snapshot := rq.Snapshot()
	if got := snapshot.InFlight; len(got) != 1 || got[0] != "rec-01" {
		t.Fatalf("snapshot in-flight = %v, want [rec-01]", got)
	}

	// CrashTs loses the volatile marker and resets the TS projection; the
	// durable round, completion and queue survive.
	crashBefore := settleAfter // marker gen 1
	crashAfter := traceSnap{gen: 1, marker: 0, applied: 0, compGen: 1, qlen: crashBefore.qlen}
	emit(turnfsm.EdgeCrashTs, crashBefore, crashAfter, func(ev *turnfsm.TraceEvent) {
		ev.FG, ev.BG = "idle", "none"
	})
	emit(turnfsm.EdgeCrashGo, crashAfter, crashAfter, nil)

	// Restart both processes; no state transition yet.
	emit(turnfsm.EdgeRestartTs, crashAfter, crashAfter, nil)
	emit(turnfsm.EdgeRestartGo, crashAfter, crashAfter, nil)

	// Reconcile rebuilds the FIFO: in-flight rec-01 returns to the front.
	recBefore := traceSnap{gen: 1, marker: 0, applied: 0, compGen: 1, qlen: 0}
	restored := turnfsm.Reconcile(snapshot)
	restoredGen := turnfsm.RestoreGeneration(1, 0, turnfsm.Marker{}, turnfsm.Completion{Step: 21, Gen: 1})
	order := restored.QueuedOrder()
	if len(order) != 2 || order[0] != "rec-01" || order[1] != "rec-02" {
		t.Fatalf("reconciled order = %v, want [rec-01 rec-02]", order)
	}
	entry, ok := restored.Entry("rec-01")
	if !ok || !entry.Recovered || entry.Resume != turnfsm.ResumeNeeded {
		t.Fatalf("restored rec-01 = %+v ok=%v, want recovered/resume_needed", entry, ok)
	}
	if !restoredGen.FenceSafe() {
		t.Fatal("restored generation fence is not safe")
	}
	recAfter := snapOf(restoredGen, restored)
	emit(turnfsm.EdgeReconcileTs, recBefore, recAfter, func(ev *turnfsm.TraceEvent) {
		ev.FG = "idle"
	})
	emit(turnfsm.EdgeReconcileGo, recAfter, recAfter, func(ev *turnfsm.TraceEvent) {
		ev.Decision = "reconciled"
	})

	// --- Kernel-level conservation and fence assertions --------------------
	mainCounts := q.Counts()
	if mainCounts.Total() != 3 || mainCounts.InFlight != 3 {
		t.Fatalf("main ledger counts = %+v, want 3 in-flight total 3", mainCounts)
	}
	if !g.FenceSafe() || g.Current() != 3 || g.Applied() != 1 {
		t.Fatalf("main fence current=%d applied=%d fence=%v", g.Current(), g.Applied(), g.FenceSafe())
	}
	recCounts := restored.Counts()
	if recCounts.Queued != 2 || recCounts.Total() != 2 {
		t.Fatalf("restored ledger counts = %+v, want 2 queued", recCounts)
	}
}
