package rolepipeline

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
)

type gatedSeatRound struct {
	*roundHost
	block                               TaskFacts
	held, holdDuringResolution          atomic.Bool
	resolves, starts, producersReleased atomic.Int32
	node                                startreceipt.Store
	dir                                 string
	calls, probes                       atomic.Int32
	loseReply                           bool
	afterAttempt                        func(*assistantwire.RolePipeline)
}

func newGatedRound(t *testing.T, p *assistantwire.RolePipeline) *gatedSeatRound {
	t.Helper()
	store := newTestCASStore(p)
	h := &gatedSeatRound{roundHost: &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store}}, dir: t.TempDir()}
	h.call = func(method string, params, out any) error {
		if method != proto.MethodStartStatus {
			return errors.New("unexpected RPC")
		}
		h.probes.Add(1)
		key := params.(proto.StartStatusParams).IdempotencyKey
		status, err := h.node.Status(t.Context(), h.dir, key, func(context.Context) (string, bool, error) { return "", false, nil })
		*out.(*proto.StartStatus) = status
		return err
	}
	return h
}

func (h *gatedSeatRound) poll(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	pending, _ := h.load()
	PollPending(ctx, Outstanding(map[string]*assistantwire.RolePipeline{"t1": pending}), time.Now(),
		func(string) (TaskFacts, bool) { return h.TaskFactsFor(ctx), true },
		func(ctx context.Context, id string, doc *assistantwire.RolePipeline, _ time.Time) error {
			DispatchParallelVerify(ctx, id, doc, h, &Book{})
			return nil
		}, func(context.Context, string, time.Time) error { return nil }, t.Logf)
}

func (h *gatedSeatRound) Save(ctx context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := h.deliveryFixture.Save(ctx, doc, rev, at)
	if err == nil && h.afterAttempt != nil && saved.Stages[1].VerifySeats[0].StartRPCKey != "" {
		h.afterAttempt(Clone(saved))
	}
	return saved, err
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
			h.calls.Add(1)
			doc, _ := h.load()
			seat := findSeat(doc, doc.Current, stage.Role)
			if seat == nil || seat.StartRPCKey != key || seat.StartKey == key || seat.StartedAt.IsZero() {
				return proto.Session{}, errors.New("RPC has no committed attempt")
			}
			_, finish, err := h.node.Begin(ctx, h.dir, key)
			if err != nil || finish == nil {
				return proto.Session{}, err
			}
			h.starts.Add(1)
			session := proto.Session{SessionID: string(key)}
			if err := finish(map[string]any{"session": session}, &err); err != nil {
				return proto.Session{}, err
			}
			if h.loseReply {
				return proto.Session{}, context.DeadlineExceeded
			}
			return session, nil
		},
	}
	return StartSeatWorker(ctx, manager, string(p.TodoID), p, stage, ref, head)
}

