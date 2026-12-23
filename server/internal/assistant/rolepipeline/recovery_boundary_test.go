package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecoverExecutesSideEffectOnceForConcurrentSameKey(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.rev, h.doc.Revision = 1, 1
	var calls atomic.Int32
	release := make(chan struct{})
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error {
		calls.Add(1)
		<-release
		return nil
	})
	const n = 10
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, _, errs[i] = Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
				Action: assistantwire.RolePipelineRecoveryActionRetryStage, ExpectedRevision: 1, IdempotencyKey: "same-key",
			}, now)
		})
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d err = %v", i, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("side effect executed %d times, want exactly 1", got)
	}
	redispatch, _, _, _, _ := h.counts()
	if redispatch != 1 {
		t.Fatalf("redispatch calls = %d, want 1", redispatch)
	}
	final, _ := h.load()
	if len(final.RecoveryOps) != 1 || final.RecoveryOps[0].Pending || final.RecoveryOps[0].CompletedAt.IsZero() || final.RecoveryOps[0].EffectKey == "" {
		t.Fatalf("final recovery op = %+v", final.RecoveryOps)
	}
	h.mu.Lock()
	keys := append([]string(nil), h.redispatchKeys...)
	h.mu.Unlock()
	if len(keys) != 1 || keys[0] != final.RecoveryOps[0].EffectKey {
		t.Fatalf("redispatch keys = %v, want stable %q", keys, final.RecoveryOps[0].EffectKey)
	}
}

func TestPendingRecoveryTargetBindingRejectsAdvancedStageAndRetriesWithStableKey(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	fail := errors.New("dispatch offline")
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return fail })
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "pending-1"}
	if _, _, err := Recover(ctx, h, "t1", in, now); !errors.Is(err, fail) {
		t.Fatalf("first attempt err = %v", err)
	}
	mid, _ := h.load()
	op := mid.RecoveryOps[findRecoveryOp(mid, "pending-1")]
	if !op.Pending || op.StageIndex != 0 || op.DocCreatedAt.IsZero() || op.EffectKey == "" {
		t.Fatalf("pending op target = %+v", op)
	}
	// The document advances to another stage/round while the old operation is still pending.
	adv := Clone(mid)
	adv.Current, adv.ReworkRounds = 1, 1
	if _, err := h.save(adv, mid.Revision, now); err != nil {
		t.Fatal(err)
	}
	redispatchBefore, _, _, _, _ := h.counts()
	h.setSideEffect(nil)
	if err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale pending reconcile err = %v", err)
	}
	if redispatchAfter, _, _, _, _ := h.counts(); redispatchAfter != redispatchBefore {
		t.Fatalf("old pending operation ran against the new stage: redispatches %d -> %d", redispatchBefore, redispatchAfter)
	}
	got, _ := h.load()
	stale := got.RecoveryOps[findRecoveryOp(got, "pending-1")]
	if stale.Pending || !stale.Stale || got.Current != 1 || got.State != assistantwire.RolePipelineRunning {
		t.Fatalf("stale op = %+v doc current=%d state=%s", stale, got.Current, got.State)
	}
	// Replaying the same key reports the stale outcome instead of a false success and never acts again.
	h.setSideEffect(nil)
	if _, _, err := Recover(ctx, h, "t1", in, now.Add(2*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale replay err = %v", err)
	}
	if redispatchAfter, _, _, _, _ := h.counts(); redispatchAfter != redispatchBefore {
		t.Fatalf("stale replay acted: %d -> %d", redispatchBefore, redispatchAfter)
	}

	// A pending operation recorded before a crash but never claimed is resumed by the production sweep with the
	// exact same effect key.
	base2 := stoppedStagePipeline(t, now)
	base2.State = assistantwire.RolePipelineNeedsUser
	next := Clone(base2)
	res, err := ApplyRecovery(next, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "restart-key"}, TaskFacts{Lang: "en"}, now)
	if err != nil {
		t.Fatal(err)
	}
	op2 := newRecoveryOp(next, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "restart-key"}, res, nil, now)
	op2.Key = "restart-key"
	recordPendingRecovery(next, op2)
	h2 := &recoveryFixture{testCASStore: newTestCASStore(base2), lang: "en", facts: TaskFacts{Lang: "en"}}
	if _, err := h2.save(next, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileRecovery(ctx, h2, "t1", now); err != nil {
		t.Fatalf("reconcile pending restart: %v", err)
	}
	if redispatch, _, _, _, _ := h2.counts(); redispatch != 1 {
		t.Fatalf("restart sweep redispatches = %d, want 1", redispatch)
	}
	h2.mu.Lock()
	restartKeys := append([]string(nil), h2.redispatchKeys...)
	h2.mu.Unlock()
	if len(restartKeys) != 1 || restartKeys[0] != op2.EffectKey {
		t.Fatalf("restart sweep keys = %v, want %q", restartKeys, op2.EffectKey)
	}
	done2, _ := h2.load()
	if opDone := done2.RecoveryOps[findRecoveryOp(done2, "restart-key")]; opDone.Pending || opDone.CompletedAt.IsZero() {
		t.Fatalf("restart op not finalized: %+v", opDone)
	}
}

