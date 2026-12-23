package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type claimHost struct {
	*dispatchTestHost
	latest *assistantwire.RolePipeline
	claims *claimDelivery
}
type claimDelivery struct {
	DeliveryHost
	targets       []assistantwire.RolePipelineStageSession
	afterConflict TaskFacts
}

func (d *claimDelivery) On(context.Context) bool { return true }
func (d *claimDelivery) TaskFactsFor(context.Context) TaskFacts {
	if len(d.targets) > 0 {
		return d.afterConflict
	}
	return TaskFacts{}
}
func (d *claimDelivery) Save(_ context.Context, p *assistantwire.RolePipeline, _ int64, _ time.Time) (*assistantwire.RolePipeline, error) {
	d.targets = append(d.targets, p.Delivery.Target)
	if len(d.targets) == 1 {
		return nil, ErrConflict
	}
	return nil, errors.New("stopped after recording the second claim")
}
func (h *claimHost) Delivery(string) DeliveryHost { return h.claims }
func (h *claimHost) Lang(context.Context) string  { return "en" }
func (h *claimHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return Clone(h.latest), nil
}
func (h *claimHost) LoadReadOnly(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
	return h.Load(ctx, id)
}
func (h *claimHost) ResolveLaunch(_ context.Context, _ string, d assistantwire.LaunchDraftInput, _ any) (assistantwire.ResolvedLaunchWire, any, error) {
	runtime := "claude"
	if d.Preset == "@qa" {
		runtime = "codex"
	}
	return assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: d.Workdir, Runtime: runtime, LegacyLauncher: runtime, Capability: d.Capability}, nil, nil
}

func TestHandoffConflictReplansOrStops(t *testing.T) {
	for _, change := range []string{"swap", "bound", "round", "document"} {
		t.Run(change, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Current = 2
			p.Stages[2].Runtime = "claude"
			latest := Clone(p)
			latest.Revision++
			h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, agent: "worker", session: "prior"}, latest: latest, claims: &claimDelivery{}}
			switch change {
			case "swap":
				latest.Stages[2].Role = "@qa"
				latest.Stages[2].Runtime = "codex"
				latest.Stages[2].Launcher = "codex"
			case "bound":
				BindStageSession(latest, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "prior", ReadOnly: true}, time.Now())
			case "round":
				latest.ReworkRounds++
			case "document":
				latest.CreatedAt = latest.CreatedAt.Add(time.Second)
			}
			err := HandoffStage(t.Context(), h, "t1", p, p.Current)
			claims := h.claims.targets
			if change == "swap" {
				if len(claims) != 2 || claims[1].Agent != "codex" {
					t.Fatalf("stale claim after swap: %+v, %v", claims, err)
				}
			} else if len(claims) != 1 || change == "bound" && err != nil {
				t.Fatalf("reclaimed superseded handoff: %+v, %v", claims, err)
			}
		})
	}
}