// In a synctest bubble the timer channel advances virtual time to the
// device key's expiry. It never waits on a real clock.
func expireDeviceWindow(t *testing.T, key proto.StartIdempotencyKey) {
	t.Helper()
	issued, err := key.IssuedAt()
	if err != nil {
		t.Fatal(err)
	}
	deadline := issued.Add(proto.StartIdempotencyKeep + time.Hour)
	<-time.After(time.Until(deadline))
	synctest.Wait()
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
			synctest.Test(t, func(t *testing.T) {
				ctx, now := t.Context(), time.Now()
				p := activeParallelSeats(t)
				if !syncTaskLifecycleSnapshot(p, TaskReviewClosed, now) {
					t.Fatal("failed to close task")
				}
				h := newGatedRound(t, p)
				store := h.testCASStore
				h.block = tc.block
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
				if reserved == nil || !PendingParallelStarts(pending) || h.calls.Load() != 0 || h.probes.Load() != 0 || h.starts.Load() != 0 || h.links != 0 || h.producersReleased.Load() != 0 || (h.resolves.Load() > 0) != tc.late {
					t.Fatalf("blocked dispatch: starts=%d links=%d releases=%d prepares=%d doc=%+v", h.starts.Load(), h.links, h.producersReleased.Load(), h.resolves.Load(), pending)
				}
				if _, ok := NextSeatDeadline(pending, pending.Current, SeatTimeout); ok {
					t.Fatal("reserved keys used execution time while blocked")
				}
				if _, changed := ExpireSeats(pending, now.Add(2*SeatTimeout), SeatTimeout); changed {
					t.Fatal("blocked seat was failed by its execution timeout")
				}
				for i, seat := range pending.Stages[pending.Current].VerifySeats {
					if seat.StartKey == "" || seat.StartKey != reserved.Stages[reserved.Current].VerifySeats[i].StartKey ||
						seat.StartReservedAt.IsZero() || seat.StartRPCKey != "" || !seat.StartedAt.IsZero() || !tc.late && seat.MachineID != "" {
						t.Fatalf("gate lost or claimed a reserved key: %+v", seat)
					}
				}
				expireDeviceWindow(t, pending.Stages[pending.Current].VerifySeats[0].StartKey)
				h.holdDuringResolution.Store(false)
				h.held.Store(false)
				h.poll(t)
				live, _ := store.load()
				if PendingParallelStarts(live) || h.calls.Load() != 2 || h.probes.Load() != 0 || h.starts.Load() != 2 || h.links != 2 {
					t.Fatalf("retry did not launch both seats: %+v", live)
				}
				for i, seat := range live.Stages[live.Current].VerifySeats {
					issued, err := seat.StartRPCKey.IssuedAt()
					if err != nil || time.Since(issued) >= proto.StartIdempotencyKeep || string(seat.SessionID) != string(seat.StartRPCKey) ||
						seat.StartKey != reserved.Stages[reserved.Current].VerifySeats[i].StartKey || seat.StartRPCKey == seat.StartKey ||
						time.Since(seat.StartReservedAt) <= proto.StartIdempotencyKeep || seat.State != assistantwire.RolePipelineSeatStateRunning {
						t.Fatalf("long wait changed a reservation or reused an expired launch key: %+v", seat)
					}
				}
			})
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

func TestParallelUpstreamReceiptReservesBeforeTaskGate(t *testing.T) {
	ctx := t.Context()
	h := newGatedRound(t, parallelProducer(t, 2, "@qa", "@sec"))
	h.block = TaskFacts{Waiting: true}
	h.held.Store(true)
	in := assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: strings.Repeat("a", 40)}
	advanced, dec, err := ApplyReceipt(h.load, h.save, in, 0, time.Now())
	if err != nil || !dec.Accepted || advanced.Current != 1 || advanced.Revision != 1 || !PendingParallelStarts(advanced) {
		t.Fatalf("advance did not reserve the round in one write: %+v %v", advanced, err)
	}
	manager := &managerHostAdapter{OnFn: h.On, DeliveryFn: func(string) DeliveryHost { return h }}
	if err := DispatchStage(ctx, manager, "t1", advanced); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected a temporary task gate, got %v", err)
	}
	h.poll(t)
	blocked, _ := h.load()
	if blocked.Revision != 1 || h.calls.Load() != 0 || h.starts.Load() != 0 || h.resolves.Load() != 0 {
		t.Fatalf("blocked dispatch changed the round: %+v", blocked)
	}
	h.held.Store(false)
	h.poll(t)
	h.poll(t)
	live, _ := h.load()
	if h.calls.Load() != 2 || h.starts.Load() != 2 || h.links != 2 || PendingParallelStarts(live) {
		t.Fatalf("after polling: calls=%d starts=%d links=%d seats=%+v", h.calls.Load(), h.starts.Load(), h.links, live.Stages[1].VerifySeats)
	}
	for i, seat := range live.Stages[1].VerifySeats {
		old := blocked.Stages[1].VerifySeats[i]
		if old.StartKey == "" || old.StartRPCKey != "" || old.MachineID != "" || old.StartKey != seat.StartKey || seat.State != assistantwire.RolePipelineSeatStateRunning {
			t.Fatalf("unblock did not honor the original reservation: %+v -> %+v", old, seat)
		}
	}
}

