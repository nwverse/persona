package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func pendingAction(t *testing.T, p *assistantwire.RolePipeline, action assistantwire.RolePipelineRecoveryAction, facts TaskFacts, at time.Time) {
	t.Helper()
	in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: action}
	seats := p.Stages[p.Current].VerifySeats
	res, err := ApplyRecovery(p, in, facts, at)
	if err != nil || !res.Changed {
		t.Fatalf("prepare %s: %v, %+v", action, err, res)
	}
	recordPendingRecovery(p, newRecoveryOp(p, in, res, seats, at))
}

func TestPollPendingRecoveryIndependentOfAutomaticNudges(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, action := range []assistantwire.RolePipelineRecoveryAction{
		assistantwire.RolePipelineRecoveryActionRetryStart,
		assistantwire.RolePipelineRecoveryActionArchive,
		assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
		assistantwire.RolePipelineRecoveryActionRetryStage,
	} {
		t.Run(string(action), func(t *testing.T) {
			p := testPipeline(t, 2)
			var facts TaskFacts
			switch action {
			case assistantwire.RolePipelineRecoveryActionRetryStart:
				facts = failedStartFacts(now)
			case assistantwire.RolePipelineRecoveryActionArchive:
				p.State = assistantwire.RolePipelineCompleted
				facts.Done = true
			case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
				facts.DecisionOpen, facts.SupervisorSession = true, "supervisor"
			case assistantwire.RolePipelineRecoveryActionRetryStage:
				p = stoppedStagePipeline(t, now)
			}
			pendingAction(t, p, action, facts, now)
			pending := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p})
			if len(pending) != 1 || p.Delivery != nil {
				t.Fatal("expected a pending operation with no delivery")
			}
			for _, generic := range []bool{false, true} {
				h := &recoveryFixture{testCASStore: newTestCASStore(p), facts: facts, lang: "en", retryStarted: true}
				lookup := func(string) (TaskFacts, bool) { return facts, true }
				reconcile := func(ctx context.Context, id string, at time.Time) error { return ReconcileRecovery(ctx, h, id, at) }
				if generic {
					PollPendingTodo(ctx, pending, now, lookup, func(f TaskFacts) TaskFacts { return f },
						func(context.Context, string, TaskFacts, *assistantwire.RolePipeline, time.Time) error {
							return errors.New("unexpected nudge")
						}, reconcile, t.Errorf)
				} else {
					PollPending(ctx, pending, now, lookup,
						func(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
							return errors.New("unexpected nudge")
						}, reconcile, t.Errorf)
				}
				got, _ := h.load()
				if HasPendingRecovery(got) || got.RecoveryOps[0].CompletedAt.IsZero() ||
					(action == assistantwire.RolePipelineRecoveryActionRetryStage && h.redispatch != 1) ||
					(action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor && h.notify != 1) ||
					(action == assistantwire.RolePipelineRecoveryActionRetryStart && h.retryCalls != 1) {
					t.Fatalf("generic=%v calls=%d notify=%d op=%+v", generic, h.retryCalls, h.notify, got.RecoveryOps[0])
				}
			}
		})
	}
}

func failedStartFacts(now time.Time) TaskFacts {
	return TaskFacts{Lang: "en"}.WithTaskResult(&now, "start failed")
}

func TestRecoverySweepCannotArchiveReplacement(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, reuseKey := range []bool{false, true} {
		p := testPipeline(t, 2)
		pendingAction(t, p, assistantwire.RolePipelineRecoveryActionArchive, TaskFacts{}, now)
		other := testPipeline(t, 2)
		other.CreatedAt = p.CreatedAt.Add(time.Minute)
		if reuseKey {
			pendingAction(t, other, assistantwire.RolePipelineRecoveryActionArchive, TaskFacts{}, other.CreatedAt)
		}
		store := newTestCASStore(other)
		reads := 0
		h := &routeHostAdapter{
			LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) {
				reads++
				if reads == 1 {
					return Clone(p), nil
				}
				return store.load()
			},
			SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
				return store.save(doc, rev, at)
			},
			LangFn: func(context.Context) string { return "en" },
		}
		if err := ReconcileRecovery(ctx, h, "t1", now); !errors.Is(err, ErrConflict) {
			t.Fatalf("replacement conflict = %v", err)
		}
		got, _ := store.load()
		if got.Revision != 0 || !got.CreatedAt.Equal(other.CreatedAt) || !got.ArchivedAt.Equal(other.ArchivedAt) {
			t.Fatalf("stale sweep wrote replacement: %+v", got)
		}
	}
}