func TestReceiptNudgeConcurrentCASAndSendTimeGuards(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now().UTC()
	p := stoppedStagePipeline(t, t0)
	h := &selfHealHost{testCASStore: newTestCASStore(p), sessions: idleSession(), known: true}
	const n = 8
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := SelfHealReceiptMissing(ctx, h, p, t0); err != nil {
				t.Errorf("self-heal: %v", err)
			}
		})
	}
	wg.Wait()
	if h.sendCount() != 1 {
		t.Fatalf("concurrent self-heal sent %d reminders, want 1", h.sendCount())
	}
	got, _ := h.load()
	if got.ReceiptNudge == nil || got.ReceiptNudge.Count != 1 || got.ReceiptNudge.SentAt.IsZero() {
		t.Fatalf("nudge state = %+v", got.ReceiptNudge)
	}
	// Re-sending the same planned document is refused once the send is recorded.
	if err := SendReceiptNudge(ctx, h, got, "en", t0.Add(time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate send err = %v", err)
	}
	if h.sendCount() != 1 {
		t.Fatalf("duplicate send reached the node: %d", h.sendCount())
	}
	// A real open decision blocks automatic reminder even before the CAS.
	p2 := stoppedStagePipeline(t, t0)
	h2 := &selfHealHost{testCASStore: newTestCASStore(p2), sessions: idleSession(), known: true,
		facts: TaskFacts{DecisionOpen: true}}
	if err := SelfHealReceiptMissing(ctx, h2, p2, t0); err != nil {
		t.Fatal(err)
	}
	if h2.sendCount() != 0 {
		t.Fatalf("nudge sent while decision open: %d", h2.sendCount())
	}
	if cur, _ := h2.load(); cur.ReceiptNudge != nil {
		t.Fatalf("decision-open nudge mutated state: %+v", cur.ReceiptNudge)
	}
	// A session that starts working between planning and sending is observed again before the send.
	p3 := stoppedStagePipeline(t, t0)
	p3.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 1, Max: ReceiptNudgeMax,
		Attempts: 1, LastKey: "nudge-key", LastAt: t0, NextAt: t0.Add(ReceiptNudgeDelay)}
	h3 := &selfHealHost{testCASStore: newTestCASStore(p3), sessions: []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}, known: true}
	if err := SendReceiptNudge(ctx, h3, p3, "en", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("working-session send err = %v", err)
	}
	if h3.sendCount() != 0 {
		t.Fatalf("nudge sent to working session: %d", h3.sendCount())
	}
}

type factResumeHost struct {
	*resumeFixture
	mu         sync.Mutex
	facts      TaskFacts
	afterSave  func()
	saveBefore func()
}

func (h *factResumeHost) TaskFactsFor(context.Context) TaskFacts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}
func (h *factResumeHost) setFacts(f TaskFacts) {
	h.mu.Lock()
	h.facts = f
	h.mu.Unlock()
}
func (h *factResumeHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	h.mu.Lock()
	before := h.saveBefore
	h.saveBefore = nil
	h.mu.Unlock()
	if before != nil {
		before()
	}
	saved, err := h.resumeFixture.Save(ctx, p, expected, now)
	if err == nil {
		h.mu.Lock()
		after := h.afterSave
		h.afterSave = nil
		h.mu.Unlock()
		if after != nil {
			after()
		}
	}
	return saved, err
}

func TestResumePreservesReceiptBudgetStrictSessionsAndFreshFacts(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	blocked := func() *assistantwire.RolePipeline {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Attempts: 1, LastKey: "k",
			LastAt: now, SentAt: now, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
		return p
	}
	working := []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}
	h := &resumeFixture{testCASStore: newTestCASStore(blocked())}
	if !ResumeStageRequest(ctx, h, "t1", TaskFacts{Lang: "en"}, working, ResumeOnWorking(), now) {
		t.Fatal("bound working session did not resume")
	}
	got, _ := h.load()
	if got.State != assistantwire.RolePipelineRunning || got.ReceiptNudge == nil || got.ReceiptNudge.Count != 2 ||
		got.ReceiptNudge.Escalated || got.ReceiptNudge.Max != 2 {
		t.Fatalf("resume cleared the spent reminder budget: state=%s nudge=%+v", got.State, got.ReceiptNudge)
	}
	// A later stop after the quiet period escalates the same spent budget instead of reopening a fresh one.
	heal := &selfHealHost{testCASStore: newTestCASStore(got), sessions: idleSession(), known: true}
	late := got.ReceiptNudge.NextAt.Add(time.Second)
	if err := SelfHealReceiptMissing(ctx, heal, got, late); err != nil {
		t.Fatal(err)
	}
	escalated, _ := heal.load()
	if escalated.State != assistantwire.RolePipelineNeedsUser || escalated.ReceiptNudge == nil || !escalated.ReceiptNudge.Escalated ||
		escalated.ReceiptNudge.Count != 2 || heal.sendCount() != 0 {
		t.Fatalf("spent budget reopened after resume: state=%s nudge=%+v sends=%d", escalated.State, escalated.ReceiptNudge, heal.sendCount())
	}
	// A session waiting for the user or for an interaction is not actively working and must not clear the block.
	for _, s := range []proto.Session{
		{MachineID: "box", SessionID: "s1", State: proto.StateNeedsYou},
		{MachineID: "box", SessionID: "s1", State: proto.StateWorking, PendingInteractions: 1},
	} {
		h2 := &resumeFixture{testCASStore: newTestCASStore(blocked())}
		if ResumeStageRequest(ctx, h2, "t1", TaskFacts{Lang: "en"}, []proto.Session{s}, ResumeOnWorking(), now) {
			t.Fatalf("waiting session %+v resumed the stage", s)
		}
	}
	// Facts are re-read inside the compare-and-set: a host reporting a new open decision refuses even if the caller
	// passed stale empty facts.
	h3 := &factResumeHost{resumeFixture: &resumeFixture{testCASStore: newTestCASStore(blocked())}, facts: TaskFacts{DecisionOpen: true}}
	if ResumeStageRequest(ctx, h3, "t1", TaskFacts{Lang: "en"}, working, ResumeOnWorking(), now) {
		t.Fatal("stale caller facts bypassed a live open decision")
	}
	if cur, _ := h3.load(); cur.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("live decision state cleared: %+v", cur)
	}
	// A decision landing immediately after the write rolls the resumed state back to needs_user.
	h4 := &factResumeHost{resumeFixture: &resumeFixture{testCASStore: newTestCASStore(blocked())}}
	h4.afterSave = func() { h4.setFacts(TaskFacts{DecisionOpen: true}) }
	if ResumeStageRequest(ctx, h4, "t1", TaskFacts{Lang: "en"}, working, ResumeOnWorking(), now) {
		t.Fatal("decision landing after save was ignored")
	}
	if cur, _ := h4.load(); cur.State != assistantwire.RolePipelineNeedsUser || cur.ReceiptNudge == nil || !cur.ReceiptNudge.Escalated {
		t.Fatalf("post-save decision did not restore needs_user: %+v nudge=%+v", cur, cur.ReceiptNudge)
	}
}

