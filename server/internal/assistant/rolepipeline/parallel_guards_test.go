package rolepipeline

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type gatedSeatRound struct {
	*roundHost
	block                               TaskFacts
	held, holdDuringResolution          atomic.Bool
	resolves, starts, producersReleased atomic.Int32
}

func (h *gatedSeatRound) TaskFactsFor(context.Context) TaskFacts {
	if h.held.Load() {
		return h.block
	}
	return TaskFacts{}
}

func (h *gatedSeatRound) ReleaseProducers(context.Context) error {
	h.producersReleased.Add(1)
	return nil
}

func (h *gatedSeatRound) StartSeat(ctx context.Context, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	manager := &managerHostAdapter{
		OnFn: h.On, LangFn: func(context.Context) string { return "en" },
		TitleFn:    func(string) string { return "Verify changes" },
		UnknownFn:  func(error) bool { return false },
		LoadFn:     func(context.Context, string) (*assistantwire.RolePipeline, error) { return h.load() },
		DeliveryFn: func(string) DeliveryHost { return h },
		ResolveLaunchFn: func(context.Context, string, assistantwire.LaunchDraftInput, any) (assistantwire.ResolvedLaunchWire, any, error) {
			h.resolves.Add(1)
			if h.holdDuringResolution.Load() {
				h.held.Store(true)
			}
			return assistantwire.ResolvedLaunchWire{Runtime: "claude"}, nil, nil
		},
		StartWorkerFn: func(_ context.Context, _ string, _ assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, key proto.StartIdempotencyKey) (proto.Session, error) {
			h.starts.Add(1)
			return proto.Session{SessionID: string(key)}, nil
		},
	}
	return StartSeatWorker(ctx, manager, string(p.TodoID), p, stage, ref, head)
}

func TestParallelReopenWaitsForProjectedFactsAndResumesTheReservedKeys(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block TaskFacts
		late  bool
	}{
		{"external gate", TaskFacts{Waiting: true}, false},
		{"decision", TaskFacts{DecisionOpen: true}, false},
		{"unreadable", TaskFacts{ReadFailed: true}, false},
		{"wait during preparation", TaskFacts{Waiting: true}, true},
		{"owner hold during preparation", TaskFacts{OwnerHeld: true}, true},
		{"failed read during preparation", TaskFacts{ReadFailed: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, now := t.Context(), time.Now()
			p := activeParallelSeats(t)
			if !syncTaskLifecycleSnapshot(p, TaskReviewClosed, now) {
				t.Fatal("failed to close task")
			}
			store := newTestCASStore(p)
			h := &gatedSeatRound{roundHost: &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store}}, block: tc.block}
			h.held.Store(!tc.late)
			h.holdDuringResolution.Store(tc.late)
			var reserved *assistantwire.RolePipeline
			manager := &managerHostAdapter{
				OnFn: h.On, LogfFn: t.Logf,
				LoadReadOnlyFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
				SaveFn:         h.Save,
				ParallelDispatchFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline) {
					reserved = Clone(doc)
					DispatchParallelVerify(ctx, id, doc, h, &Book{})
				},
			}
			SyncTaskLifecycle(ctx, manager, "t1", TaskReviewReopened, now.Add(time.Second))
			pending, _ := store.load()
			if reserved == nil || !PendingParallelStarts(pending) || h.starts.Load() != 0 || h.links != 0 || h.producersReleased.Load() != 0 || (h.resolves.Load() > 0) != tc.late {
				t.Fatalf("blocked dispatch: starts=%d links=%d releases=%d prepares=%d doc=%+v", h.starts.Load(), h.links, h.producersReleased.Load(), h.resolves.Load(), pending)
			}
			if _, ok := NextSeatDeadline(pending, pending.Current, SeatTimeout); ok {
				t.Fatal("reserved keys used execution time while blocked")
			}
			if _, changed := ExpireSeats(pending, now.Add(2*SeatTimeout), SeatTimeout); changed {
				t.Fatal("blocked seat was failed by its execution timeout")
			}
			for i, seat := range pending.Stages[pending.Current].VerifySeats {
				if seat.StartKey == "" || seat.StartKey != reserved.Stages[reserved.Current].VerifySeats[i].StartKey || !tc.late && seat.MachineID != "" {
					t.Fatalf("gate lost or claimed a reserved key: %+v", seat)
				}
			}
			h.holdDuringResolution.Store(false)
			h.held.Store(false)
			PollPending(ctx, Outstanding(map[string]*assistantwire.RolePipeline{"t1": pending}), now,
				func(string) (TaskFacts, bool) { return h.TaskFactsFor(ctx), true },
				func(ctx context.Context, id string, doc *assistantwire.RolePipeline, _ time.Time) error {
					DispatchParallelVerify(ctx, id, doc, h, &Book{})
					return nil
				}, func(context.Context, string, time.Time) error { return nil }, t.Logf)
			live, _ := store.load()
			if PendingParallelStarts(live) || h.starts.Load() != 2 || h.links != 2 {
				t.Fatalf("retry did not launch both seats: %+v", live)
			}
			for i, seat := range live.Stages[live.Current].VerifySeats {
				if string(seat.SessionID) != string(reserved.Stages[reserved.Current].VerifySeats[i].StartKey) || seat.State != assistantwire.RolePipelineSeatStateRunning {
					t.Fatalf("different key after unblock: %+v", seat)
				}
			}
		})
	}
}

func TestParallelReceiptFencesTakeoverAndSameRevisionReplacementAtWrite(t *testing.T) {
	for _, change := range []string{"takeover", "document", "generation", "round", "key"} {
		t.Run(change, func(t *testing.T) {
			original := activeParallelSeats(t)
			original.Revision = 3
			in := seatReceipt(1, "@qa", LastProducedHead(original), "pass")
			latest := Clone(original)
			switch change {
			case "takeover":
				latest.HandedOffToSupervisor, latest.Supervisor = true, "supervisor"
				if _, err := Decide(latest, in, time.Now()); !errors.Is(err, ErrConflict) || len(latest.Attempts) != len(original.Attempts) {
					t.Fatalf("pure transition allowed a retired seat: %v", err)
				}
			case "document":
				latest.CreatedAt = latest.CreatedAt.Add(time.Second)
			case "generation":
				latest.Stages[latest.Current].VerifyGeneration++
			case "round":
				latest.ReworkRounds++
			case "key":
				latest.Stages[latest.Current].VerifySeats[0].StartKey = proto.NewStartIdempotencyKey(time.Now())
			}
			h := NewRouteHost()
			h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return Clone(original), nil }
			h.ApplyReceiptFn = GuardedReceiptWriter(func() ManagerHost {
				return &managerHostAdapter{
					LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return Clone(latest), nil },
					SaveFn: func(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error) {
						t.Fatal("replaced seat reached durable write")
						return nil, ErrConflict
					},
				}
			})
			for _, req := range []assistantwire.RolePipelineReceiptRequest{
				{Receipt: in, ExpectedRevision: original.Revision},
				{Receipt: in, SeatStartKey: original.Stages[original.Current].VerifySeats[0].StartKey},
			} {
				if _, _, err := applyReceiptRequest(t.Context(), h, "t1", req, time.Now()); !errors.Is(err, ErrConflict) {
					t.Fatalf("old receipt accepted: %+v %v", req, err)
				}
			}
		})
	}
}