func TestKeyedHandoffReloadRequiresOwnReceiptAndOpenTask(t *testing.T) {
	for _, change := range []string{"supervisor", "foreign-claim", "own-claim", "own-receipt", "already-bound", "swapped", "waiting", "decision", "read-failed", "superseded"} {
		t.Run(change, func(t *testing.T) {
			now := time.Now().UTC()
			p := testPipeline(t, 2)
			p.Current = 2
			pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
			key := p.RecoveryOps[0].EffectKey
			next := Clone(p)
			next.Revision++
			h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, agent: "worker", session: "prior"}, latest: next, claims: &claimDelivery{}}
			switch change {
			case "supervisor":
				next.HandedOffToSupervisor, next.Supervisor = true, "lead"
			case "foreign-claim", "own-claim":
				next.Delivery = &assistantwire.RoleStageDelivery{Key: proto.StartIdempotencyKey(key), Target: assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "box", At: now}}
				if change == "foreign-claim" {
					next.Delivery.Key = proto.NewStartIdempotencyKey(now)
				}
			case "own-receipt":
				next.RecoveryOps[0].DeliveredAt, next.RecoveryOps[0].DeliveredSession = now, "started"
			case "already-bound":
				BindStageSession(next, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "prior", ReadOnly: true}, now)
			case "swapped":
				next.Stages[2].Role = "@qa"
				next.Stages[2].Runtime = "codex"
			case "waiting":
				h.claims.afterConflict.Waiting = true
			case "decision":
				h.claims.afterConflict.DecisionOpen = true
			case "read-failed":
				h.claims.afterConflict.ReadFailed = true
			case "superseded":
				h.claims.afterConflict.Superseded = true
			}
			err := HandoffStageWithKey(t.Context(), h, "t1", p, p.Current, key)
			if len(h.claims.targets) != 1 || (err == nil) != (change == "own-receipt") || err != nil && !errors.Is(err, ErrConflict) {
				t.Fatalf("attempts=%d err=%v", len(h.claims.targets), err)
			}
			if change == "own-claim" && err.Error() != recoveryInProgressErr("en").Error() {
				t.Fatalf("pending claim outcome: %v", err)
			}
		})
	}
}

func TestRecoveryCannotSettleAfterLosingHandoff(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		ctx, now := t.Context(), time.Now().UTC()
		p := testPipeline(t, 2)
		p.Current = 2
		store := newTestCASStore(p)
		var other proto.StartIdempotencyKey
		host := &routeHostAdapter{
			LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
			SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
				return store.save(doc, rev, at)
			},
			LangFn:      func(context.Context) string { return "en" },
			TaskFactsFn: func(context.Context, string) TaskFacts { return TaskFacts{} },
			RedispatchKeyedFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
				winner := Clone(doc)
				if takeover {
					winner.HandedOffToSupervisor, winner.Supervisor = true, "lead"
				} else {
					other = proto.NewStartIdempotencyKey(at)
					winner.Delivery = &assistantwire.RoleStageDelivery{Key: other, Target: assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", At: at}}
				}
				saved, err := store.save(winner, doc.Revision, at)
				if err != nil {
					return err
				}
				h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, agent: "worker", session: "prior"}, latest: saved, claims: &claimDelivery{}}
				return HandoffStageWithKey(ctx, h, id, doc, doc.Current, key)
			},
		}
		in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "loser"}
		for i := range 2 {
			if _, replay, err := Recover(ctx, host, "t1", in, now.Add(time.Duration(i)*time.Minute)); !errors.Is(err, ErrConflict) || replay {
				t.Fatalf("takeover=%v losing retry replay=%t err=%v", takeover, replay, err)
			}
		}
		got, _ := store.load()
		if got.HandedOffToSupervisor != takeover || !takeover && (got.Delivery == nil || got.Delivery.Key != other) ||
			!got.RecoveryOps[0].Stale || !got.RecoveryOps[0].CompletedAt.IsZero() || got.RecoveryOps[0].DeliveryTarget != nil {
			t.Fatalf("lost winner or settled loser: %+v", got)
		}
	}
}

func TestClaimedStageReportsRejection(t *testing.T) {
	h := &deliveryFixture{testCASStore: newTestCASStore(testPipeline(t, 2)), call: func(string, any, any) error { return nil }}
	p, _ := h.load()
	err := SendStage(t.Context(), h, p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "worker"}, "next", func(error) bool { return false })
	got, _ := h.load()
	if err == nil || got.State != assistantwire.RolePipelineNeedsUser || got.Delivery != nil {
		t.Fatalf("rejection returned %v, state=%s delivery=%v", err, got.State, got.Delivery)
	}
}

