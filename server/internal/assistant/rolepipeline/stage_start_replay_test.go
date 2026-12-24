package rolepipeline

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stop the asynchronous owner immediately after a durable write. No
// compensation from that process can alter the snapshot used for restart.
type interruptedStartStore struct {
	*deliveryFixture
	stop     func(*assistantwire.RoleStageDelivery) bool
	snapshot chan *assistantwire.RolePipeline
}

func (s *interruptedStartStore) Save(ctx context.Context, p *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := s.deliveryFixture.Save(ctx, p, rev, at)
	if err == nil && saved.Delivery != nil && s.stop(saved.Delivery) {
		s.snapshot <- saved
		runtime.Goexit()
	}
	return saved, err
}

type checkoutNodeHost struct{ localws.Host }

func (checkoutNodeHost) RealPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func stageCheckoutRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Example", "-c", "user.email=me@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Initial"},
	} {
		if _, err := localws.Git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir, filepath.Join(t.TempDir(), "checkout")
}

func TestStageStartCrashReplaysOneNodeExecution(t *testing.T) {
	for _, point := range []string{"workspace-lease", "git-created", "workspace-created", "workspace-ready", "start-attempt"} {
		t.Run(point, func(t *testing.T) {
			ctx, now, dir := t.Context(), time.Now().UTC(), t.TempDir()
			issued := now
			if point == "start-attempt" {
				// Age the key past the real node's retry window.
				issued = now.Add(-proto.StartIdempotencyKeep - time.Hour)
			}
			p := stoppedStagePipeline(t, issued)
			p.State, p.Current = assistantwire.RolePipelineNeedsUser, 1
			source, checkout := "/source", "/checkout"
			physical := point == "git-created" || point == "workspace-created"
			if physical {
				source, checkout = stageCheckoutRepo(t)
			}
			p.StageSessions[0].Cwd = source
			p.Stages[1].Worktree = true
			pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, issued)
			key := proto.StartIdempotencyKey(p.RecoveryOps[0].EffectKey)
			var worktrees, requests, executions atomic.Int32
			submitted := make(chan proto.StartIdempotencyKey, 1)
			manager := func(h DeliveryHost) *dispatchTestHost {
				return &dispatchTestHost{
					resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: source, Capability: "workspace"},
					ManagerHost: &managerHostAdapter{
						OnFn:       func(context.Context) bool { return true },
						LangFn:     func(context.Context) string { return "en" },
						TitleFn:    func(string) string { return "test" },
						NotesFn:    func(string) string { return "" },
						UnknownFn:  func(error) bool { return false },
						LogfFn:     t.Logf,
						DeliveryFn: func(string) DeliveryHost { return h },
						NewWorktreeFn: func(ctx context.Context, _ string, _ int, _, cwd string, permit WorkspacePermit) (string, error) {
							workspaceKey, permitErr := permit(true)
							if permitErr != nil {
								return "", permitErr
							}
							if !physical {
								worktrees.Add(1)
								return checkout, nil
							}
							doc, err := h.Load(ctx)
							if err != nil || workspaceKey == "" || workspaceKey == string(key) || doc.Delivery.WorkspaceKey != workspaceKey || cwd != source {
								t.Error("checkout escaped its durable workspace key")
							}
							crash := func(where string) {
								if first, ok := h.(*interruptedStartStore); ok && point == where {
									first.snapshot <- doc
									runtime.Goexit()
								}
							}
							// Each request gets a fresh node with only the on-disk journal.
							node := localws.New(&localws.State{}, dir, dir, nil, false, checkoutNodeHost{})
							in := localws.WorktreeCreateParams{WorkspaceKey: workspaceKey, ForAgent: true, Cwd: cwd, Branch: "role-task-2", Path: checkout}
							result, err := node.CreateWorktreeOnce(ctx, in, true, func() (proto.WorktreeCreateResult, error) {
								worktrees.Add(1)
								if _, err := localws.Git(ctx, cwd, "worktree", "add", "-b", in.Branch, "--", checkout); err != nil {
									return proto.WorktreeCreateResult{}, err
								}
								crash("git-created")
								return proto.WorktreeCreateResult{Path: checkout, Branch: in.Branch}, nil
							})
							if err != nil {
								t.Errorf("checkout: %v", err)
								return "", err
							}
							crash("workspace-created")
							return result.Path, nil
						},
						StartWorkerFn: func(ctx context.Context, _ string, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, transport proto.StartIdempotencyKey) (proto.Session, error) {
							requests.Add(1)
							snapshot, err := h.Load(ctx)
							if err != nil || snapshot.Delivery == nil || snapshot.Delivery.Key != key || startTransportKey(snapshot.Delivery) != transport ||
								snapshot.Delivery.StartAttemptedAt.IsZero() || snapshot.Delivery.WorkspaceReadyAt.IsZero() || launch.Workdir != checkout {
								t.Error("RPC escaped its persisted checkout and attempt")
							}
							_, finish, err := (&startreceipt.Store{}).Begin(ctx, dir, transport)
							if err != nil || finish == nil {
								t.Errorf("node did not accept the start: %v", err)
								return proto.Session{}, err
							}
							executions.Add(1)
							if err := finish(map[string]any{"session": proto.Session{SessionID: "worker"}}, &err); err != nil {
								t.Errorf("commit node receipt: %v", err)
							}
							submitted <- transport
							return proto.Session{}, context.DeadlineExceeded // reply lost across restart
						},
					},
				}
			}
			first := &interruptedStartStore{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, snapshot: make(chan *assistantwire.RolePipeline, 1),
				stop: func(op *assistantwire.RoleStageDelivery) bool {
					switch point {
					case "workspace-lease":
						return !op.WorkspaceLeaseUntil.IsZero()
					case "workspace-ready":
						return !op.WorkspaceReadyAt.IsZero()
					default:
						return !op.StartAttemptedAt.IsZero()
					}
				}}
			if err := RedispatchStageWithKey(ctx, manager(first), "t1", p, string(key), issued); err != nil {
				t.Fatal(err)
			}
			var snapshot *assistantwire.RolePipeline
			select {
			case snapshot = <-first.snapshot:
			case <-time.After(12 * time.Second):
				t.Fatal("did not reach crash point")
			}
			if requests.Load() != 0 || !snapshot.RecoveryOps[0].Pending || snapshot.Delivery.StartAttemptedAt.IsZero() != (point != "start-attempt") {
				t.Fatalf("premature attempt at %s: %+v", point, snapshot.Delivery)
			}
			var probed []proto.StartIdempotencyKey
			probe := func(method string, params, out any) error {
				if method != proto.MethodStartStatus {
					return errors.New("unexpected send")
				}
				requested := params.(proto.StartStatusParams).IdempotencyKey
				probed = append(probed, requested)
				status, err := (&startreceipt.Store{}).Status(ctx, dir, requested, func(context.Context) (string, bool, error) { return "", false, nil })
				*out.(*proto.StartStatus) = status
				return err
			}
			next := &deliveryFixture{testCASStore: newTestCASStore(snapshot), call: probe}
			pending, _ := next.load()
			if point == "workspace-lease" || physical {
				if physical && (worktrees.Load() != 1 || !snapshot.Delivery.WorkspaceReadyAt.IsZero() || snapshot.Delivery.Target.Cwd != source) {
					t.Fatalf("crash missed the physical checkout gap: %+v", snapshot.Delivery)
				}
				if err := ReconcileDelivery(ctx, next, pending, now, manager(next)); err != nil || len(probed) != 0 || !physical && worktrees.Load() != 0 {
					t.Fatalf("active preparation lease stolen: %v", err)
				}
				now = pending.Delivery.WorkspaceLeaseUntil.Add(time.Second)
			}
			if err := ReconcileDelivery(ctx, next, pending, now, manager(next)); err != nil {
				t.Fatal(err)
			}
			var transport proto.StartIdempotencyKey
			select {
			case transport = <-submitted:
			case <-time.After(12 * time.Second):
				t.Fatal("no worker submitted after restart")
			}
			if (transport != key) != (point == "start-attempt") {
				t.Fatalf("wrong transport key after %s", point)
			}
			mid, _ := next.load()
			if physical && (mid.Delivery.WorkspaceKey != snapshot.Delivery.WorkspaceKey || mid.Delivery.Target.Cwd != checkout) {
				t.Fatalf("did not recover the exact checkout: %+v", mid.Delivery)
			}
			last := &deliveryFixture{testCASStore: newTestCASStore(mid), call: probe}
			confirm, _ := last.load()
			if err := ReconcileDelivery(ctx, last, confirm, now.Add(time.Minute), manager(last)); err != nil {
				t.Fatal(err)
			}
			recovery := &recoveryFixture{testCASStore: last.testCASStore, lang: "en"}
			if err := ReconcileRecovery(ctx, recovery, "t1", now.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: assistantwire.RolePipelineRecoveryActionRetryStage}
			done, replay, err := Recover(ctx, recovery, "t1", in, now.Add(3*time.Minute))
			if err != nil || !replay || done.Delivery != nil || done.RecoveryOps[0].EffectKey != string(key) || done.RecoveryOps[0].DeliveredSession != "worker" ||
				len(probed) != 2 || probed[0] != key || probed[1] != transport || worktrees.Load() != 1 || requests.Load() != 1 || executions.Load() != 1 || recovery.redispatch != 0 {
				t.Fatalf("replay=%v probes=%v checkouts=%d requests=%d launches=%d err=%v", replay, probed, worktrees.Load(), requests.Load(), executions.Load(), err)
			}
		})
	}
}

