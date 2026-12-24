package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func activeParallelSeats(t *testing.T) *assistantwire.RolePipeline {
	t.Helper()
	p := parallelPipeline(t, 2, "@qa", "@sec")
	for i := range p.Stages[1].VerifySeats {
		seat := &p.Stages[1].VerifySeats[i]
		seat.StartKey = proto.NewStartIdempotencyKey(time.Now())
		SeatStarted(p, 1, seat.Role, "box", assistantwire.RolePipelineSessionID(seat.Role), time.Now())
	}
	return p
}

func TestParallelReopenRenewsAssignmentsAndDispatches(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	old := activeParallelSeats(t)
	closed := Clone(old)
	if !syncTaskLifecycleSnapshot(closed, TaskReviewClosed, now) || len(closed.RetiredSeats) != 2 {
		t.Fatalf("close lost seat identities: %+v", closed)
	}
	store := newTestCASStore(closed)
	var wake *assistantwire.RolePipeline
	h := &managerHostAdapter{
		OnFn:           func(context.Context) bool { return true },
		LoadReadOnlyFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn: func(_ context.Context, p *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return store.save(p, rev, at)
		},
		ParallelDispatchFn: func(_ context.Context, _ string, p *assistantwire.RolePipeline) { wake = p },
	}
	SyncTaskLifecycle(ctx, h, "t1", TaskReviewReopened, now.Add(time.Second))
	next, _ := store.load()
	if wake == nil || !PendingParallelStarts(next) || len(next.RetiredSeats) != 2 || next.Stages[1].VerifyGeneration != old.Stages[1].VerifyGeneration+1 {
		t.Fatalf("ordinary reopen did not schedule a new generation: %+v", next)
	}
	for i, seat := range next.Stages[1].VerifySeats {
		prev := old.Stages[1].VerifySeats[i]
		if seat.StartKey == "" || seat.StartKey == prev.StartKey || seat.SessionID != "" || seat.Head != LastProducedHead(old) ||
			checkReceiptRequest(next, assistantwire.RolePipelineReceiptRequest{Receipt: seatReceipt(1, string(seat.Role), seat.Head, "pass"), SeatStartKey: prev.StartKey}) == nil {
			t.Fatalf("reopened seat can reuse its old assignment: %+v", seat)
		}
	}
	var dispatched, cleaned bool
	PollPending(ctx, Outstanding(map[string]*assistantwire.RolePipeline{"t1": next}), now,
		func(string) (TaskFacts, bool) { return TaskFacts{}, true },
		func(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
			dispatched = true
			return nil
		},
		func(context.Context, string, time.Time) error { cleaned = true; return nil }, t.Logf)
	if !dispatched || !cleaned {
		t.Fatal("pending cleanup suppressed a fresh dispatch after restart")
	}
	host := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store}}
	for i := range old.Stages[1].VerifySeats {
		old.Stages[1].VerifySeats[i].StartedAt = now.Add(-2 * SeatTimeout)
	}
	expireVerifySeats(ctx, host, old, 0)
	DispatchParallelVerify(ctx, "t1", old, host, &Book{})
	DispatchParallelVerify(ctx, "t1", wake, &reopenedRound{host}, &Book{})
	live, _ := store.load()
	if host.links != 2 || host.releases != 2 || len(live.RetiredSeats) != 0 || PendingParallelStarts(live) {
		t.Fatalf("reopened round links=%d releases=%d seats=%+v", host.links, host.releases, live.Stages[1].VerifySeats)
	}
	for i, seat := range live.Stages[1].VerifySeats {
		if seat.StartKey != next.Stages[1].VerifySeats[i].StartKey || seat.State != assistantwire.RolePipelineSeatStateRunning || string(seat.SessionID) != "new-"+string(seat.Role) {
			t.Fatalf("not dispatched with committed assignment: %+v", seat)
		}
	}
}

type reopenedRound struct{ *roundHost }

func (h *reopenedRound) StartSeat(_ context.Context, _ *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, _ assistantwire.RolePipelineStageSession, _ string) (proto.Session, error) {
	return proto.Session{SessionID: "new-" + string(stage.Role)}, nil
}

type lateLinkHost struct {
	*roundHost
	before, after func()
}

func (h *lateLinkHost) LinkSeat(ctx context.Context, ss assistantwire.RolePipelineStageSession, still func(*assistantwire.RolePipeline) bool) error {
	if h.before != nil {
		h.before()
	}
	current, _ := h.Load(ctx)
	if !still(current) {
		return ErrConflict
	}
	if err := h.roundHost.LinkSeat(ctx, ss, still); err != nil {
		return err
	}
	if h.after != nil {
		h.after()
	}
	return nil
}
func (h *lateLinkHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return errors.New("unlink was not committed")
}