func TestRecoveryGuardsWaitingAndOwnerHold(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	for _, facts := range []TaskFacts{{Lang: "en", Waiting: true}, {Lang: "en", OwnerHeld: true}, {Lang: "en", DecisionOpen: true}} {
		for _, action := range []assistantwire.RolePipelineRecoveryAction{
			assistantwire.RolePipelineRecoveryActionRetryStage,
			assistantwire.RolePipelineRecoveryActionUnblock,
			assistantwire.RolePipelineRecoveryActionNudgeReceipt,
		} {
			if _, err := ApplyRecovery(Clone(p), assistantwire.RolePipelineRecoverRequest{Action: action}, facts, now); !errors.Is(err, ErrNotAllowed) {
				t.Fatalf("%s with %+v err = %v", action, facts, err)
			}
		}
	}
	// Archive stays available while the task is externally waiting or held.
	if res, err := ApplyRecovery(Clone(p), assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive}, TaskFacts{Lang: "en", OwnerHeld: true}, now); err != nil || !res.Changed {
		t.Fatalf("archive under owner hold = %+v %v", res, err)
	}
}

func TestParallelRecoveryIsolatesGenerationAndReleasesOldSeats(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.Current, p.State = 1, assistantwire.RolePipelineNeedsUser
	oldGen := p.Stages[1].VerifyGeneration
	for i := range p.Stages[1].VerifySeats {
		seat := &p.Stages[1].VerifySeats[i]
		seat.State = assistantwire.RolePipelineSeatStateFailed
		seat.MachineID, seat.SessionID = "box", assistantwire.RolePipelineSessionID("old-"+strings.TrimPrefix(string(seat.Role), "@"))
		seat.StartedAt = now
	}
	oldDoc := Clone(p)
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return errors.New("offline") })
	if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "par-retry"}, now); err == nil {
		t.Fatal("offline redispatch reported success")
	}
	mid, _ := h.load()
	if mid.Stages[1].VerifyGeneration != oldGen+1 {
		t.Fatalf("generation = %d, want %d", mid.Stages[1].VerifyGeneration, oldGen+1)
	}
	for _, seat := range mid.Stages[1].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
			t.Fatalf("seat not reset: %+v", seat)
		}
	}
	h.mu.Lock()
	released := append([]assistantwire.RolePipelineVerifySeat(nil), h.released...)
	h.mu.Unlock()
	if len(released) != 2 || released[0].SessionID != "old-qa" || released[1].SessionID != "old-sec" {
		t.Fatalf("old seats released = %+v", released)
	}
	op := mid.RecoveryOps[findRecoveryOp(mid, "par-retry")]
	if len(op.RetiredSeats) != 2 || op.StageGeneration != oldGen+1 {
		t.Fatalf("pending op did not persist isolation: %+v", op)
	}
	// An in-flight start from the previous generation can never claim a new seat.
	if sameParallelSeat(oldDoc, mid, assistantwire.CollaborationRoleSlug("@qa")) {
		t.Fatal("old generation seat matched the new dispatch")
	}
	// The pending retry resumes with the same effect key once the node is available again.
	h.setSideEffect(nil)
	if err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	keys := append([]string(nil), h.redispatchKeys...)
	h.mu.Unlock()
	if len(keys) != 2 || keys[0] != keys[1] || keys[0] != op.EffectKey {
		t.Fatalf("retry keys = %v, want stable %q", keys, op.EffectKey)
	}
	done, _ := h.load()
	if doneOp := done.RecoveryOps[findRecoveryOp(done, "par-retry")]; doneOp.Pending || done.Stages[1].VerifyGeneration != oldGen+1 {
		t.Fatalf("completed parallel retry = %+v gen=%d", doneOp, done.Stages[1].VerifyGeneration)
	}
}

func TestRouteHostTaskFactsUsesBoundSessionAndStrictWorkingState(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	h := &routeHostAdapter{
		LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return p, nil },
		TaskFactsFn: func(context.Context, string) TaskFacts {
			return TaskFacts{Lang: "en"}
		},
		SessionsFn: func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool) {
			return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}, true
		},
	}
	if f := h.TaskFacts(context.Background(), "t1"); !f.SessionActive {
		t.Fatal("bound working session not reflected in recovery task facts")
	}
	h.SessionsFn = func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool) {
		return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateNeedsYou}}, true
	}
	if f := h.TaskFacts(context.Background(), "t1"); f.SessionActive {
		t.Fatal("session waiting for the user counted as active working")
	}
}

