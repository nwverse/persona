package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type changingNudgeSession struct {
	*selfHealHost
	second []proto.Session
	known  bool
}

func (h *changingNudgeSession) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	h.stageSessions++
	if h.stageSessions == 1 {
		return idleSession(), true
	}
	return h.second, h.known
}

func TestReceiptNudgeReobservesMissingReceiptBeforeSend(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		live  proto.Session
		known bool
		want  int
	}{
		{name: "receipt still missing", live: proto.Session{State: proto.StateIdle}, known: true, want: 1},
		{name: "waiting for the user", live: proto.Session{State: proto.StateNeedsYou}, known: true},
		{name: "open interaction", live: proto.Session{State: proto.StateIdle, PendingInteractions: 1}, known: true},
		{name: "usage limit", live: proto.Session{State: proto.StateIdle, TurnError: "rate limited", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}, known: true},
		{name: "unreadable", live: proto.Session{State: proto.StateIdle}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := stoppedStagePipeline(t, now)
			tc.live.MachineID, tc.live.SessionID = "box", "s1"
			h := &changingNudgeSession{
				selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p)},
				second:       []proto.Session{tc.live}, known: tc.known,
			}
			if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil || h.sendCount() != tc.want || h.stageSessions != 2 {
				t.Fatalf("reminder: error=%v sends=%d observations=%d", err, h.sendCount(), h.stageSessions)
			}
		})
	}
}

type failedResumeDispatch struct{ *resumeFixture }

func (h failedResumeDispatch) Redispatch(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.redispatch++
	return errors.New("temporary dispatch failure")
}

func TestPipelineResumeRechecksWorkingAndPersistsDecisionDispatch(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{Round: 1, Count: 2, Escalated: true}
	base := &resumeFixture{testCASStore: newTestCASStore(p)}
	h := &factResumeHost{resumeFixture: base}
	working := idleSession()
	working[0].State = proto.StateWorking
	h.afterSave = func() { working = idleSession() }
	if ResumePipeline(t.Context(), h, "t1", ResumeOnWorking(), now, func() TaskFacts { return TaskFacts{} }, func() []proto.Session { return working }) {
		t.Fatal("working event resumed after the session stopped")
	}
	if got, _ := h.load(); got.State != p.State || got.ReceiptNudge == nil || !got.ReceiptNudge.Escalated || got.ReceiptNudge.Count != 2 {
		t.Fatalf("working rollback lost stage state or reminder budget: %+v", got)
	}
	if !ResumeStageRequest(t.Context(), failedResumeDispatch{base}, "t1", TaskFacts{}, idleSession(), ResumeOnDecision(), now.Add(time.Second)) {
		t.Fatal("delivered decision did not record resume")
	}
	got, _ := h.load()
	if base.redispatch != 1 || len(got.RecoveryOps) != 1 || !got.RecoveryOps[0].Pending || !got.RecoveryOps[0].DecisionResume || got.RecoveryOps[0].EffectKey == "" {
		t.Fatalf("failed dispatch has no durable recovery operation: %+v", got.RecoveryOps)
	}
}

func TestDeliveredDecisionKeepsBlockIdentityAcrossTemporaryWait(t *testing.T) {
	now := time.Now().UTC()
	accepted := now.Add(-time.Minute)
	p := stoppedStagePipeline(t, accepted.Add(-time.Minute))
	p.CreatedAt = accepted.Add(-time.Minute)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, accepted.Add(-time.Second)
	p.UpdatedAt = now
	h := &factResumeHost{resumeFixture: &resumeFixture{testCASStore: newTestCASStore(p)}}
	waiting := false
	h.afterSave = func() { waiting = true }
	resume := func(at time.Time) bool {
		return ResumePipelineWithTodo(t.Context(), h, "t1", ResumeOnDecision(), at,
			func(string) (bool, bool) { return true, true },
			func(bool) TaskFacts { return TaskFacts{Waiting: waiting} },
			func(bool) []proto.Session { return idleSession() }, accepted)
	}
	if resume(now) {
		t.Fatal("temporary wait settled the obligation")
	}
	rolledBack, _ := h.load()
	if rolledBack.State != assistantwire.RolePipelineNeedsUser || !rolledBack.BlockedAt.Equal(p.BlockedAt) ||
		!rolledBack.UpdatedAt.After(accepted) || h.redispatch != 0 {
		t.Fatalf("temporary wait changed the occurrence: %+v", rolledBack)
	}
	h.afterSave, waiting = nil, false
	if resume(now.Add(time.Second)) {
		t.Fatal("an unconfirmed dispatch settled the obligation")
	}
	got, _ := h.load()
	if got.State != assistantwire.RolePipelineRunning || h.redispatch != 1 || len(got.RecoveryOps) != 1 ||
		!got.RecoveryOps[0].Pending || !got.RecoveryOps[0].DecisionAcceptedAt.Equal(accepted) {
		t.Fatalf("old receipt lost its durable resume after the wait: %+v", got)
	}
}

func TestArchivedPipelineRejectsReviewBeforeReplay(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State, p.ArchivedAt = assistantwire.RolePipelineCancelled, now
	p.Reworks = []assistantwire.RolePipelineRework{{RequestKey: "old-rework"}}
	for _, verdict := range []string{"accepted", "rework", "cancelled", "needs_user"} {
		plan := PlanTaskReview(p, verdict, "", nil, "old-rework", now)
		if plan.RefusalError() == nil || plan.Next != nil || plan.Sync.Dispatch {
			t.Fatalf("%s permitted archived review: %+v", verdict, plan)
		}
	}
}

func TestTaskReopenWaitsForTheOriginalClaimToSettle(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.Delivery = &assistantwire.RoleStageDelivery{Key: "original-start"}
	if !syncTaskLifecycleSnapshot(p, TaskReviewClosed, now) || p.Delivery == nil || p.State != assistantwire.RolePipelineCancelled {
		t.Fatalf("closure erased the original claim: %+v", p)
	}
	if !syncTaskLifecycleSnapshot(p, TaskReviewReopened, now.Add(time.Second)) || !HasPendingRecovery(p) ||
		p.Delivery == nil || p.State != assistantwire.RolePipelineCancelled {
		t.Fatalf("reopen did not retain the in-flight claim: %+v", p)
	}
	p.Delivery = nil
	if !syncTaskLifecycleSnapshot(p, TaskReviewReopened, now.Add(2*time.Second)) || HasPendingRecovery(p) || p.State != assistantwire.RolePipelineRunning {
		t.Fatalf("reopen did not finish after claim settlement: %+v", p)
	}
}