func TestVerificationAllowsOnlyItsCommittedProducerDelivery(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.Current, p.State = 2, assistantwire.RolePipelinePendingReview
	reopenTaskRework(p, 1, "Feedback", nil, "owner-round", now)
	if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 1, MachineID: "box", SessionID: "producer"}, "", now); err != nil {
		t.Fatal(err)
	}
	facts := TaskFacts{DecisionOpen: true, VerificationKey: "owner-round"}
	if !factsBlockAuto(facts) || deliveryBlocked(p, facts) {
		t.Fatal("only the committed feedback dispatch should clear its own prompt")
	}
	for _, gate := range []string{"read", "wait", "hold", "decision", "other-round", "later-delivery", "hot-swap", "retry"} {
		q, f := Clone(p), facts
		switch gate {
		case "read":
			f.ReadFailed = true
		case "wait":
			f.Waiting = true
		case "hold":
			f.OwnerHeld = true
		case "decision":
			f.VerificationKey = ""
		case "other-round":
			f.VerificationKey = "new-check"
		case "later-delivery":
			q.Delivery.Target.At = now.Add(time.Second)
		case "hot-swap":
			q.Delivery.HotSwapKey = "swap"
		case "retry":
			q.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{Action: assistantwire.RolePipelineRecoveryActionRetryStage, DocCreatedAt: q.CreatedAt, EffectKey: string(q.Delivery.Key)}}
		}
		if !deliveryBlocked(q, f) {
			t.Errorf("feedback bypassed %s", gate)
		}
	}
}

func TestPersonalReworkSkipsTerminalClaim(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current = 2
	p.Stages[1].Worktree = false
	p.Stages[1].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
	h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, session: "local", agent: "claude"}, latest: p}
	commit, err := PlanReviewOperation(t.Context(), h, "t1", "rework", "fix", nil, "", time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !commit.Plan.Sync.Dispatch || commit.Dispatch != nil || commit.Plan.Next.Delivery != nil || !PersonalStage(commit.Plan.Next) {
		t.Fatalf("personal stage got a terminal claim: %+v", commit)
	}
}

func TestPersonalReworkRetiresReviewerTurn(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current = 2
	p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "old"}
	plan := PlanTaskReview(p, "rework", "fix", nil, "", time.Now())
	if plan.Next == nil || plan.Next.PersonalTurn != nil || plan.Next.Current != 1 {
		t.Fatalf("stale turn after review: %+v", plan.Next)
	}
}

type turnConflictHost struct {
	*reportRoundHost
	sends        int
	beforeReturn func()
}

func (h *turnConflictHost) ConnectorTool(string) bool { return true }
func (h *turnConflictHost) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.TextResult(`{"accounts":[{"account_id":"a","status":"active","assistant_control":"confirm","can_start":true}]}`, false), true
}
func (h *turnConflictHost) Title() string { return "work" }
func (h *turnConflictHost) Message(context.Context, *assistantwire.RolePipeline) string {
	return "review"
}
func (h *turnConflictHost) Send(context.Context, string, json.RawMessage, string) (proto.ToolResult, bool) {
	h.sends++
	if h.beforeReturn != nil {
		h.beforeReturn()
	}
	return proto.TextResult(`{"session_key":"sent"}`, false), true
}

func TestPersonalSendMergesOnlyLiveTurn(t *testing.T) {
	for _, when := range []string{"before", "during", "retired"} {
		t.Run(when, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
			p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "current", StartedAt: time.Now()}
			h := &turnConflictHost{reportRoundHost: &reportRoundHost{testCASStore: newTestCASStore(p)}}
			edit := func() {
				updated := Clone(p)
				updated.Stages[1].Model = "changed"
				if when == "retired" {
					updated.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "new"}
				}
				if _, err := h.save(updated, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before" {
				edit()
			} else {
				h.beforeReturn = edit
			}
			sendTurn(t.Context(), h, p, "phone")
			got, _ := h.load()
			want := assistantwire.PersonalSessionKey("sent")
			if when == "retired" {
				want = ""
			}
			if h.sends != 1 || got.PersonalTurn.SessionKey != want || got.Stages[1].Model != "changed" {
				t.Fatalf("sends=%d turn=%+v model=%s", h.sends, got.PersonalTurn, got.Stages[1].Model)
			}
		})
	}
}