func TestHandoffNotificationFailureStaysPendingAndRetriesSafely(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en", SupervisorSession: "sup1"}, supervisor: "sup1"}
	fail := errors.New("supervision mode off")
	h.mu.Lock()
	h.notifyErr = fail
	h.mu.Unlock()
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "hand-1", Note: "take over"}
	if _, _, err := Recover(ctx, h, "t1", in, now); !errors.Is(err, fail) {
		t.Fatalf("notify failure err = %v", err)
	}
	mid, _ := h.load()
	op := mid.RecoveryOps[findRecoveryOp(mid, "hand-1")]
	if !op.Pending || !mid.HandoffNotifiedAt.IsZero() {
		t.Fatalf("failed handoff marked notified: doc=%+v op=%+v", mid.HandedOffToSupervisor, op)
	}
	other := in
	other.IdempotencyKey = "hand-2"
	if _, _, err := Recover(ctx, h, "t1", other, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("different key replaced the pending handoff: %v", err)
	}
	if key1, _ := SupervisorHandoffSignal("t1", op.EffectKey, op.Note, mid, "", "en"); !strings.Contains(key1, op.EffectKey) || strings.Contains(key1, "rev") {
		t.Fatalf("handoff signal key = %q", key1)
	}
	h.mu.Lock()
	h.notifyErr = nil
	h.mu.Unlock()
	done, replayed, err := Recover(ctx, h, "t1", in, now.Add(time.Second))
	if err != nil || done == nil || done.HandoffNotifiedAt.IsZero() || len(done.RecoveryOps) != 1 || done.RecoveryOps[0].Pending {
		t.Fatalf("handoff retry = saved=%+v replayed=%v err=%v", done, replayed, err)
	}
	if _, _, notify, _, _ := h.counts(); notify != 2 {
		t.Fatalf("notify calls = %d, want 2", notify)
	}
	h.notifyErr = fail
	if _, _, err = Recover(ctx, h, "t1", other, now.Add(2*time.Second)); !errors.Is(err, fail) {
		t.Fatalf("new handoff borrowed the old receipt: %v", err)
	}
	got, replayed, err := Recover(ctx, h, "t1", in, now.Add(3*time.Second))
	if err != nil || !replayed || !got.HandoffNotifiedAt.IsZero() || len(got.RecoveryOps) != 2 ||
		got.RecoveryOps[0].DeliveredAt.IsZero() || !got.RecoveryOps[1].Pending || !got.RecoveryOps[1].DeliveredAt.IsZero() {
		t.Fatalf("old replay settled the newer handoff: %+v, %v, %v", got, replayed, err)
	}
}

func TestSummarySanitizesReworkAndLocalizesFallback(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineStateRework
	p.Reworks = []assistantwire.RolePipelineRework{{FromStage: 1, ToStage: 1, Round: 1,
		Findings: []string{"claude -p --dangerously-skip-permissions failed"}}}
	sum := SummaryOf(p)
	if sum.LastFinding == "" || sum.LastFinding != sum.HumanReason || strings.Contains(sum.LastFinding, "claude") {
		t.Fatalf("raw rework command reached last_finding: %q", sum.LastFinding)
	}
	if !strings.Contains(sum.TechnicalDetail, "claude -p") {
		t.Fatalf("technical detail lost rework finding: %q", sum.TechnicalDetail)
	}
	blocked := testPipeline(t, 2)
	blocked.State = assistantwire.RolePipelineNeedsUser
	zh := SummaryWithFacts(blocked, nil, now, TaskFacts{Lang: "zh-Hans"})
	if zh.LastFinding != zh.HumanReason || !strings.Contains(zh.LastFinding, "流水线") {
		t.Fatalf("last_finding fallback not localized: finding=%q reason=%q", zh.LastFinding, zh.HumanReason)
	}
	for _, raw := range []string{"git status", "go test", "main.go:12", "claude -p failed", "codex exec exited 1", "node /opt/app.js failed", "Free-form rework feedback"} {
		p.Reworks[0].Findings = []string{raw}
		blocked.Attempts = []assistantwire.RolePipelineAttempt{{Kind: assistantwire.RoleReceiptBlocked, Summary: raw}}
		for _, doc := range []*assistantwire.RolePipeline{p, blocked} {
			for _, lang := range []string{"en", "zh-Hans", "ja"} {
				got := SummaryWithFacts(doc, nil, now, TaskFacts{Lang: lang})
				if got.LastFinding == "" || got.LastFinding != got.HumanReason || strings.Contains(got.LastFinding, raw) || !strings.Contains(got.TechnicalDetail, raw) {
					t.Fatalf("unsafe %s projection of %q: %+v", lang, raw, got)
				}
			}
		}
	}
}

func TestAttentionOpenDecisionBeatsSupervisorHandoff(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.HandedOffToSupervisor, p.Supervisor, p.HandoffNotifiedAt = true, "sup1", now
	facts := TaskFacts{Lang: "en", SupervisorSession: "sup1"}
	handed := SummaryWithFacts(p, nil, now, facts)
	if handed.EffectiveState != assistantwire.RolePipelineEffectiveStateRunning ||
		handed.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing ||
		handed.Handler == nil || handed.Handler.Kind != assistantwire.RolePipelineHandlerKindSupervisor {
		t.Fatalf("handoff summary = %+v handler=%+v", handed, handed.Handler)
	}
	facts.DecisionOpen = true
	decision := SummaryWithFacts(p, nil, now, facts)
	if decision.EffectiveState != assistantwire.RolePipelineEffectiveStateNeedsUser ||
		decision.AttentionState != assistantwire.RolePipelineAttentionStateOwnerActionRequired ||
		!isTrue(decision.OwnerActionRequired) || decision.HumanReason == handed.HumanReason {
		t.Fatalf("open decision under handoff = %+v handler=%+v", decision, decision.Handler)
	}
	for _, action := range decision.SuggestedActions {
		if err := recoveryActionAllowed(p, action, facts, "en"); err != nil {
			t.Fatalf("suggested action %s refused: %v", action, err)
		}
	}
}