func TestRetryStartRequiresOriginalFailureAndOpenDocument(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, change := range []string{"failed again", "archived", "archived during facts", "legacy unbound", "same failure"} {
		t.Run(change, func(t *testing.T) {
			p := testPipeline(t, 2)
			facts := failedStartFacts(now)
			pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStart, facts, now)
			switch change {
			case "failed again":
				facts = failedStartFacts(now.Add(time.Second))
			case "archived":
				p.ArchivedAt = now.Add(time.Second)
			case "legacy unbound":
				p.RecoveryOps[0].StartFailedAt = time.Time{}
			}
			store := newTestCASStore(p)
			calls := 0
			h := &routeHostAdapter{
				LangFn: func(context.Context) string { return "en" },
				LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
				SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
					return store.save(doc, rev, at)
				},
				TaskFactsFn: func(context.Context, string) TaskFacts {
					if change == "archived during facts" {
						cur, _ := store.load()
						cur.ArchivedAt = now.Add(time.Second)
						if _, err := store.save(cur, cur.Revision, now); err != nil {
							t.Fatal(err)
						}
					}
					return facts
				},
				RetryStartFn: func(_ context.Context, _ string, failedAt time.Time) (bool, error) {
					calls++
					if !failedAt.Equal(now) {
						t.Fatalf("wrong retry instance %v", failedAt)
					}
					return true, nil
				},
			}
			err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Minute))
			doc, _ := store.load()
			if change == "same failure" {
				if calls != 1 || err != nil || doc.RecoveryOps[0].CompletedAt.IsZero() {
					t.Fatalf("retry calls=%d err=%v op=%+v", calls, err, doc.RecoveryOps[0])
				}
			} else if calls != 0 || !errors.Is(err, ErrConflict) || !doc.RecoveryOps[0].Stale {
				t.Fatalf("stale retry calls=%d err=%v op=%+v", calls, err, doc.RecoveryOps[0])
			}
		})
	}
}

func TestCancelThenArchivePreservesReasonAndReplays(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := testPipeline(t, 2)
	if !CloseForTask(p, assistantwire.RolePipelineClosedTaskCancelled, now) {
		t.Fatal("cancel failed")
	}
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en"}
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive, IdempotencyKey: "archive"}
	first, replayed, err := Recover(ctx, h, "t1", in, now.Add(time.Second))
	if err != nil || replayed || first.ArchivedAt.IsZero() || first.ClosedReason != p.ClosedReason || !first.ClosedAt.Equal(now) || HasPendingRecovery(first) {
		t.Fatalf("archive result=%+v replay=%v err=%v", first, replayed, err)
	}
	next, replayed, err := Recover(ctx, h, "t1", in, now.Add(time.Minute))
	if err != nil || !replayed || next.Revision != first.Revision || next.ClosedReason != p.ClosedReason {
		t.Fatalf("replay result=%+v replay=%v err=%v", next, replayed, err)
	}
}

