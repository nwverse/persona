package rolepipeline

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func manualNudgeFixture(t *testing.T, now time.Time) (*assistantwire.RolePipeline, *selfHealHost, *routeHostAdapter) {
	t.Helper()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
		Round: 1, MachineID: "box", SessionID: "s1", Count: 2, Max: 2, LastKey: "prior",
		Attempts: 2, Escalated: true, EscalatedAt: now, PriorState: assistantwire.RolePipelineStateRework,
	}
	dev := &selfHealHost{testCASStore: newTestCASStore(p), known: true, sessions: idleSession()}
	h := NewRouteHost()
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return dev.load() }
	h.SaveFn, h.LangFn = dev.Save, dev.Lang
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{} }
	h.AgentsFn = func(context.Context, string) []proto.Session { return idleSession() }
	h.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return NudgeReceiptFor(ctx, id, op, "en", at, dev, h.LoadFn)
	}
	return p, dev, h
}

func manualNudgeRequest() assistantwire.RolePipelineRecoverRequest {
	return assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionNudgeReceipt, IdempotencyKey: "remind"}
}

func TestManualNudgeSuggestionAndAdmissionRequireMissingReceipt(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		session proto.Session
	}{
		{"working", proto.Session{State: proto.StateWorking}},
		{"needs user", proto.Session{State: proto.StateNeedsYou}},
		{"pending", proto.Session{State: proto.StateIdle, PendingInteractions: 1}},
		{"limited", proto.Session{State: proto.StateIdle, TurnError: "wait", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}},
		{"interrupted", proto.Session{State: proto.StateIdle, TurnError: "interrupted"}},
		{"unknown", proto.Session{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, dev, h := manualNudgeFixture(t, now)
			tc.session.MachineID, tc.session.SessionID = "box", "s1"
			busy := []proto.Session{tc.session}
			h.AgentsFn = func(context.Context, string) []proto.Session { return busy }
			if slices.Contains(SummaryWithFacts(p, busy, now, TaskFacts{}).SuggestedActions, manualNudgeRequest().Action) {
				t.Fatal("offered a reminder for a session with no missing receipt")
			}
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrNotAllowed) {
				t.Fatalf("expected refusal: %v", err)
			}
			cur, _ := dev.load()
			if cur.Revision != 0 || dev.sendCount() != 0 || len(cur.RecoveryOps) != 0 {
				t.Fatalf("refusal mutated pipeline: %+v", cur)
			}
			if !slices.Contains(SummaryWithFacts(p, idleSession(), now, TaskFacts{}).SuggestedActions, manualNudgeRequest().Action) {
				t.Fatal("an idle worker behind a reminder escalation must be eligible")
			}
			h.AgentsFn = func(context.Context, string) []proto.Session { return idleSession() }
			dev.sessions = busy
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected late refusal: %v", err)
			}
			cur, _ = dev.load()
			if cur.State != p.State || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) || dev.sendCount() != 0 ||
				HasPendingRecovery(cur) || !cur.RecoveryOps[0].Stale || !cur.RecoveryOps[0].ClaimedAt.IsZero() {
				t.Fatalf("late refusal altered escalation or retained claim: %+v", cur)
			}
		})
	}
}

func TestManualNudgeChecksAgainAtClaim(t *testing.T) {
	now := time.Now().UTC()
	p, dev, h := manualNudgeFixture(t, now)
	reads := 0
	h.AgentsFn = func(context.Context, string) []proto.Session {
		reads++
		sessions := idleSession()
		if reads > 1 {
			sessions[0].State = proto.StateNeedsYou
		}
		return sessions
	}
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim not refused: %v", err)
	}
	cur, _ := dev.load()
	if reads != 2 || dev.stageSessions != 0 || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) || HasPendingRecovery(cur) {
		t.Fatalf("claim used stale observation: reads=%d device reads=%d state=%+v", reads, dev.stageSessions, cur)
	}
}

func TestManualNudgeBackoffSurvivesRestartAndExpires(t *testing.T) {
	now := time.Now().UTC()
	p, dev, h := manualNudgeFixture(t, now)
	dev.known = false
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("unreadable session: %v", err)
	}
	for attempt := 1; attempt <= receiptNudgeAttemptsMax; attempt++ {
		cur, _ := dev.load()
		op := cur.RecoveryOps[0]
		if op.NudgeAttempts != attempt || !op.ClaimedAt.IsZero() || dev.sendCount() != 0 ||
			cur.State != p.State || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) {
			t.Fatalf("attempt %d modified budget: %+v", attempt, cur)
		}
		if attempt == receiptNudgeAttemptsMax {
			if HasPendingRecovery(cur) || !op.Stale || !op.NudgeRetryAt.IsZero() {
				t.Fatalf("exhausted operation kept ownership: %+v", op)
			}
			break
		}
		if !op.NudgeRetryAt.Equal(now.Add(ReceiptNudgeDelay*time.Duration(attempt))) || !op.Pending {
			t.Fatalf("incorrect backoff: %+v", op)
		}
		if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now.Add(time.Second)); !errors.Is(err, ErrConflict) {
			t.Fatalf("same-key replay bypassed backoff: %v", err)
		}
		now = op.NudgeRetryAt
		if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(-time.Nanosecond)); err != nil || dev.stageSessions != attempt {
			t.Fatalf("premature restart retry: %v", err)
		}
		if err := ReconcileRecovery(t.Context(), h, "t1", now); !errors.Is(err, ErrTaskFactsUnavailable) {
			t.Fatalf("expected retry at deadline: %v", err)
		}
	}
}