func TestParallelAssociationFencedAndFailedLateReleaseRetried(t *testing.T) {
	for _, change := range []string{"document", "round", "generation", "key", "replaced", "cancelled", "during-link"} {
		t.Run(change, func(t *testing.T) {
			p := activeParallelSeats(t)
			p.Stages[1].VerifySeats[0].State = assistantwire.RolePipelineSeatStatePending
			seat := p.Stages[1].VerifySeats[0]
			store := newTestCASStore(p)
			h := &lateLinkHost{roundHost: &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store}}}
			changeRound := func() {
				cur, _ := store.load()
				switch change {
				case "document":
					cur.CreatedAt = cur.CreatedAt.Add(time.Second)
				case "round":
					cur.ReworkRounds++
				case "generation":
					cur.Stages[1].VerifyGeneration++
				case "key":
					cur.Stages[1].VerifySeats[0].StartKey = proto.NewStartIdempotencyKey(time.Now())
				case "replaced":
					cur.Stages[1].VerifySeats[0].SessionID = "replacement"
				default:
					cur.State = assistantwire.RolePipelineCancelled
				}
				if _, err := store.save(cur, cur.Revision, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if change == "during-link" {
				h.after = changeRound
			} else {
				h.before = changeRound
			}
			linkPendingSeat(t.Context(), h, p, seat, "/work")
			cur, _ := store.load()
			if change != "during-link" {
				if h.links != 0 {
					t.Fatal("stale assignment linked under the writer fence")
				}
				return
			}
			if h.links != 1 || len(cur.RetiredSeats) != 1 || cur.RetiredSeats[0].StartKey != seat.StartKey || !cur.RetiredSeats[0].StartedAt.Equal(seat.StartedAt) {
				t.Fatalf("lost late cleanup: %+v", cur.RetiredSeats)
			}
			assertRestartRelease(t, cur, 1)
		})
	}
}

func assertRestartRelease(t *testing.T, p *assistantwire.RolePipeline, count int) {
	t.Helper()
	h := &recoveryFixture{testCASStore: newTestCASStore(p)}
	if !HasPendingRecovery(p) {
		t.Fatal("retired seats dropped from recovery scan")
	}
	if err := ReconcileRecovery(t.Context(), h, string(p.TodoID), time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ := h.load()
	if len(got.RetiredSeats) != 0 || len(h.released) != count {
		t.Fatalf("retirement after restart: %+v released %+v", got.RetiredSeats, h.released)
	}
}

type failedReportRelease struct{ *reportRoundHost }

func (h *failedReportRelease) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return errors.New("release unavailable")
}

func TestParallelAllExitsCommitSeatCleanupBeforeUnlink(t *testing.T) {
	now := time.Now()
	for _, verdict := range []string{"rework", "cancelled", "accepted"} {
		p := activeParallelSeats(t)
		next := PlanTaskReview(p, verdict, "Please adjust", nil, "", now).Next
		if next == nil || len(next.RetiredSeats) != 2 {
			t.Fatalf("%s lost seat cleanup: %+v", verdict, next)
		}
		assertRestartRelease(t, next, 2)
	}
	p := activeParallelSeats(t)
	if _, err := Decide(p, seatReceipt(1, "@qa", LastProducedHead(p), "pass"), now); err != nil {
		t.Fatal(err)
	}
	h := &failedReportRelease{&reportRoundHost{testCASStore: newTestCASStore(p)}}
	out := HandleReport(t.Context(), h, "box", "@sec", "done", LastProducedHead(p), "", "pass", "checked", nil, nil, now)
	got, _ := h.load()
	if out.Refused || got.State != assistantwire.RolePipelinePendingReview || len(got.RetiredSeats) != 2 {
		t.Fatalf("final report lost seat cleanup: %+v %+v", out, got)
	}
	assertRestartRelease(t, got, 2)
	timeout := activeParallelSeats(t)
	for i := range timeout.Stages[1].VerifySeats {
		timeout.Stages[1].VerifySeats[i].StartedAt = now.Add(-2 * SeatTimeout)
	}
	timed := &lateLinkHost{roundHost: &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(timeout)}}}
	expireVerifySeats(t.Context(), timed, timeout, 0)
	got, _ = timed.load()
	if got.State != assistantwire.RolePipelineNeedsUser || len(got.RetiredSeats) != 2 {
		t.Fatalf("timeout lost seat cleanup: %+v", got)
	}
	assertRestartRelease(t, got, 2)
}