func TestRetiredSeatsAreReleasedAfterDispatchExpires(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.Current = 1
	p.Stages[1].VerifySeats[0].MachineID = "box"
	p.Stages[1].VerifySeats[0].SessionID = "retired"
	p.Stages[1].VerifySeats[0].StartedAt = now
	pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
	EnterParallelStage(p, p.Current)
	store := newTestCASStore(p)
	failed := errors.New("unlink failed")
	calls := 0
	h := &routeHostAdapter{
		LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return store.save(doc, rev, at)
		},
		LangFn: func(context.Context) string { return "en" },
		ReleaseSeatsFn: func(ctx context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
			return ReleaseRetiredSeats(ctx, nil, seats, func(seat assistantwire.RolePipelineVerifySeat) error {
				calls++
				if !seat.StartedAt.Equal(now) || seat.SessionID != "retired" {
					t.Fatalf("wrong seat %+v", seat)
				}
				if calls == 1 {
					return failed
				}
				return nil
			})
		},
	}
	if err := ReconcileRecovery(ctx, h, "t1", now); !errors.Is(err, failed) {
		t.Fatalf("unlink err=%v", err)
	}
	mid, _ := store.load()
	if !HasPendingRecovery(mid) || mid.RecoveryOps[0].Stale || !mid.RecoveryOps[0].SeatsReleasedAt.IsZero() {
		t.Fatalf("lost failed cleanup: %+v", mid.RecoveryOps[0])
	}
	if err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("old dispatch should expire after cleanup: %v", err)
	}
	done, _ := store.load()
	if calls != 2 || HasPendingRecovery(done) || !done.RecoveryOps[0].Stale || done.RecoveryOps[0].SeatsReleasedAt.IsZero() {
		t.Fatalf("cleanup calls=%d op=%+v", calls, done.RecoveryOps[0])
	}
}

type recoveryDeliveryStore struct {
	*deliveryFixture
	confirmed chan struct{}
}

func (d *recoveryDeliveryStore) Save(ctx context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := d.deliveryFixture.Save(ctx, doc, rev, at)
	if err == nil && doc.Delivery == nil {
		d.confirmed <- struct{}{}
	}
	return saved, err
}

// Exercise the actual asynchronous start and existing-session send paths. The next
// manager can see the newly started worker, which would otherwise attract a send.
func TestRecoveryDeliverySurvivesLostSettlementAcrossRestart(t *testing.T) {
	for _, start := range []bool{true, false} {
		ctx, now := t.Context(), time.Now().UTC()
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		if start {
			p.Current = 1
			p.Stages[p.Current].Worktree = false
		}
		var starts, sends atomic.Int32
		lost := errors.New("lost recovery settlement")
		newHost := func(store *testCASStore, fail bool) *routeHostAdapter {
			delivery := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: store}, confirmed: make(chan struct{}, 1)}
			delivery.call = func(method string, params, out any) error {
				if method != assistantwire.DeviceSessionSend {
					return errors.New("unexpected device method")
				}
				sends.Add(1)
				return json.Unmarshal([]byte(`{"ok":true}`), out)
			}
			manager := &managerHostAdapter{
				OnFn:       func(context.Context) bool { return true },
				LangFn:     func(context.Context) string { return "en" },
				LogfFn:     t.Logf,
				TitleFn:    func(string) string { return "Test" },
				NotesFn:    func(string) string { return "" },
				DeliveryFn: func(string) DeliveryHost { return delivery },
				UnknownFn:  func(error) bool { return false },
				StartWorkerFn: func(_ context.Context, _ string, _ assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, key proto.StartIdempotencyKey) (proto.Session, error) {
					starts.Add(1)
					return proto.Session{SessionID: "new", MachineID: "box", Agent: "codex"}, nil
				},
			}
			return &routeHostAdapter{
				LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
				SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
					if fail && !doc.RecoveryOps[0].CompletedAt.IsZero() {
						return nil, lost
					}
					return store.save(doc, rev, at)
				},
				LangFn:      func(context.Context) string { return "en" },
				TaskFactsFn: func(context.Context, string) TaskFacts { return TaskFacts{} },
				RedispatchKeyedFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
					ss, bound := StageSessionFor(doc, doc.Current)
					host := &dispatchTestHost{ManagerHost: manager, active: bound, agent: "codex", session: string(ss.SessionID),
						resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"}}
					if err := RedispatchStageWithKey(ctx, host, id, doc, key, at); err != nil {
						return err
					}
					select {
					case <-delivery.confirmed:
						return nil
					case <-time.After(3 * time.Second):
						return errors.New("delivery confirmation timed out")
					}
				},
			}
		}
		store := newTestCASStore(p)
		in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "recover"}
		if _, _, err := Recover(ctx, newHost(store, true), "t1", in, now); !errors.Is(err, lost) {
			t.Fatalf("start=%v settlement error=%v", start, err)
		}
		mid, _ := store.load()
		op := mid.RecoveryOps[0]
		if !op.Pending || op.DeliveryTarget == nil || (op.DeliveryTarget.SessionID == "") != start ||
			op.DeliveredAt.IsZero() || op.DeliveredSession == "" || !StageBoundToAgent(mid, "box", op.DeliveredSession) || mid.Delivery != nil {
			t.Fatalf("start=%v lost delivery receipt %+v", start, op)
		}
		restarted := newTestCASStore(mid)
		next := newHost(restarted, false)
		if err := ReconcileRecovery(ctx, next, "t1", now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		final, replay, err := Recover(ctx, next, "t1", in, now.Add(2*time.Minute))
		if err != nil || !replay || HasPendingRecovery(final) || final.RecoveryOps[0].CompletedAt.IsZero() {
			t.Fatalf("start=%v op=%+v replay=%v err=%v", start, final, replay, err)
		}
		if start && (starts.Load() != 1 || sends.Load() != 0) || !start && (starts.Load() != 0 || sends.Load() != 1) {
			t.Fatalf("start=%v starts=%d sends=%d", start, starts.Load(), sends.Load())
		}
	}
}