func TestHotSwapRetrySurvivesFutureStageHistoryTrimming(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := stoppedStagePipeline(t, now.Add(-time.Minute))
	p.StageSessions[0].Agent, p.StageSessions[0].ReadOnly = "claude", true
	store := newTestCASStore(p)
	if _, err := store.save(p, 0, now); err != nil {
		t.Fatal(err)
	}
	var messages []string
	delivery := &deliveryFixture{testCASStore: store, call: func(method string, params, out any) error {
		if method != assistantwire.DeviceSessionSend {
			t.Fatalf("unexpected dispatch method %s", method)
		}
		body := params.(map[string]any)
		if body["session_id"] != "s1" || body["client_msg_id"] == "" {
			t.Fatalf("missing delivery identity: %+v", body)
		}
		messages = append(messages, body["text"].(string))
		return json.Unmarshal([]byte(`{"ok":true}`), out)
	}}
	manager := &dispatchTestHost{
		active: true, agent: "claude", session: "s1",
		resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "claude", Capability: "readonly", Workdir: "/non-git"},
		ManagerHost: &managerHostAdapter{
			OnFn:       func(context.Context) bool { return true },
			LangFn:     func(context.Context) string { return "en" },
			TitleFn:    func(string) string { return "Investigation" },
			NotesFn:    func(string) string { return "" },
			DeliveryFn: func(string) DeliveryHost { return delivery },
			UnknownFn:  func(error) bool { return false },
		},
	}
	unavailable := errors.New("worker unavailable")
	attempts := 0
	host := &routeHostAdapter{
		LoadFn:               func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn:               delivery.Save,
		LangFn:               func(context.Context) string { return "en" },
		TaskFactsFn:          func(context.Context, string) TaskFacts { return TaskFacts{} },
		CollaborationRolesFn: func(context.Context) []assistantwire.CollaborationRole { return rulesTestRoles() },
		DispatchFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline) error {
			attempts++
			if attempts == 1 {
				return unavailable
			}
			return DispatchStage(ctx, manager, id, doc)
		},
	}
	current := assistantwire.RolePipelineHotSwapRequest{StageIndex: 0, Role: "@review", Reason: "Check the original evidence", IdempotencyKey: "current", ExpectedRevision: 1}
	if _, err := HotSwap(ctx, host, "t1", current, now); !errors.Is(err, unavailable) {
		t.Fatalf("first handoff: %v", err)
	}
	stored, _ := store.load()
	if len(stored.HotSwaps) != 1 || stored.HotSwaps[0].HandoffSent || stored.Delivery != nil {
		t.Fatalf("lost failed dispatch: %+v", stored)
	}
	otherKey := current
	otherKey.IdempotencyKey, otherKey.ExpectedRevision = "another-current-key", 0
	if _, err := HotSwap(ctx, host, "t1", otherKey, now); !errors.Is(err, ErrConflict) || attempts != 1 || len(messages) != 0 {
		t.Fatalf("another key took over the outstanding dispatch: %v, attempts=%d, messages=%q", err, attempts, messages)
	}
	original := stored.HotSwaps[0]
	for i := range 24 {
		role := assistantwire.CollaborationRoleSlug("@codeinsight")
		if i%2 != 0 {
			role = "@review"
		}
		future := assistantwire.RolePipelineHotSwapRequest{StageIndex: 2, Role: role, Reason: "Future assignment", IdempotencyKey: "future-" + strconv.Itoa(i)}
		if _, err := HotSwap(ctx, host, "t1", future, now.Add(time.Duration(i+1)*time.Microsecond)); err != nil {
			t.Fatalf("future swap %d: %v", i, err)
		}
	}
	before, _ := store.load()
	if len(before.HotSwaps) != 21 || before.HotSwaps[0] != original || attempts != 1 || len(messages) != 0 {
		t.Fatalf("outstanding current handoff was displaced: %+v", before.HotSwaps)
	}
	original.HandoffSent = true
	for range 2 {
		got, err := HotSwap(ctx, host, "t1", current, now.Add(time.Second))
		if err != nil || got.Delivery != nil || len(got.HotSwaps) != 21 || got.HotSwaps[0] != original || got.HotSwaps[20].HandoffSent {
			t.Fatalf("replayed handoff: %+v, %v", got, err)
		}
		if attempts != 2 || len(messages) != 1 || !strings.Contains(messages[0], current.Reason) || strings.Contains(messages[0], "Future assignment") {
			t.Fatalf("attempts=%d handoff messages=%q", attempts, messages)
		}
	}
	next := assistantwire.RolePipelineHotSwapRequest{Role: "@codeinsight", Reason: "Resume the investigation", IdempotencyKey: "replacement"}
	got, err := HotSwap(ctx, host, "t1", next, now.Add(2*time.Second))
	if err != nil || got.Stages[0].Role != next.Role || len(messages) != 2 || !strings.Contains(messages[1], next.Reason) {
		t.Fatalf("replacement dispatch did not settle: %+v, %v, messages=%q", got, err, messages)
	}
	for _, entry := range got.HotSwaps {
		if entry.RequestKey == current.IdempotencyKey {
			t.Fatal("the delivered switch was not compacted")
		}
	}
	rev := got.Revision
	restarted := *host
	got, err = HotSwap(ctx, &restarted, "t1", current, now.Add(3*time.Second))
	if err != nil || got.Revision != rev || got.Stages[0].Role != next.Role || attempts != 3 || len(messages) != 2 {
		t.Fatalf("old key changed assignment or delivered again: %+v, %v, messages=%q", got, err, messages)
	}
	current.Reason = "Different request with the original key"
	if _, err := HotSwap(ctx, &restarted, "t1", current, now.Add(4*time.Second)); !errors.Is(err, ErrNotAllowed) || len(messages) != 2 {
		t.Fatalf("compacted key accepted a different request: %v, messages=%q", err, messages)
	}
}