func TestStageStartFencesExpiredWorkspaceOwner(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.Current = 1
	from := p.StageSessions[0]
	target := assistantwire.RolePipelineStageSession{StageIndex: 1, MachineID: "box", Worktree: true}
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	old, err := claimStageDelivery(ctx, h, p, target, "", "", now, from)
	if err != nil {
		t.Fatal(err)
	}
	if err := claimStartStep(ctx, h, old, true, now); err != nil {
		t.Fatal(err)
	}
	next, _ := h.load()
	takeover := old.Delivery.WorkspaceLeaseUntil.Add(time.Second)
	if err := claimStartStep(ctx, h, next, false, takeover); !errors.Is(err, ErrConflict) {
		t.Fatalf("unprepared launch after lease expiry: %v", err)
	}
	if err := claimStartStep(ctx, h, next, true, takeover); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareWorkspace(ctx, h, old, from, func() (string, error) { return "/late", nil }); !errors.Is(err, ErrConflict) {
		t.Fatalf("late preparation replaced the new owner's checkout: %v", err)
	}
	if _, err := PrepareWorkspace(ctx, h, next, from, func() (string, error) { return "/current", nil }); err != nil {
		t.Fatal(err)
	}
	if err := claimStartStep(ctx, h, next, false, takeover); err != nil {
		t.Fatal(err)
	}
	if err := FinishDelivery(ctx, h, old.Delivery, "late", "", nil, takeover); !errors.Is(err, ErrConflict) {
		t.Fatalf("late owner bound a worker: %v", err)
	}
	got, _ := h.load()
	if got.Delivery == nil || got.Delivery.Target.Cwd != "/current" || got.Delivery.StartAttemptedAt.IsZero() || h.links != 0 {
		t.Fatalf("lost current attempt: %+v", got)
	}
}