func TestRecoveryCannotSettleWhileWorkspaceIsPrepared(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := testPipeline(t, 2)
	pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
	store := newTestCASStore(p)
	host := &recoveryFixture{testCASStore: store}
	delivery := &deliveryFixture{testCASStore: store}
	claimed, err := claimRecoveryOp(ctx, host, "t1", p.RecoveryOps[0], now)
	if err != nil {
		t.Fatal(err)
	}
	op := claimed.RecoveryOps[0]
	preparing, err := ClaimDeliveryWithKey(ctx, delivery, claimed, assistantwire.RolePipelineStageSession{MachineID: "box"}, "", op.EffectKey, now)
	if err != nil {
		t.Fatal(err)
	}
	path, err := PrepareWorkspace(ctx, delivery, preparing, assistantwire.RolePipelineStageSession{}, func() (string, error) {
		_, settleErr := completeRecoveryOp(ctx, host, "t1", op, now.Add(time.Second))
		if !errors.Is(settleErr, ErrConflict) {
			t.Fatalf("premature settlement: %v", settleErr)
		}
		releaseRecoveryClaim(ctx, host, "t1", op, now.Add(time.Second), false)
		return "/work", nil
	})
	if err != nil || path != "/work" || !StillClaimed(ctx, delivery, preparing.Delivery) {
		t.Fatalf("workspace path=%q err=%v", path, err)
	}
	got, _ := store.load()
	if !got.RecoveryOps[0].CompletedAt.IsZero() || !got.RecoveryOps[0].Pending || got.Delivery == nil || got.Delivery.Target.Cwd != path {
		t.Fatalf("workspace lost pending claim %+v", got)
	}
}

func TestRecoveryDoesNotRedispatchToANewBinding(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, confirmed := range []bool{false, true} {
		p := testPipeline(t, 2)
		pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
		BindStageSession(p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "new"}, now)
		if confirmed {
			p.RecoveryOps[0].DeliveredAt, p.RecoveryOps[0].DeliveredSession = now, "new"
			p.Current++
		}
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en"}
		err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Minute))
		got, _ := h.load()
		op := got.RecoveryOps[0]
		if h.redispatch != 0 || op.Pending {
			t.Fatalf("confirmed=%v dispatches=%d op=%+v err=%v", confirmed, h.redispatch, op, err)
		}
		if confirmed {
			if op.Stale || op.CompletedAt.IsZero() || err != nil {
				t.Fatalf("confirmed delivery lost after stage advance: %+v, %v", op, err)
			}
		} else if !op.Stale || !errors.Is(err, ErrConflict) {
			t.Fatalf("unconfirmed delivery adopted a new binding: %+v, %v", op, err)
		}
	}
}