func TestHotSwapRequestIdentityIsExact(t *testing.T) {
	swap := assistantwire.RolePipelineHotSwap{StageIndex: 1, ToRole: "@dev", Runtime: "claude", Model: "m1", Launcher: "l1"}
	req := assistantwire.RolePipelineHotSwapRequest{StageIndex: 1, Role: "@dev", Runtime: "claude", Model: "m1", Launcher: "l1"}
	if !hotSwapMatches(swap, 1, req) {
		t.Fatal("identical hot swap request did not match")
	}
	for name, mutate := range map[string]func(*assistantwire.RolePipelineHotSwapRequest){
		"model":   func(r *assistantwire.RolePipelineHotSwapRequest) { r.Model = "m2" },
		"runtime": func(r *assistantwire.RolePipelineHotSwapRequest) { r.Runtime = "codex" },
		"stage":   func(r *assistantwire.RolePipelineHotSwapRequest) { r.StageIndex = 2 },
		"role":    func(r *assistantwire.RolePipelineHotSwapRequest) { r.Role = "@review" },
	} {
		changed := req
		mutate(&changed)
		target := 1
		if changed.StageIndex > 0 {
			target = changed.StageIndex
		}
		if hotSwapMatches(swap, target, changed) {
			t.Fatalf("different %s treated as replay", name)
		}
	}
	if hotSwapMatches(swap, 2, req) {
		t.Fatal("different target stage treated as replay")
	}
}

// TestReworkBoundaryFailureSequenceChain combines the failure sequence across the round-2 boundaries: a stuck
// reminder escalates, a working event resumes without reopening the reminder budget, a decision landing after the
// write restores needs_user, a failed recovery side effect is claimed exactly once under a stable key and never
// executes against an advanced stage, and a failed supervisor notification stays pending instead of being recorded.
func TestReworkBoundaryFailureSequenceChain(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	// 1. Escalate a missing receipt, then resume on a working session without reopening the budget.
	p := stoppedStagePipeline(t, now)
	h := &selfHealHost{testCASStore: newTestCASStore(p), sessions: idleSession(), known: true}
	for i := 0; i < 2; i++ {
		cur, _ := h.load()
		at := now
		if cur.ReceiptNudge != nil {
			at = cur.ReceiptNudge.NextAt.Add(time.Second)
		}
		if err := SelfHealReceiptMissing(ctx, h, cur, at); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := h.load()
	at := cur.ReceiptNudge.NextAt.Add(time.Second)
	if err := SelfHealReceiptMissing(ctx, h, cur, at); err != nil {
		t.Fatal(err)
	}
	escalated, _ := h.load()
	if escalated.State != assistantwire.RolePipelineNeedsUser || escalated.ReceiptNudge == nil || !escalated.ReceiptNudge.Escalated {
		t.Fatalf("missing receipt did not escalate: %+v nudge=%+v", escalated, escalated.ReceiptNudge)
	}
	rh := &resumeFixture{testCASStore: newTestCASStore(escalated)}
	if !ResumeStageRequest(ctx, rh, "t1", TaskFacts{Lang: "en"}, []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}, ResumeOnWorking(), at.Add(time.Second)) {
		t.Fatal("working event did not resume escalated receipt")
	}
	resumed, _ := rh.load()
	if resumed.ReceiptNudge == nil || resumed.ReceiptNudge.Count != 2 || resumed.ReceiptNudge.Escalated {
		t.Fatalf("working resume reopened budget: %+v", resumed.ReceiptNudge)
	}
	// 2. A failed recovery side effect stays pending, is claimed once concurrently, and becomes stale when the
	// document advances instead of acting on the new stage.
	rec := &recoveryFixture{testCASStore: newTestCASStore(resumed), lang: "en", facts: TaskFacts{Lang: "en"}}
	rec.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return errors.New("device offline") })
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "chain"}
	if _, _, err := Recover(ctx, rec, "t1", in, at.Add(2*time.Second)); err == nil {
		t.Fatal("offline recovery succeeded")
	}
	mid, _ := rec.load()
	adv := Clone(mid)
	adv.Current = 1
	if _, err := rec.save(adv, mid.Revision, at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	before, _, _, _, _ := rec.counts()
	if err := ReconcileRecovery(ctx, rec, "t1", at.Add(4*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale recovery err = %v", err)
	}
	after, _, _, _, _ := rec.counts()
	if after != before {
		t.Fatalf("stale recovery executed side effect: %d -> %d", before, after)
	}
	staleDoc, _ := rec.load()
	if op := staleDoc.RecoveryOps[findRecoveryOp(staleDoc, "chain")]; op.Pending || !op.Stale {
		t.Fatalf("stale recovery op = %+v", op)
	}
	// 3. A failed supervisor notification leaves the handoff pending (not notified) and succeeds on the same key.
	hp := testPipeline(t, 2)
	hf := &recoveryFixture{testCASStore: newTestCASStore(hp), lang: "en", facts: TaskFacts{Lang: "en", SupervisorSession: "sup1"}, supervisor: "sup1"}
	hf.notifyErr = errors.New("supervision off")
	hand := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "hand-chain"}
	if _, _, err := Recover(ctx, hf, "t1", hand, now); err == nil {
		t.Fatal("dropped supervisor signal reported success")
	}
	pendingHand, _ := hf.load()
	if !pendingHand.HandoffNotifiedAt.IsZero() {
		t.Fatal("dropped supervisor signal was recorded as notified")
	}
	hf.notifyErr = nil
	doneHand, _, err := Recover(ctx, hf, "t1", hand, now.Add(time.Second))
	if err != nil || doneHand == nil || doneHand.HandoffNotifiedAt.IsZero() {
		t.Fatalf("handoff retry = %+v err = %v", doneHand, err)
	}
}