func TestManualNudgeConfirmedOnceAfterTransportFailure(t *testing.T) {
	now := time.Now().UTC()
	p, dev, h := manualNudgeFixture(t, now)
	dev.setFailSend(true)
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); err == nil {
		t.Fatal("transport failure reported success")
	}
	cur, _ := dev.load()
	op := cur.RecoveryOps[0]
	if cur.State != p.State || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) || !op.Pending || op.EffectKey == "" {
		t.Fatalf("RPC failure changed budget: %+v", cur)
	}
	dev.setFailSend(false)
	if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt); err != nil {
		t.Fatal(err)
	}
	done, replay, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), op.NudgeRetryAt.Add(time.Second))
	if err != nil || !replay || !slices.Equal(dev.sentKeys(), []string{op.EffectKey}) || HasPendingRecovery(done) ||
		done.State != p.ReceiptNudge.PriorState || done.ReceiptNudge.LastKey != op.EffectKey || done.ReceiptNudge.Count != 1 ||
		done.ReceiptNudge.SentAt.IsZero() || done.RecoveryOps[0].DeliveredAt.IsZero() || done.RecoveryOps[0].DeliveredSession != "s1" {
		t.Fatalf("receipt replay: err=%v replay=%t sends=%v doc=%+v", err, replay, dev.sentKeys(), done)
	}
}

func TestManualNudgeReplaysDurableReceiptAfterSettlementFailure(t *testing.T) {
	now := time.Now().UTC()
	_, dev, h := manualNudgeFixture(t, now)
	save := h.SaveFn
	h.SaveFn = func(ctx context.Context, p *assistantwire.RolePipeline, revision int64, at time.Time) (*assistantwire.RolePipeline, error) {
		if !p.RecoveryOps[0].CompletedAt.IsZero() {
			return nil, errors.New("temporary settlement failure")
		}
		return save(ctx, p, revision, at)
	}
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); err == nil {
		t.Fatal("failed settlement was reported as success")
	}
	cur, _ := dev.load()
	op := cur.RecoveryOps[0]
	if !op.Pending || op.DeliveredAt.IsZero() || op.DeliveredSession != "s1" || cur.ReceiptNudge.SentAt.IsZero() || dev.sendCount() != 1 {
		t.Fatalf("failed settlement lost receipt: %+v", cur)
	}
	h.SaveFn = save
	h.AgentsFn = func(context.Context, string) []proto.Session {
		t.Fatal("settlement looked for a new send target")
		return nil
	}
	if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	cur, _ = dev.load()
	if HasPendingRecovery(cur) || cur.RecoveryOps[0].CompletedAt.IsZero() || !slices.Equal(dev.sentKeys(), []string{op.EffectKey}) {
		t.Fatalf("restart repeated or missed settlement: sends=%v doc=%+v", dev.sentKeys(), cur)
	}
}

func TestManualNudgeReleasesAutomaticWatchOnLateRefusal(t *testing.T) {
	now := time.Now().UTC()
	p, dev, h := manualNudgeFixture(t, now)
	p.State = assistantwire.RolePipelineRunning
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{Round: 1, Count: 1, Max: 2, LastKey: "prior", SentAt: now.Add(-time.Hour)}
	if _, err := dev.save(p, 0, now); err != nil {
		t.Fatal(err)
	}
	dev.known = false
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("expected transient observation failure: %v", err)
	}
	dev.known = true
	cur, _ := dev.load()
	if err := SelfHealReceiptMissing(t.Context(), dev, cur, now); err != nil || NeedsReceiptWatch(cur) || dev.sendCount() != 0 {
		t.Fatalf("automatic timer competed with pending manual operation: %v", err)
	}
	dev.sessions[0].State = proto.StateWorking
	if err := ReconcileRecovery(t.Context(), h, "t1", cur.RecoveryOps[0].NudgeRetryAt); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected working session to reject retry: %v", err)
	}
	cur, _ = dev.load()
	if !NeedsReceiptWatch(cur) || HasPendingRecovery(cur) || !reflect.DeepEqual(p.ReceiptNudge, cur.ReceiptNudge) || dev.sendCount() != 0 {
		t.Fatalf("automatic watch was not restored after refusal: %+v", cur)
	}
}