// Lose the process immediately after the claim commits. No callback from
// the original manager is allowed to start a worker after this point.
type crashAfterStageClaim struct {
	*deliveryFixture
	crashed error
}

func (d *crashAfterStageClaim) Save(ctx context.Context, p *assistantwire.RolePipeline, rev int64, now time.Time) (*assistantwire.RolePipeline, error) {
	if _, err := d.deliveryFixture.Save(ctx, p, rev, now); err != nil {
		return nil, err
	}
	return nil, d.crashed
}

func TestRecoveryRestartBetweenClaimAndStartRPC(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, action := range []assistantwire.RolePipelineRecoveryAction{assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock} {
		t.Run(string(action), func(t *testing.T) {
			p := stoppedStagePipeline(t, now)
			p.State, p.Current = assistantwire.RolePipelineNeedsUser, 1
			p.StageSessions[0].Cwd = "/work"
			p.Stages[p.Current].Worktree = false
			pendingAction(t, p, action, TaskFacts{}, now)
			key := p.RecoveryOps[0].EffectKey
			var starts, sends atomic.Int32
			manager := func(h DeliveryHost) *dispatchTestHost {
				return &dispatchTestHost{
					resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"},
					ManagerHost: &managerHostAdapter{
						OnFn:       func(context.Context) bool { return true },
						LangFn:     func(context.Context) string { return "en" },
						TitleFn:    func(string) string { return "Test" },
						NotesFn:    func(string) string { return "" },
						UnknownFn:  func(error) bool { return false },
						LogfFn:     t.Logf,
						DeliveryFn: func(string) DeliveryHost { return h },
						StartWorkerFn: func(_ context.Context, _ string, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, got proto.StartIdempotencyKey) (proto.Session, error) {
							starts.Add(1)
							if string(got) != key || launch.Workdir != "/work" || launch.Machine != "box" {
								t.Errorf("replayed a different start: key=%s launch=%+v", got, launch)
							}
							return proto.Session{MachineID: "box", SessionID: "new", Agent: "codex"}, nil
						},
					},
				}
			}
			original := &crashAfterStageClaim{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, crashed: errors.New("lost after save")}
			if err := RedispatchStageWithKey(ctx, manager(original), "t1", p, key, now); !errors.Is(err, original.crashed) {
				t.Fatal(err)
			}
			snapshot, _ := original.load()
			if snapshot.Delivery == nil || snapshot.Delivery.StartFrom == nil || !snapshot.Delivery.StartAttemptedAt.IsZero() ||
				!snapshot.RecoveryOps[0].Pending || !snapshot.RecoveryOps[0].CompletedAt.IsZero() || starts.Load() != 0 {
				t.Fatalf("unexpected execution before restart: %+v", snapshot)
			}
			store := newTestCASStore(snapshot)
			recovery := &recoveryFixture{testCASStore: store, lang: "en"}
			in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: action}
			if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(time.Minute)); !errors.Is(err, ErrConflict) || replay {
				t.Fatalf("unsubmitted claim replay=%t err=%v", replay, err)
			}
			if err := ReconcileRecovery(ctx, recovery, "t1", now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if waiting, _ := store.load(); !waiting.RecoveryOps[0].Pending {
				t.Fatal("a delivery claim alone settled recovery")
			}
			worker := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: store}, confirmed: make(chan struct{}, 1)}
			worker.call = func(method string, params, out any) error {
				if method != proto.MethodStartStatus {
					sends.Add(1)
					return errors.New("unexpected send")
				}
				if string(params.(proto.StartStatusParams).IdempotencyKey) != key {
					t.Fatal("queried the wrong start")
				}
				*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown}
				return nil
			}
			if err := ReconcileDelivery(ctx, worker, snapshot, now.Add(6*time.Minute), manager(worker)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-worker.confirmed:
			case <-time.After(3 * time.Second):
				t.Fatal("replayed start did not commit")
			}
			confirmed, _ := store.load()
			if confirmed.Delivery != nil || confirmed.RecoveryOps[0].DeliveredSession != "new" || confirmed.RecoveryOps[0].DeliveredAt.IsZero() {
				t.Fatalf("missing worker receipt: %+v", confirmed)
			}
			restarted := &recoveryFixture{testCASStore: newTestCASStore(confirmed), lang: "en"}
			if err := ReconcileRecovery(ctx, restarted, "t1", now.Add(7*time.Minute)); err != nil {
				t.Fatal(err)
			}
			done, replay, err := Recover(ctx, restarted, "t1", in, now.Add(8*time.Minute))
			if err != nil || !replay || done.RecoveryOps[0].Pending || done.RecoveryOps[0].CompletedAt.IsZero() ||
				starts.Load() != 1 || sends.Load() != 0 || restarted.redispatch != 0 || recovery.redispatch != 0 {
				t.Fatalf("replay=%t starts=%d sends=%d err=%v", replay, starts.Load(), sends.Load(), err)
			}
		})
	}
}

