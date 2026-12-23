package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHotSwapExactKeysRestoreFutureRoleAndDispatchOnce(t *testing.T) {
	for _, tc := range []struct{ name, first, last string }{
		{"whitespace", "review this", "review  this"},
		{"long prefix", strings.Repeat("p", 220) + "a", strings.Repeat("p", 220) + "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			store := newTestCASStore(testPipeline(t, 2))
			var messages []string
			dev := &deliveryFixture{testCASStore: store, call: func(method string, args, out any) error {
				if method != assistantwire.DeviceSessionSend {
					t.Fatalf("unexpected device call: %s", method)
				}
				params := args.(map[string]any)
				if params["session_id"] != "reviewer" {
					t.Fatalf("handoff went to %v", params["session_id"])
				}
				messages = append(messages, params["text"].(string))
				return json.Unmarshal([]byte(`{"ok":true}`), out)
			}}
			h := &routeHostAdapter{
				LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
				SaveFn: dev.Save, LangFn: func(context.Context) string { return "en" },
				TaskFactsFn:          func(context.Context, string) TaskFacts { return TaskFacts{} },
				CollaborationRolesFn: func(context.Context) []assistantwire.CollaborationRole { return rulesTestRoles() },
				DispatchFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
					target, _ := StageSessionFor(p, p.Current)
					return SendStageWithKey(ctx, dev, p, target, StageMessage(p, p.Current, "en", "Review", ""), func(error) bool { return false }, "")
				},
			}
			cases := []assistantwire.RolePipelineHotSwapRequest{
				{StageIndex: 2, Role: "@codeinsight", IdempotencyKey: "start"},
				{StageIndex: 2, Role: "@review", IdempotencyKey: tc.first},
				{StageIndex: 2, Role: "@dev", IdempotencyKey: "intermediate"},
				{StageIndex: 2, Role: "@review", IdempotencyKey: tc.last, Reason: "Check the revised evidence"},
			}
			for i, in := range cases {
				got, err := HotSwap(t.Context(), h, "t1", in, now.Add(time.Duration(i)*time.Second))
				if err != nil || got.Stages[2].Role != in.Role || len(got.HotSwaps) != i+1 || got.HotSwaps[i].RequestKey != in.IdempotencyKey {
					t.Fatalf("assignment %d was lost or replayed: %+v, %v", i, got, err)
				}
			}
			if len(messages) != 0 {
				t.Fatal("future-stage change woke a worker early")
			}
			p, _ := store.load()
			p.Current = 2
			p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "reviewer", At: now})
			if _, err := store.save(p, p.Revision, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				got, err := HotSwap(t.Context(), h, "t1", cases[3], now.Add(time.Minute))
				if err != nil || !got.HotSwaps[3].HandoffSent || got.HotSwaps[1].HandoffSent {
					t.Fatalf("wrong handoff settled: %+v, %v", got, err)
				}
			}
			if len(messages) != 1 || !strings.Contains(messages[0], cases[3].Reason) {
				t.Fatalf("latest future role did not dispatch once: %v", messages)
			}
		})
	}
}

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
	for _, tc := range []struct{ phase, state string }{
		{"before_claim", "working"}, {"before_send", "working"},
		{"before_claim", "idle"}, {"before_send", "idle"},
	} {
		t.Run(tc.phase+"/"+tc.state, func(t *testing.T) {
			now := time.Now().UTC()
			p := stoppedStagePipeline(t, now)
			pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
			p.RecoveryOps[0].DecisionResume = true
			dev := &selfHealHost{testCASStore: newTestCASStore(p), known: false}
			h := NewRouteHost()
			h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return dev.load() }
			h.SaveFn, h.LangFn = dev.Save, dev.Lang
			h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{} }
			listKnown := tc.phase == "before_send"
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
			if tc.phase == "before_send" {
				wantDispatches = 1
			}
			if dispatches != wantDispatches {
				t.Fatalf("dispatch attempts = %d, want %d", dispatches, wantDispatches)
			}
			listKnown, dev.known = true, true
			wantSends := 0
			dev.sessions = idleSession()
			if tc.state == "idle" {
				wantSends, wantDispatches = 1, wantDispatches+1
			} else {
				dev.sessions[0].State = proto.StateWorking
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
			cur, _ = dev.load()
			if dev.sendCount() != wantSends || dispatches != wantDispatches || cur.RecoveryOps[0].Pending || cur.RecoveryOps[0].CompletedAt.IsZero() {
				t.Fatalf("resume did not settle as observed: got %d sends, want %d: %+v", dev.sendCount(), wantSends, cur)
			}
		})
	}
}