func TestCancelAndHotSwapRejectReplacementAfterCASConflict(t *testing.T) {
	for _, action := range []string{"cancel", "hot-swap"} {
		t.Run(action, func(t *testing.T) {
			now := time.Now().UTC()
			original, replacement := testPipeline(t, 2), testPipeline(t, 2)
			replacement.CreatedAt = original.CreatedAt.Add(time.Second)
			current, writes := original, 0
			var cancel http.HandlerFunc
			h := &routeHostAdapter{
				HandleTodoAndTaskFn: func(todoRoute, _ string, fn http.HandlerFunc) {
					if todoRoute == assistantwire.RouteTodoRolePipelineCancel {
						cancel = fn
					}
				},
				HandleFn:             func(string, http.HandlerFunc) {},
				FullRoleFn:           func(*http.Request) bool { return true },
				EnabledFn:            func(context.Context) bool { return true },
				EnsureTodosLoadedFn:  func(context.Context) error { return nil },
				LoadFn:               func(context.Context, string) (*assistantwire.RolePipeline, error) { return Clone(current), nil },
				LangFn:               func(context.Context) string { return "en" },
				TaskFactsFn:          func(context.Context, string) TaskFacts { return TaskFacts{} },
				CollaborationRolesFn: func(context.Context) []assistantwire.CollaborationRole { return rulesTestRoles() },
				SaveFn: func(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error) {
					writes++
					current = replacement
					return nil, ErrConflict
				},
			}
			if action == "cancel" {
				RegisterRoutes(h, nil)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/cancel", strings.NewReader(`{"idempotency_key":"cancel"}`))
				req.SetPathValue("id", "t1")
				w := httptest.NewRecorder()
				cancel(w, req)
				if w.Code != http.StatusConflict {
					t.Fatalf("cancel returned %d: %s", w.Code, w.Body.String())
				}
			} else if _, err := HotSwap(t.Context(), h, "t1", assistantwire.RolePipelineHotSwapRequest{Role: "@dev", IdempotencyKey: "swap"}, now); !errors.Is(err, ErrConflict) {
				t.Fatalf("hot-swap returned %v", err)
			}
			if writes != 1 || current != replacement {
				t.Fatalf("%s touched the replacement document after conflict: %d writes", action, writes)
			}
		})
	}
}