func TestRecoveryUnknownAttemptNeverClaimsSuccess(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, legacy := range []bool{false, true} {
		p := stoppedStagePipeline(t, now)
		p.Current = 1
		pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
		op := &p.RecoveryOps[0]
		target := assistantwire.RolePipelineStageSession{MachineID: "box", StageIndex: 1, At: now}
		op.DeliveryTarget = &target
		p.Delivery = &assistantwire.RoleStageDelivery{Key: proto.StartIdempotencyKey(op.EffectKey), Target: target, PriorState: p.State,
			StartFrom: &p.StageSessions[0], StartAttemptedAt: now}
		if legacy {
			op.Pending, op.CompletedAt = false, now
			p.Delivery.StartFrom = nil
		}
		store := newTestCASStore(p)
		h := &deliveryFixture{testCASStore: store}
		recovery := &recoveryFixture{testCASStore: store, lang: "en"}
		in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: op.Action}
		safe := false
		h.call = func(method string, params, out any) error {
			if method != proto.MethodStartStatus {
				t.Fatal("unexpected side effect")
			}
			*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: safe}
			return nil
		}
		if err := ReconcileDelivery(ctx, h, p, now.Add(6*time.Minute), &dispatchTestHost{}); err != nil {
			t.Fatal(err)
		}
		if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(7*time.Minute)); !errors.Is(err, ErrConflict) || replay {
			t.Fatalf("legacy=%v unknown attempt replay=%t err=%v", legacy, replay, err)
		}
		waiting, _ := store.load()
		if waiting.Delivery == nil {
			t.Fatal("ambiguous start dropped")
		}
		if !legacy {
			// Expiry on the manager's clock does not prove absence on the
			// computer. No transport rotation or replay is allowed yet.
			if err := ReconcileDelivery(ctx, h, waiting, now.Add(proto.StartIdempotencyKeep+time.Minute), &dispatchTestHost{}); err != nil {
				t.Fatal(err)
			}
			unknown, _ := store.load()
			if unknown.Delivery == nil || unknown.Delivery.StartKey != "" || !unknown.RecoveryOps[0].Pending || !unknown.RecoveryOps[0].CompletedAt.IsZero() {
				t.Fatalf("unknown start lost its pending attempt: %+v", unknown)
			}
			continue
		}
		safe = true
		if err := ReconcileDelivery(ctx, h, waiting, now.Add(proto.StartIdempotencyKeep+time.Minute), &dispatchTestHost{}); err != nil {
			t.Fatal(err)
		}
		failed, _ := store.load()
		if failed.Delivery != nil || failed.State != assistantwire.RolePipelineNeedsUser || !failed.RecoveryOps[0].Stale || !failed.RecoveryOps[0].CompletedAt.IsZero() {
			t.Fatalf("legacy=%v unexecuted outcome %+v", legacy, failed)
		}
		if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(proto.StartIdempotencyKeep+2*time.Minute)); !errors.Is(err, ErrConflict) || replay {
			t.Fatalf("legacy=%v confirmed miss replay=%t err=%v", legacy, replay, err)
		}
	}
}
