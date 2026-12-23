package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecoveryCASCannotClearConcurrentSupervisorTakeover(t *testing.T) {
	for _, action := range []assistantwire.RolePipelineRecoveryAction{
		assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock,
	} {
		t.Run(string(action), func(t *testing.T) {
			now := time.Now().UTC()
			p := stoppedStagePipeline(t, now)
			p.State = assistantwire.RolePipelineNeedsUser
			store := newTestCASStore(p)
			backend := &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{SupervisorSession: "supervisor"}}
			// The takeover wins precisely when the old request tries its first CAS.
			h := &routeHostAdapter{LoadFn: backend.Load, LangFn: backend.Lang, TaskFactsFn: backend.TaskFacts}
			writes := 0
			h.SaveFn = func(ctx context.Context, _ *assistantwire.RolePipeline, _ int64, _ time.Time) (*assistantwire.RolePipeline, error) {
				writes++
				if writes != 1 {
					t.Fatal("old recovery tried to write after the takeover")
				}
				in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "takeover"}
				if _, _, err := Recover(ctx, backend, "t1", in, now.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				return nil, ErrConflict
			}
			in := assistantwire.RolePipelineRecoverRequest{Action: action, IdempotencyKey: "old"}
			if _, _, err := Recover(t.Context(), h, "t1", in, now); !errors.Is(err, ErrConflict) {
				t.Fatalf("CAS loser did not return a conflict: %v", err)
			}
			cur, _ := store.load()
			dispatches, _, notifications, _, _ := backend.counts()
			if !cur.HandedOffToSupervisor || cur.Supervisor != "supervisor" || len(cur.RecoveryOps) != 1 ||
				cur.RecoveryOps[0].Key != "takeover" || dispatches != 0 || notifications != 1 {
				t.Fatalf("the concurrent takeover was modified: %+v", cur)
			}
		})
	}
}

func TestDecisionResumeDefersOnBoundSessionReadFailure(t *testing.T) {
	for _, phase := range []string{"before_claim", "before_send"} {
		t.Run(phase, func(t *testing.T) {
			now := time.Now().UTC()
			p := stoppedStagePipeline(t, now)
			pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
			p.RecoveryOps[0].DecisionResume = true
			dev := &selfHealHost{testCASStore: newTestCASStore(p), known: false}
			h := NewRouteHost()
			h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return dev.load() }
			h.SaveFn, h.LangFn = dev.Save, dev.Lang
			h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{} }
			listKnown := phase == "before_send"
			h.SessionsFn = func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool) {
				return dev.sessions, listKnown
			}
			dispatches := 0
			h.RedispatchKeyedFn = func(ctx context.Context, _ string, p *assistantwire.RolePipeline, key string, now time.Time) error {
				dispatches++
				ss, _ := StageSessionFor(p, p.Current)
				return SendStageWithKey(ctx, dev, p, ss, "Continue after the decision", func(error) bool { return false }, key)
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", now); !errors.Is(err, ErrTaskFactsUnavailable) {
				t.Fatalf("the read error should defer recovery: %v", err)
			}
			cur, _ := dev.load()
			if dev.sendCount() != 0 || !cur.RecoveryOps[0].Pending || cur.Delivery != nil || cur.RecoveryOps[0].DeliveryTarget != nil {
				t.Fatalf("the read failure consumed the resume obligation: %+v", cur)
			}
			wantDispatches := 0
			if phase == "before_send" {
				wantDispatches = 1
			}
			if dispatches != wantDispatches {
				t.Fatalf("dispatch attempts = %d, want %d", dispatches, wantDispatches)
			}
			listKnown, dev.known = true, true
			dev.sessions = []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}
			if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			cur, _ = dev.load()
			if dev.sendCount() != 0 || dispatches != wantDispatches || cur.RecoveryOps[0].Pending || cur.RecoveryOps[0].CompletedAt.IsZero() {
				t.Fatalf("the already-working session was dispatched again or not settled: %+v", cur)
			}
		})
	}
}