func TestParallelCancelBeforeRPCAllowsImmediateReplacement(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	h := newGatedRound(t, p)
	h.block = TaskFacts{Waiting: true}
	h.holdDuringResolution.Store(true)
	DispatchParallel(t.Context(), h, p)
	assigned, _ := h.load()
	if h.resolves.Load() == 0 || h.calls.Load() != 0 || !PendingParallelStarts(assigned) {
		t.Fatalf("expected a gate between assignment and first RPC: %+v", assigned)
	}
	for _, seat := range assigned.Stages[1].VerifySeats {
		if seat.MachineID == "" || seatTransportKey(seat) != "" {
			t.Fatalf("unexpected preflight state: %+v", seat)
		}
	}
	var cancel http.HandlerFunc
	routes := &routeHostAdapter{
		HandleTodoAndTaskFn: func(name, _ string, fn http.HandlerFunc) {
			if name == assistantwire.RouteTodoRolePipelineCancel {
				cancel = fn
			}
		},
		HandleFn:            func(string, http.HandlerFunc) {},
		FullRoleFn:          func(*http.Request) bool { return true },
		EnabledFn:           h.On,
		LangFn:              func(context.Context) string { return "en" },
		EnsureTodosLoadedFn: func(context.Context) error { return nil },
		LoadFn:              func(context.Context, string) (*assistantwire.RolePipeline, error) { return h.load() },
		SaveFn:              h.Save,
		ReleaseSeatsFn: func(ctx context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
			return ReleaseRetiredSeats(ctx, h, seats, func(seat assistantwire.RolePipelineVerifySeat) error { return h.ReleaseSeat(ctx, seat) })
		},
		ProjectFn: func(_ context.Context, _ string, doc *assistantwire.RolePipeline, _ time.Time) *assistantwire.RolePipelineSummary {
			return SummaryOf(doc)
		},
	}
	RegisterRoutes(routes, nil)
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/cancel", strings.NewReader(`{"idempotency_key":"cancel"}`))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		cancel(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel returned %d: %s", rec.Code, rec.Body.String())
		}
	}
	cancelled, _ := h.load()
	if HasPendingRecovery(cancelled) || PendingParallelStarts(cancelled) || h.calls.Load() != 0 || h.starts.Load() != 0 || h.probes.Load() != 0 || h.releases != 0 {
		t.Fatalf("unsubmitted seats blocked cleanup: %+v", cancelled)
	}
	manager := &managerHostAdapter{LoadFn: routes.LoadFn, SaveFn: h.Save, MaxReworkRoundsFn: func(context.Context) int { return 2 }, CollaborationRolesFn: func(context.Context) []assistantwire.CollaborationRole { return parallelRoles() }}
	fresh, err := CreateDocumentOnly(t.Context(), manager, "t1", "replacement", assistantwire.RolePipelineStartRequest{Stages: parallelProducer(t, 2, "@qa", "@sec").Stages}, time.Now())
	if err != nil || fresh.State != assistantwire.RolePipelineRunning || fresh.Revision != cancelled.Revision+1 {
		t.Fatalf("could not immediately replace cancelled round: %+v %v", fresh, err)
	}
}

func TestParallelLostStartReplyUsesDurableDeviceReceipt(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	SeatStarted(p, 1, "@sec", "box", "sibling", time.Now())
	h := newGatedRound(t, p)
	h.loseReply = true
	DispatchParallel(t.Context(), h, p)
	pending, _ := h.load()
	seat := pending.Stages[1].VerifySeats[0]
	if h.calls.Load() != 1 || h.starts.Load() != 1 || h.links != 0 || seat.SessionID != "" || seat.StartRPCKey == "" || !PendingParallelStarts(pending) {
		t.Fatalf("lost reply not retained: %+v", seat)
	}
	restarted := newGatedRound(t, pending)
	restarted.dir = h.dir
	resolved, err := ResolveRetiredSeat(t.Context(), restarted, seat)
	if err != nil || string(resolved.SessionID) != string(seat.StartRPCKey) {
		t.Fatalf("retirement probed the wrong start: %+v %v", resolved, err)
	}
	restarted.poll(t)
	live, _ := restarted.load()
	current := live.Stages[1].VerifySeats[0]
	if restarted.probes.Load() != 2 || restarted.calls.Load() != 0 || restarted.starts.Load() != 0 || restarted.links != 1 || current.SessionID != resolved.SessionID || current.StartKey != seat.StartKey || current.State != assistantwire.RolePipelineSeatStateRunning {
		t.Fatalf("start replay duplicated or lost the launch: %+v", current)
	}
}

func TestParallelLegacyStartRotationRequiresDeviceProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := parallelPipeline(t, 2, "@qa", "@sec")
		if _, err := Decide(p, seatReceipt(1, "@sec", LastProducedHead(p), "pass"), time.Now()); err != nil {
			t.Fatal(err)
		}
		legacy := &p.Stages[1].VerifySeats[0]
		legacy.StartReservedAt = time.Time{}
		legacy.MachineID = "box"
		h := newGatedRound(t, p)
		h.poll(t)
		if h.calls.Load() != 0 || h.probes.Load() != 1 {
			t.Fatal("unconfirmed legacy start was resubmitted")
		}
		expireDeviceWindow(t, legacy.StartKey)
		probe := h.call
		h.call = func(string, any, any) error { return errors.New("node unavailable") }
		h.poll(t)
		if h.calls.Load() != 0 {
			t.Fatal("manager clock alone authorized a replacement attempt")
		}
		h.call = probe
		h.poll(t)
		live, _ := h.load()
		seat := live.Stages[1].VerifySeats[0]
		if h.calls.Load() != 1 || h.starts.Load() != 1 || h.probes.Load() != 2 || h.links != 1 || seat.StartKey != legacy.StartKey || seat.StartRPCKey == "" || seat.StartRPCKey == legacy.StartKey {
			t.Fatalf("rotation failed after device proof: %+v", seat)
		}
	})
}

