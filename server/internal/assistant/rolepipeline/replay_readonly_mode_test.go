package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// unguardedStageHost runs the stage before on instructions alone, in a session the next stage could reuse.
type unguardedStageHost struct{ *dispatchTestHost }

func (h unguardedStageHost) ResolvedLaunchFor(string, string) (assistantwire.ResolvedLaunchWire, bool) {
	prior := h.resolved
	prior.Todo, prior.ReadonlyMode = "t1", "prompt"
	return prior, true
}

// Protection was back when a stage claimed a new Agent, and is off again before that Agent starts (#46122). The replay
// follows the claim. Working the choice out again would now reuse the running session, which the claim cannot match, and
// the stage would wait forever.
func TestReplayKeepsTheNewAgentOfItsClaim(t *testing.T) {
	for _, tc := range []struct {
		name, now string
		retrySafe bool
	}{
		{"still protected", "sandbox", false},
		{"instructions again, never sent", "prompt", false},
		{"instructions again, refused by the computer", "prompt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, now := t.Context(), time.Now().UTC()
			p := testPipeline(t, 2)
			p.State, p.Current = assistantwire.RolePipelineRunning, 1
			p.Stages[0].ReadOnly, p.Stages[1].ReadOnly, p.Stages[1].Worktree = true, true, false
			p.StageSessions = []assistantwire.RolePipelineStageSession{{
				MachineID: "box", SessionID: "s1", Agent: "claude", Launcher: "claude", Cwd: "/non-git", ReadOnly: true, At: now,
			}}
			starts := make(chan string, 4)
			manager := func(h DeliveryHost, setting string) ManagerHost {
				return unguardedStageHost{&dispatchTestHost{
					agent: "claude", session: "s1", active: true,
					resolved: assistantwire.ResolvedLaunchWire{
						Machine: "box", Workdir: "/non-git", Runtime: "claude", LegacyLauncher: "claude", Capability: "readonly", ReadonlyMode: setting,
					},
					ManagerHost: &managerHostAdapter{
						OnFn: func(context.Context) bool { return true }, LangFn: func(context.Context) string { return "en" },
						TitleFn: func(string) string { return "Test" }, NotesFn: func(string) string { return "" },
						UnknownFn: func(error) bool { return false }, LogfFn: t.Logf, DeliveryFn: func(string) DeliveryHost { return h },
						StartWorkerFn: func(_ context.Context, _ string, _ assistantwire.RolePipelineStage, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, _ proto.StartIdempotencyKey) (proto.Session, error) {
							starts <- launch.ReadonlyMode
							return proto.Session{MachineID: "box", SessionID: "s2", Agent: "claude"}, nil
						},
					},
				}}
			}
			lost := &crashAfterStageClaim{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, crashed: errors.New("lost after save")}
			if err := HandoffStage(ctx, manager(lost, "sandbox"), "t1", p, 1); !errors.Is(err, lost.crashed) {
				t.Fatal(err)
			}
			claimed, _ := lost.load()
			if claimed.Delivery == nil || claimed.Delivery.Target.SessionID != "" || claimed.Delivery.Previous != "s1" {
				t.Fatalf("the stage did not claim a new Agent: %+v", claimed.Delivery)
			}
			worker := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(claimed)}, confirmed: make(chan struct{}, 1)}
			worker.call = func(method string, _, out any) error {
				if method != proto.MethodStartStatus {
					return errors.New("unexpected " + method)
				}
				*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: tc.retrySafe}
				return nil
			}
			if err := ReconcileDelivery(ctx, worker, claimed, now.Add(6*time.Minute), manager(worker, tc.now)); err != nil {
				t.Fatalf("replay: %v", err)
			}
			select {
			case setting := <-starts:
				if setting != tc.now {
					t.Errorf("the new Agent starts with readonly_mode %s, want the current %s", setting, tc.now)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the claimed Agent never started")
			}
		})
	}
}

// A review claimed on a computer that could not hold its Agent, and started again on one that can by now, or the other way
// round: the claim's Agent starts either way, and the record says what holds it.
func TestReplayedReviewRecordsWhatHoldsIt(t *testing.T) {
	for _, tc := range []struct{ claimed, now string }{
		{assistantwire.ReadonlyModeInstructions, "sandbox"}, {"sandbox", assistantwire.ReadonlyModeInstructions},
	} {
		ctx, now := t.Context(), time.Now().UTC()
		p := atReview(t).pipeline
		starts := make(chan string, 4)
		manager := func(h DeliveryHost, mode string) ManagerHost {
			resolved := assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: "/code", Runtime: "agy", LegacyLauncher: "agy", Capability: "readonly", ReadonlyMode: mode, PipelineReview: true}
			return &dispatchTestHost{agent: "claude", session: "s_dev", active: true, resolved: resolved, ManagerHost: &managerHostAdapter{
				OnFn: func(context.Context) bool { return true }, LangFn: func(context.Context) string { return "en" },
				TitleFn: func(string) string { return "Test" }, NotesFn: func(string) string { return "" },
				UnknownFn: func(error) bool { return false }, LogfFn: t.Logf, DeliveryFn: func(string) DeliveryHost { return h },
				ResolvedLaunchForFn: func(string, string) (assistantwire.ResolvedLaunchWire, bool) {
					return assistantwire.ResolvedLaunchWire{}, false
				},
				StartWorkerFn: func(_ context.Context, _ string, _ assistantwire.RolePipelineStage, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, _ proto.StartIdempotencyKey) (proto.Session, error) {
					starts <- launch.LegacyLauncher + " " + launch.ReadonlyMode
					return proto.Session{MachineID: "box", SessionID: "s_review", Agent: "agy"}, nil
				},
			}}
		}
		lost := &crashAfterStageClaim{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, crashed: errors.New("lost after save")}
		if err := HandoffStage(ctx, manager(lost, tc.claimed), "t1", p, 2); !errors.Is(err, lost.crashed) {
			t.Fatal(err)
		}
		claimed, _ := lost.load()
		worker := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(claimed)}, confirmed: make(chan struct{}, 1)}
		worker.call = func(method string, _, out any) error {
			if method != proto.MethodStartStatus {
				return errors.New("unexpected " + method)
			}
			*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown}
			return nil
		}
		if err := ReconcileDelivery(ctx, worker, claimed, now.Add(6*time.Minute), manager(worker, tc.now)); err != nil {
			t.Fatalf("replay: %v", err)
		}
		select {
		case got := <-starts:
			if got != "agy "+tc.now {
				t.Errorf("claimed %s: started %s", tc.claimed, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the claimed review never started")
		}
		tick, timeout := time.NewTicker(2*time.Millisecond), time.After(3*time.Second)
		for bound := false; !bound; {
			select {
			case <-tick.C:
			case <-timeout:
				t.Fatal("the review is not on record")
			}
			doc, _ := worker.load()
			var ss assistantwire.RolePipelineStageSession
			if ss, bound = StageSessionFor(doc, 2); bound && (ss.ReadonlyMode != tc.now || !ss.ReadOnly) {
				t.Errorf("on record: %+v", ss)
			}
		}
		tick.Stop()
	}
}