func TestCancelReplayReleasesSeatsAndArchiveKeepsDelivery(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	p.Stages[0].VerifySeats = []assistantwire.RolePipelineVerifySeat{
		{Role: "@qa", MachineID: "box", SessionID: "seat-qa", State: assistantwire.RolePipelineSeatStateRunning},
		{Role: "@sec", MachineID: "box", SessionID: "seat-sec", State: assistantwire.RolePipelineSeatStateRunning},
	}
	p.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight", PriorState: assistantwire.RolePipelineRunning,
		Target: assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s1"}}
	store := newTestCASStore(p)
	store.rev, store.doc.Revision = 1, 1
	var mu sync.Mutex
	var released [][]assistantwire.RolePipelineVerifySeat
	var cancelHandler http.HandlerFunc
	host := &routeHostAdapter{
		HandleTodoAndTaskFn: func(todoRoute, _ string, fn http.HandlerFunc) {
			if todoRoute == assistantwire.RouteTodoRolePipelineCancel {
				cancelHandler = fn
			}
		},
		HandleFn:            func(string, http.HandlerFunc) {},
		FullRoleFn:          func(*http.Request) bool { return true },
		EnabledFn:           func(context.Context) bool { return true },
		EnsureTodosLoadedFn: func(context.Context) error { return nil },
		LoadFn:              func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn: func(_ context.Context, q *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return store.save(q, expected, at)
		},
		ReleaseSeatsFn: func(_ context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
			mu.Lock()
			released = append(released, append([]assistantwire.RolePipelineVerifySeat(nil), seats...))
			mu.Unlock()
			return nil
		},
		LangFn: func(context.Context) string { return "en" },
		ProjectFn: func(_ context.Context, _ string, q *assistantwire.RolePipeline, _ time.Time) *assistantwire.RolePipelineSummary {
			return SummaryOf(q)
		},
	}
	RegisterRoutes(host, nil)
	if cancelHandler == nil {
		t.Fatal("cancel route not registered")
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/cancel", strings.NewReader(body))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		cancelHandler(rec, req)
		return rec
	}
	first := post(`{"expected_revision":1,"idempotency_key":"cancel-1"}`)
	var out assistantwire.RolePipelineResponse
	if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &out) != nil || out.Pipeline == nil ||
		out.Pipeline.State != assistantwire.RolePipelineCancelled || out.Pipeline.Delivery == nil || out.Pipeline.Delivery.Key != "inflight" {
		t.Fatalf("cancel = %d %s", first.Code, first.Body.String())
	}
	mu.Lock()
	firstReleased := append([][]assistantwire.RolePipelineVerifySeat(nil), released...)
	mu.Unlock()
	if len(firstReleased) != 1 || len(firstReleased[0]) != 2 || firstReleased[0][0].SessionID != "seat-qa" {
		t.Fatalf("first cancel released = %+v", firstReleased)
	}
	// Replaying the same cancel key must still release any seats whose earlier release did not complete.
	second := post(`{"idempotency_key":"cancel-1"}`)
	mu.Lock()
	secondReleased := append([][]assistantwire.RolePipelineVerifySeat(nil), released...)
	mu.Unlock()
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), `"replayed":true`) ||
		len(secondReleased) != 2 || len(secondReleased[1]) != 2 {
		t.Fatalf("cancel replay = %d %s releases=%+v", second.Code, second.Body.String(), secondReleased)
	}
	reopened, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	reopened.Delivery = nil // the old in-flight delivery has been reconciled
	if changed, _ := SyncTaskReview(reopened, TaskReviewReopened, "", now); !changed {
		t.Fatal("task did not reopen")
	}
	reopened, err = store.save(reopened, reopened.Revision, now)
	if err != nil {
		t.Fatal(err)
	}
	historical := post(`{"idempotency_key":"cancel-1"}`)
	mu.Lock()
	finalReleases := len(released)
	mu.Unlock()
	if historical.Code != http.StatusOK || json.Unmarshal(historical.Body.Bytes(), &out) != nil || !out.Replayed ||
		out.Pipeline.Revision != reopened.Revision || out.Pipeline.State != assistantwire.RolePipelineRunning || finalReleases != 2 {
		t.Fatalf("replay of retired cancel changed the reopened document or released another seat: %d %s release count=%d",
			historical.Code, historical.Body, finalReleases)
	}
	// Archive keeps an in-flight delivery claim for reconciliation.
	arch := testPipeline(t, 2)
	arch.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight", PriorState: assistantwire.RolePipelineRunning,
		Target: assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s1"}}
	if _, err := ApplyRecovery(arch, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive}, TaskFacts{Lang: "en"}, now); err != nil {
		t.Fatal(err)
	}
	if arch.Delivery == nil || arch.Delivery.Key != "inflight" || arch.ArchivedAt.IsZero() {
		t.Fatalf("archive dropped in-flight delivery or failed to archive: %+v", arch)
	}
}

func TestPipelineResponseRejectsMixedRevisionsAndLocalizesEarlierErrors(t *testing.T) {
	p := testPipeline(t, 2)
	p.Revision = 3
	host := &routeHostAdapter{
		LangFn: func(context.Context) string { return "ja" },
		ProjectFn: func(_ context.Context, _ string, q *assistantwire.RolePipeline, _ time.Time) *assistantwire.RolePipelineSummary {
			if q != p {
				t.Fatal("the caller's snapshot was replaced")
			}
			sum := SummaryOf(q)
			sum.Revision++
			return sum
		},
	}
	w := httptest.NewRecorder()
	writePipelineResponse(w, httptest.NewRequest(http.MethodGet, "/", nil), host, assistantwire.RolePipelineResponse{Pipeline: p}, time.Now())
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), `"summary"`) || !strings.Contains(w.Body.String(), i18n.T(i18n.Ja, "assistant-role_pipeline.err_conflict")) {
		t.Fatalf("mixed revisions were not rejected: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	previous := localizedErr(ErrNotAllowed, "en", "assistant-role_pipeline.err_no_supervisor")
	WriteHTTPError(w, previous, "ja")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), i18n.T(i18n.Ja, "assistant-role_pipeline.err_no_supervisor")) || strings.Contains(w.Body.String(), previous.Error()) {
		t.Fatalf("an earlier caller's language crossed the HTTP boundary: %d %s", w.Code, w.Body.String())
	}
}

func TestUnavailableProjectionDefersRecoveryAndStopsNudges(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	unavailable := TaskFacts{ReadFailed: true}
	nudge := &selfHealHost{testCASStore: newTestCASStore(p), facts: unavailable, sessions: idleSession(), known: true}
	if err := SelfHealReceiptMissing(t.Context(), nudge, p, now); err != nil {
		t.Fatal(err)
	}
	if cur, _ := nudge.load(); nudge.sendCount() != 0 || cur.ReceiptNudge != nil {
		t.Fatalf("unavailable projection produced a nudge: %+v", cur)
	}
	pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
	key := p.RecoveryOps[0].EffectKey
	h := &recoveryFixture{testCASStore: newTestCASStore(p), facts: unavailable, lang: "en"}
	if err := ReconcileRecovery(t.Context(), h, "t1", now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("unavailable projection: %v", err)
	}
	mid, _ := h.load()
	if h.redispatch != 0 || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale {
		t.Fatalf("unavailable projection settled or executed the operation: %+v", mid)
	}
	h.facts = TaskFacts{}
	if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := h.load()
	if h.redispatch != 1 || len(h.redispatchKeys) != 1 || h.redispatchKeys[0] != key || got.RecoveryOps[0].Pending {
		t.Fatalf("recovery lost its pending effect: %+v, keys=%v", got, h.redispatchKeys)
	}
}