func TestParallelLegacyUnkeyedAdvanceWakesOnlyForActiveRound(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	EnterParallelStage(p, p.Current)
	p.UpdatedAt = time.Now().Add(-2 * SeatTimeout)
	if !PendingParallelStarts(p) {
		t.Fatal("legacy gate before initial dispatch was not recoverable")
	}
	for _, change := range []string{"future", "no upstream", "takeover", "cancelled"} {
		other := Clone(p)
		switch change {
		case "future":
			other.Current = 0
		case "no upstream":
			other.StageHeads, other.Attempts = nil, nil
		case "takeover":
			other.HandedOffToSupervisor = true
		case "cancelled":
			other.State = assistantwire.RolePipelineCancelled
		}
		if PendingParallelStarts(other) {
			t.Fatalf("scheduled a %s stage", change)
		}
	}
	h := newGatedRound(t, p)
	h.block = TaskFacts{Waiting: true}
	h.held.Store(true)
	ScheduleSeatTimeout(t.Context(), h, p.Current, p)
	h.poll(t)
	blocked, _ := h.load()
	if blocked.Revision != 0 || h.calls.Load() != 0 || h.probes.Load() != 0 {
		t.Fatalf("legacy seat timed out or launched while blocked: %+v", blocked)
	}
	h.held.Store(false)
	h.poll(t)
	live, _ := h.load()
	if h.calls.Load() != 2 || h.starts.Load() != 2 || h.links != 2 || PendingParallelStarts(live) {
		t.Fatalf("did not start the old pending round after upgrade: %+v", live)
	}
	for _, seat := range live.Stages[1].VerifySeats {
		if seat.StartKey == "" || seat.StartReservedAt.IsZero() || seat.StartRPCKey == "" || seat.StartKey == seat.StartRPCKey {
			t.Fatalf("upgrade did not initialize independent identities: %+v", seat)
		}
	}
}

func TestParallelGateDuringAttemptWriteWithdrawsOnlyTheUnusedKey(t *testing.T) {
	for _, change := range []string{"wait", "cancel"} {
		t.Run(change, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@qa", "@sec")
			if _, err := Decide(p, seatReceipt(1, "@sec", LastProducedHead(p), "pass"), time.Now()); err != nil {
				t.Fatal(err)
			}
			h := newGatedRound(t, p)
			h.block = TaskFacts{Waiting: true}
			h.afterAttempt = func(doc *assistantwire.RolePipeline) {
				if change == "wait" {
					h.held.Store(true)
					return
				}
				now := time.Now()
				if !syncTaskLifecycleSnapshot(doc, TaskReviewClosed, now) || len(doc.RetiredSeats) != 1 {
					t.Errorf("in-flight attempt not retained by cancellation: %+v", doc)
					return
				}
				if _, err := h.save(doc, doc.Revision, now); err != nil {
					t.Error(err)
				}
			}
			h.poll(t)
			blocked, _ := h.load()
			seat := blocked.Stages[1].VerifySeats[0]
			if h.calls.Load() != 0 || h.probes.Load() != 0 || seat.StartKey != p.Stages[1].VerifySeats[0].StartKey || seat.StartRPCKey != "" || !seat.StartedAt.IsZero() || HasPendingRecovery(blocked) {
				t.Fatalf("failed withdrawal: calls=%d probes=%d doc=%+v", h.calls.Load(), h.probes.Load(), blocked)
			}
			h.afterAttempt = nil
			h.held.Store(false)
			h.poll(t)
			if change == "cancel" {
				if blocked.State != assistantwire.RolePipelineCancelled || h.calls.Load() != 0 || PendingParallelStarts(blocked) {
					t.Fatalf("cancelled attempt was resubmitted: %+v", blocked)
				}
			} else if h.calls.Load() != 1 || h.starts.Load() != 1 || h.links != 1 {
				t.Fatalf("withheld attempt not resumed: starts=%d links=%d", h.starts.Load(), h.links)
			}
		})
	}
}
