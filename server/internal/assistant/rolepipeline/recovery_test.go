package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type selfHealHost struct {
	*testCASStore
	mu            sync.Mutex
	sessions      []proto.Session
	known         bool
	sent          []map[string]any
	failSend      bool
	facts         TaskFacts
	dispatched    int
	redispatch    int
	off           bool
	stageSessions int
}

func (h *selfHealHost) On(context.Context) bool { return !h.off }
func (h *selfHealHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *selfHealHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *selfHealHost) Call(_ context.Context, _ string, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failSend {
		return rpc.ErrNotSent
	}
	if method == proto.MethodSessionEchoStatus {
		out.(*proto.SessionEchoStatus).State = proto.EchoKnownUnseen
		return nil
	}
	if method != assistantwire.DeviceSessionSend && method != assistantwire.DeviceSessionSendOnce && method != proto.MethodSessionSendUnseen {
		return errors.New("unexpected method " + method)
	}
	h.sent = append(h.sent, params.(map[string]any))
	rv := reflect.ValueOf(out)
	if rv.Kind() == reflect.Pointer && !rv.IsNil() {
		if f := rv.Elem().FieldByName("OK"); f.IsValid() && f.CanSet() {
			f.SetBool(true)
		}
	}
	return nil
}
func (h *selfHealHost) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (h *selfHealHost) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
}
func (h *selfHealHost) Logf(string, ...any) {}
func (h *selfHealHost) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stageSessions++
	return append([]proto.Session(nil), h.sessions...), h.known
}
func (h *selfHealHost) Lang(context.Context) string { return "en" }
func (h *selfHealHost) TaskFactsFor(context.Context) TaskFacts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}
func (h *selfHealHost) Dispatch(context.Context, string, *assistantwire.RolePipeline) error {
	h.dispatched++
	return nil
}
func (h *selfHealHost) Redispatch(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.redispatch++
	return nil
}
func (h *selfHealHost) setFailSend(v bool) {
	h.mu.Lock()
	h.failSend = v
	h.mu.Unlock()
}
func (h *selfHealHost) sentKeys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sent))
	for _, m := range h.sent {
		out = append(out, m["client_msg_id"].(string))
	}
	return out
}
func (h *selfHealHost) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sent)
}

type recoveryFixture struct {
	*testCASStore
	mu             sync.Mutex
	lang           string
	facts          TaskFacts
	supervisor     string
	retryStarted   bool
	retryErr       error
	retryCalls     int
	redispatch     int
	redispatchKeys []string
	redispatchErr  error
	nudge          int
	nudgeErr       error
	notify         int
	notifyErr      error
	skip           int
	skipErr        error
	released       []assistantwire.RolePipelineVerifySeat
	sideEffect     func(action assistantwire.RolePipelineRecoveryAction) error
}

func (h *recoveryFixture) On(context.Context) bool { return true }
func (h *recoveryFixture) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *recoveryFixture) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *recoveryFixture) ReleaseSeats(_ context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
	h.mu.Lock()
	h.released = append(h.released, seats...)
	h.mu.Unlock()
	return nil
}
func (h *recoveryFixture) Lang(context.Context) string { return h.lang }
func (h *recoveryFixture) TaskFacts(context.Context, string) TaskFacts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}
func (h *recoveryFixture) sideEffectFor(action assistantwire.RolePipelineRecoveryAction) error {
	if h.sideEffect != nil {
		return h.sideEffect(action)
	}
	return nil
}
func (h *recoveryFixture) RetryStart(context.Context, string, time.Time) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retryCalls++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionRetryStart); err != nil {
		return false, err
	}
	return h.retryStarted, h.retryErr
}
func (h *recoveryFixture) Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.RedispatchWithKey(ctx, todoID, p, "", now)
}

func (h *recoveryFixture) RedispatchWithKey(_ context.Context, _ string, _ *assistantwire.RolePipeline, key string, _ time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.redispatch++
	h.redispatchKeys = append(h.redispatchKeys, key)
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionRetryStage); err != nil {
		return err
	}
	return h.redispatchErr
}
func (h *recoveryFixture) NudgeReceipt(_ context.Context, _ string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nudge++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionNudgeReceipt); err != nil {
		return err
	}
	if err := h.nudgeErr; err != nil {
		return err
	}
	cur, _ := h.load()
	if err := confirmManualNudge(cur, op, now); err != nil {
		return err
	}
	_, err := h.save(cur, cur.Revision, now)
	return err
}
func (h *recoveryFixture) NotifySupervisor(context.Context, string, *assistantwire.RolePipeline, string, string, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notify++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionHandoffSupervisor); err != nil {
		return err
	}
	return h.notifyErr
}
func (h *recoveryFixture) SkipReview(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.skip++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionSkipReview); err != nil {
		return err
	}
	return h.skipErr
}
func (h *recoveryFixture) counts() (redispatch, nudge, notify, skip, retry int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.redispatch, h.nudge, h.notify, h.skip, h.retryCalls
}
func (h *recoveryFixture) setSideEffect(fn func(assistantwire.RolePipelineRecoveryAction) error) {
	h.mu.Lock()
	h.sideEffect = fn
	h.mu.Unlock()
}

func stoppedStagePipeline(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s1", At: now}}
	return p
}

func idleSession() []proto.Session {
	return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateIdle}}
}

type resumeFixture struct {
	*testCASStore
	dispatched int
	redispatch int
}

func (h *resumeFixture) On(context.Context) bool { return true }
func (h *resumeFixture) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *resumeFixture) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *resumeFixture) Dispatch(context.Context, string, *assistantwire.RolePipeline) error {
	h.dispatched++
	return nil
}
func (h *resumeFixture) Redispatch(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.redispatch++
	return nil
}
func (h *resumeFixture) Logf(string, ...any) {}

func TestReceiptNudgeRespectsBackoffAttemptCapAndQuietPeriod(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now().UTC()
	p := stoppedStagePipeline(t, t0)
	h := &reminderNode{
		selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), sessions: idleSession(), known: true},
		writeErr:     context.DeadlineExceeded,
		echo:         proto.EchoKnownUnseen,
	}
	if err := SelfHealReceiptMissing(ctx, h, p, t0); err != nil {
		t.Fatal(err)
	}
	got, _ := h.load()
	if got.ReceiptNudge == nil || got.ReceiptNudge.Count != 1 || got.ReceiptNudge.Attempts != 1 || !got.ReceiptNudge.SentAt.IsZero() ||
		got.ReceiptNudge.NextAt.IsZero() || got.ReceiptNudge.Delivery != proto.SessionDeliveryUnknown || h.writes != 0 || len(h.keys) != 1 {
		t.Fatalf("failed first send = %+v attempts=%d", got.ReceiptNudge, len(h.keys))
	}
	// An unconfirmed send must wait for NextAt instead of spinning.
	if err := SelfHealReceiptMissing(ctx, h, got, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = h.load()
	if got.ReceiptNudge.Attempts != 1 || got.ReceiptNudge.Count != 1 {
		t.Fatalf("immediate retry bypassed NextAt: %+v", got.ReceiptNudge)
	}
	// Every timeout requires authoritative absence before the next guarded retry.
	proveAbsent := func(cur *assistantwire.RolePipeline, at time.Time) *assistantwire.RolePipeline {
		t.Helper()
		if err := SelfHealReceiptMissing(ctx, h, cur, at); err != nil {
			t.Fatal(err)
		}
		next, _ := h.load()
		if !next.ReceiptNudge.RetryUnseen || next.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent ||
			len(h.keys) != cur.ReceiptNudge.Attempts || h.checks != cur.ReceiptNudge.Attempts {
			t.Fatalf("missing absence proof: %+v attempts=%v probes=%d", next.ReceiptNudge, h.keys, h.checks)
		}
		return next
	}
	now := got.ReceiptNudge.NextAt.Add(time.Second)
	for i := 2; i <= receiptNudgeAttemptsMax; i++ {
		got = proveAbsent(got, now)
		if err := SelfHealReceiptMissing(ctx, h, got, now); err != nil {
			t.Fatal(err)
		}
		got, _ = h.load()
		if got.ReceiptNudge.Attempts != i {
			t.Fatalf("attempt %d = %+v", i, got.ReceiptNudge)
		}
		next := got.ReceiptNudge.NextAt
		if gap := next.Sub(now); gap != ReceiptNudgeDelay*time.Duration(i) {
			t.Fatalf("attempt %d backoff = %v", i, gap)
		}
		if err := SelfHealReceiptMissing(ctx, h, got, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if got2, _ := h.load(); got2.ReceiptNudge.Attempts != i {
			t.Fatalf("attempt %d bypassed NextAt", i)
		}
		now = next.Add(time.Second)
	}
	got = proveAbsent(got, now)
	if err := SelfHealReceiptMissing(ctx, h, got, now); err != nil {
		t.Fatal(err)
	}
	got, _ = h.load()
	if got.State != assistantwire.RolePipelineNeedsUser || got.ReceiptNudge == nil || !got.ReceiptNudge.Escalated {
		t.Fatalf("exhausted attempts did not escalate: %+v nudge=%+v", got, got.ReceiptNudge)
	}

	// Successful sends use distinct keys; after the final reminder the escalation waits for the quiet period.
	t1 := time.Now().UTC()
	p2 := stoppedStagePipeline(t, t1)
	h2 := &selfHealHost{testCASStore: newTestCASStore(p2), sessions: idleSession(), known: true}
	if err := SelfHealReceiptMissing(ctx, h2, p2, t1); err != nil {
		t.Fatal(err)
	}
	g1, _ := h2.load()
	if g1.ReceiptNudge == nil || g1.ReceiptNudge.Count != 1 || g1.ReceiptNudge.SentAt.IsZero() || h2.sendCount() != 1 {
		t.Fatalf("first nudge = %+v sends=%d", g1.ReceiptNudge, h2.sendCount())
	}
	if err := SelfHealReceiptMissing(ctx, h2, g1, t1.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if g2, _ := h2.load(); g2.ReceiptNudge.Count != 1 || h2.sendCount() != 1 {
		t.Fatalf("early repeat changed nudge: %+v sends=%d", g2.ReceiptNudge, h2.sendCount())
	}
	t2 := g1.ReceiptNudge.NextAt.Add(time.Second)
	if err := SelfHealReceiptMissing(ctx, h2, g1, t2); err != nil {
		t.Fatal(err)
	}
	g2, _ := h2.load()
	if g2.ReceiptNudge.Count != 2 || g2.ReceiptNudge.SentAt.IsZero() || h2.sendCount() != 2 || h2.sentKeys()[0] == h2.sentKeys()[1] {
		t.Fatalf("second nudge = %+v sends=%v", g2.ReceiptNudge, h2.sentKeys())
	}
	// Count reached Max, but NextAt has not passed: must NOT escalate early.
	if err := SelfHealReceiptMissing(ctx, h2, g2, t2.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	g2, _ = h2.load()
	if g2.State != assistantwire.RolePipelineRunning || g2.ReceiptNudge.Escalated || h2.sendCount() != 2 {
		t.Fatalf("escalated before quiet period: state=%s nudge=%+v", g2.State, g2.ReceiptNudge)
	}
	t3 := g2.ReceiptNudge.NextAt.Add(time.Second)
	if err := SelfHealReceiptMissing(ctx, h2, g2, t3); err != nil {
		t.Fatal(err)
	}
	g2, _ = h2.load()
	if g2.State != assistantwire.RolePipelineNeedsUser || g2.ReceiptNudge == nil || !g2.ReceiptNudge.Escalated || h2.sendCount() != 2 {
		t.Fatalf("final escalation = %+v nudge=%+v sends=%d", g2, g2.ReceiptNudge, h2.sendCount())
	}
	sum := SummaryWithFacts(g2, idleSession(), t3, TaskFacts{Lang: "en"})
	if sum.EffectiveState != assistantwire.RolePipelineEffectiveStateBlocked || sum.AttentionState != assistantwire.RolePipelineAttentionStateOwnerActionRequired ||
		!isTrue(sum.OwnerActionRequired) || sum.Handler == nil || sum.Handler.Kind != assistantwire.RolePipelineHandlerKindOwner {
		t.Fatalf("escalated summary = %+v handler=%+v", sum, sum.Handler)
	}
}

func TestReceiptNudgePreservesBudgetAndGuardsStaleObservation(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now().UTC()
	p := stoppedStagePipeline(t, t0)
	h := &selfHealHost{testCASStore: newTestCASStore(p), sessions: idleSession(), known: true}
	if err := SelfHealReceiptMissing(ctx, h, p, t0); err != nil {
		t.Fatal(err)
	}
	first, _ := h.load()
	// Working session does not reset the spent budget.
	h.mu.Lock()
	h.sessions = []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}
	h.mu.Unlock()
	if err := SelfHealReceiptMissing(ctx, h, first, t0.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.load(); got.ReceiptNudge == nil || got.ReceiptNudge.Count != 1 {
		t.Fatalf("working observation reset budget: %+v", got.ReceiptNudge)
	}
	// An unavailable session list does not reset or advance anything.
	h.mu.Lock()
	h.known = false
	h.sessions = idleSession()
	h.mu.Unlock()
	if err := SelfHealReceiptMissing(ctx, h, first, t0.Add(ReceiptNudgeDelay+time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.load(); got.ReceiptNudge.Count != 1 {
		t.Fatalf("unknown observation changed budget: %+v", got.ReceiptNudge)
	}
	h.mu.Lock()
	h.known = true
	h.mu.Unlock()
	// Second reminder uses the remaining budget (count 2), proving nothing was reset.
	t1 := first.ReceiptNudge.NextAt.Add(time.Second)
	if err := SelfHealReceiptMissing(ctx, h, first, t1); err != nil {
		t.Fatal(err)
	}
	got, _ := h.load()
	if got.ReceiptNudge.Count != 2 || h.sendCount() != 2 {
		t.Fatalf("budget lost after working/unknown observations: %+v", got.ReceiptNudge)
	}
	// A stale observation from another stage/round or after supervisor handoff cannot mutate the document.
	stale := Clone(got)
	stale.Current = 1
	stale.ReworkRounds = 1
	if err := SelfHealReceiptMissing(ctx, h, stale, t1.Add(3*ReceiptNudgeDelay)); err != nil {
		t.Fatal(err)
	}
	if cur, _ := h.load(); cur.State != assistantwire.RolePipelineRunning || cur.ReceiptNudge.Count != 2 {
		t.Fatalf("stale stage observation mutated document: %+v nudge=%+v", cur, cur.ReceiptNudge)
	}
	handed := Clone(got)
	handed.HandedOffToSupervisor, handed.Supervisor, handed.HandoffNotifiedAt = true, "sup1", t1
	if _, err := h.save(handed, got.Revision, t1); err != nil {
		t.Fatal(err)
	}
	handedDoc, _ := h.load()
	if err := SelfHealReceiptMissing(ctx, h, handedDoc, t1.Add(4*ReceiptNudgeDelay)); err != nil {
		t.Fatal(err)
	}
	if cur, _ := h.load(); cur.State != assistantwire.RolePipelineRunning || cur.ReceiptNudge.Escalated || h.sendCount() != 2 {
		t.Fatalf("old timer acted after supervisor takeover: %+v sends=%d", cur, h.sendCount())
	}
}

func TestLateReceiptAcceptedAfterReceiptEscalation(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	h := &reportRoundHost{testCASStore: newTestCASStore(p)}
	out := HandleReport(t.Context(), h, "box", "s1", "done", "", "findings.md", "", "late result", nil, nil, now)
	if !out.Handled || out.Refused {
		t.Fatalf("late receipt refused: %+v", out)
	}
	got, _ := h.load()
	if got.State == assistantwire.RolePipelineNeedsUser || got.Current != 1 || got.ReceiptNudge != nil {
		t.Fatalf("late receipt not applied: state=%s current=%d nudge=%+v", got.State, got.Current, got.ReceiptNudge)
	}
	// With a real owner decision open, a late escalation receipt is not silently accepted.
	p2 := stoppedStagePipeline(t, now)
	p2.State = assistantwire.RolePipelineNeedsUser
	p2.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	h2 := &decisionReportHost{reportRoundHost: &reportRoundHost{testCASStore: newTestCASStore(p2)}, facts: TaskFacts{DecisionOpen: true}}
	if out := HandleReport(t.Context(), h2, "box", "s1", "done", "", "findings.md", "", "late", nil, nil, now); out.Handled {
		t.Fatalf("late receipt accepted while owner decision open: %+v", out)
	}
}

type decisionReportHost struct {
	*reportRoundHost
	facts TaskFacts
}

func (h *decisionReportHost) TaskFactsFor(context.Context) TaskFacts { return h.facts }

func TestSummaryAttentionSeparatesonomyAndSanitizesDiagnostics(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s1", At: now}}
	running := SummaryWithFacts(p, []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}, now, TaskFacts{Lang: "en"})
	if running.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing || isTrue(running.OwnerActionRequired) ||
		!isTrue(running.VisibleInDock) || running.Handler == nil || running.Handler.Kind != assistantwire.RolePipelineHandlerKindStageAgent ||
		running.Handler.SessionID != "s1" {
		t.Fatalf("running summary = %+v handler=%+v", running, running.Handler)
	}
	// A raw path/command stays in technical_detail and never leaks into last_finding or human_reason.
	p.State = assistantwire.RolePipelineNeedsUser
	p.Attempts = append(p.Attempts, assistantwire.RolePipelineAttempt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Accepted: false,
		Summary: "cannot run /usr/local/bin/tool --token=secret"})
	blocked := SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en", SupervisorSession: "sup1"})
	if blocked.EffectiveState != assistantwire.RolePipelineEffectiveStateBlocked || blocked.AttentionState != assistantwire.RolePipelineAttentionStateOwnerActionRequired ||
		!isTrue(blocked.OwnerActionRequired) || !isTrue(blocked.VisibleInDock) {
		t.Fatalf("blocked summary = %+v", blocked)
	}
	if strings.Contains(blocked.HumanReason, "/usr/local/bin") || strings.Contains(blocked.HumanReason, "secret") ||
		strings.Contains(blocked.LastFinding, "/usr/local/bin") || strings.Contains(blocked.LastFinding, "secret") {
		t.Fatalf("human fields leaked technical detail: reason=%q finding=%q", blocked.HumanReason, blocked.LastFinding)
	}
	if !strings.Contains(blocked.TechnicalDetail, "/usr/local/bin/tool") {
		t.Fatalf("technical detail lost raw cause: %q", blocked.TechnicalDetail)
	}
	for _, action := range blocked.SuggestedActions {
		if err := recoveryActionAllowed(p, action, TaskFacts{Lang: "en", SupervisorSession: "sup1"}, "en"); err != nil {
			t.Fatalf("suggested action %s is refused by recovery: %v", action, err)
		}
	}
	if !containsAction(blocked.SuggestedActions, assistantwire.RolePipelineRecoveryActionRetryStage) ||
		!containsAction(blocked.SuggestedActions, assistantwire.RolePipelineRecoveryActionUnblock) {
		t.Fatalf("blocked actions = %v", blocked.SuggestedActions)
	}
	// Handing off turns owner action into supervisor auto-processing, naming the supervisor session.
	p.HandedOffToSupervisor, p.Supervisor = true, "sup1"
	pendingHandoff := SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en", SupervisorSession: "sup1"})
	if pendingHandoff.EffectiveState != assistantwire.RolePipelineEffectiveStateBlocked ||
		pendingHandoff.AttentionState != assistantwire.RolePipelineAttentionStateOwnerActionRequired {
		t.Fatalf("unnotified handoff claimed auto processing: %+v", pendingHandoff)
	}
	p.HandoffNotifiedAt = now
	handed := SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en", SupervisorSession: "sup1"})
	if handed.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing || isTrue(handed.OwnerActionRequired) ||
		handed.Handler == nil || handed.Handler.Kind != assistantwire.RolePipelineHandlerKindSupervisor || handed.Handler.SessionID != "sup1" {
		t.Fatalf("handoff summary = %+v handler=%+v", handed, handed.Handler)
	}
	// Terminal and task-waiting projections hide the dock and clear owner action.
	p.HandedOffToSupervisor, p.HandoffNotifiedAt = false, time.Time{}
	closed := SummaryWithFacts(p, nil, now, TaskFacts{Done: true, Lang: "en"})
	if closed.EffectiveState != assistantwire.RolePipelineEffectiveStateClosed || closed.AttentionState != assistantwire.RolePipelineAttentionStateTerminal ||
		isTrue(closed.OwnerActionRequired) || isTrue(closed.VisibleInDock) || len(closed.SuggestedActions) != 0 {
		t.Fatalf("closed summary = %+v", closed)
	}
	waiting := SummaryWithFacts(p, nil, now, TaskFacts{Waiting: true, Lang: "en"})
	if waiting.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing || isTrue(waiting.OwnerActionRequired) || isTrue(waiting.VisibleInDock) ||
		waiting.Handler == nil || waiting.Handler.Kind != assistantwire.RolePipelineHandlerKindExternalWait {
		t.Fatalf("waiting summary = %+v handler=%+v", waiting, waiting.Handler)
	}
	// A normal pending_review names the task's real supervisor session.
	pending := testPipeline(t, 2)
	pending.State = assistantwire.RolePipelinePendingReview
	pending.Current = len(pending.Stages) - 1
	ps := SummaryWithFacts(pending, nil, now, TaskFacts{Lang: "en", SupervisorSession: "sup-normal"})
	if ps.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing || ps.Handler == nil ||
		ps.Handler.Kind != assistantwire.RolePipelineHandlerKindSupervisor || ps.Handler.SessionID != "sup-normal" ||
		!containsAction(ps.SuggestedActions, assistantwire.RolePipelineRecoveryActionSkipReview) {
		t.Fatalf("pending review summary = %+v handler=%+v", ps, ps.Handler)
	}
	// A pending handoff delivery only recommends actions recover accepts.
	p.Delivery = &assistantwire.RoleStageDelivery{Key: "handoff"}
	deliverySum := SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en", SupervisorSession: "sup1"})
	for _, action := range deliverySum.SuggestedActions {
		if err := recoveryActionAllowed(p, action, TaskFacts{Lang: "en", SupervisorSession: "sup1"}, "en"); err != nil {
			t.Fatalf("pending delivery suggests refused %s: %v", action, err)
		}
	}
	if containsAction(deliverySum.SuggestedActions, assistantwire.RolePipelineRecoveryActionRetryStage) {
		t.Fatalf("pending delivery suggested retry_stage: %v", deliverySum.SuggestedActions)
	}
}

func TestPublicFindingUsesOnlyLocalizedMessages(t *testing.T) {
	p := testPipeline(t, 2)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "The computer is offline."}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := SummaryOf(p); got.LastFinding == "" || got.LastFinding != got.HumanReason || strings.Contains(got.LastFinding, "offline") || !strings.Contains(got.TechnicalDetail, "The computer is offline.") {
		t.Fatalf("free-form blocker escaped the detail field: %+v", got)
	}
	p2 := testPipeline(t, 2)
	if _, err := Decide(p2, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "exec: /usr/local/bin/claude --dangerously-skip-permissions failed"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	sum := SummaryOf(p2)
	if sum.LastFinding == "" || strings.Contains(sum.LastFinding, "/usr/local") || strings.Contains(sum.LastFinding, "--") ||
		!strings.Contains(sum.TechnicalDetail, "/usr/local/bin/claude") {
		t.Fatalf("raw diagnostic projected: finding=%q detail=%q", sum.LastFinding, sum.TechnicalDetail)
	}
}

func TestRecoveryValidationMatrixAndLocalizedErrors(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.Revision = 4
	// Stale expected_revision is refused with the caller's language and errors.Is sentinel.
	_, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 3}, TaskFacts{Lang: "zh-Hans"}, now)
	if !errors.Is(err, ErrStaleRevision) || !strings.Contains(err.Error(), "流水线") || strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale revision err = %v", err)
	}
	blocked := Clone(p)
	blocked.State = assistantwire.RolePipelineNeedsUser
	res, err := ApplyRecovery(blocked, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 4}, TaskFacts{Lang: "en"}, now)
	if err != nil || !res.Changed || blocked.State != assistantwire.RolePipelineRunning || blocked.ReceiptNudge != nil {
		t.Fatalf("unblock = %+v %v doc=%+v", res, err, blocked)
	}
	// A real open decision is never cleared.
	withDecision := Clone(p)
	withDecision.State = assistantwire.RolePipelineNeedsUser
	for _, action := range []assistantwire.RolePipelineRecoveryAction{assistantwire.RolePipelineRecoveryActionRetryStage,
		assistantwire.RolePipelineRecoveryActionUnblock, assistantwire.RolePipelineRecoveryActionNudgeReceipt} {
		if _, err := ApplyRecovery(withDecision, assistantwire.RolePipelineRecoverRequest{Action: action}, TaskFacts{Lang: "en", DecisionOpen: true}, now); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s with open decision err = %v", action, err)
		}
	}
	// retry_start refuses an executing personal stage or active session, and a non-failed start.
	executing := stoppedStagePipeline(t, now)
	executing.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn"}
	if _, err := ApplyRecovery(executing, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStart}, TaskFacts{Lang: "en", StartFailed: true}, now); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("retry_start executing err = %v", err)
	}
	if executing.PersonalTurn == nil {
		t.Fatal("retry_start cleared the personal turn")
	}
	if _, err := ApplyRecovery(stoppedStagePipeline(t, now), assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStart}, TaskFacts{Lang: "en"}, now); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("retry_start without failed start err = %v", err)
	}
	activeSession := stoppedStagePipeline(t, now)
	if _, err := ApplyRecovery(activeSession, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStart}, TaskFacts{Lang: "en", StartFailed: true, SessionActive: true}, now); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("retry_start active session err = %v", err)
	}
	// retry_start on a genuinely failed task start is accepted and starts a new execution.
	start := stoppedStagePipeline(t, now)
	start.State = assistantwire.RolePipelineReady
	res, err = ApplyRecovery(start, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStart}, TaskFacts{Lang: "en", StartFailed: true, StartFailedAt: now}, now)
	if err != nil || !res.Changed || start.State != assistantwire.RolePipelineRunning || start.PersonalTurn != nil {
		t.Fatalf("retry_start = %+v %v doc=%+v", res, err, start)
	}
	// retry_stage on a parallel stage resets failed seats for a fresh round.
	par := parallelPipeline(t, 2, "@qa", "@sec")
	for i := range par.Stages[1].VerifySeats {
		par.Stages[1].VerifySeats[i].State = assistantwire.RolePipelineSeatStateFailed
	}
	par.Current = 1
	par.State = assistantwire.RolePipelineNeedsUser
	res, err = ApplyRecovery(par, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage}, TaskFacts{Lang: "en"}, now)
	if err != nil || !res.ParallelReset || par.State != assistantwire.RolePipelineRunning {
		t.Fatalf("parallel retry_stage = %+v %v doc=%+v", res, err, par)
	}
	for _, seat := range par.Stages[1].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
			t.Fatalf("parallel seat not reset: %+v", seat)
		}
	}
	// nudge_receipt without a bound session is refused before any mutation.
	unbound := testPipeline(t, 2)
	unbound.State = assistantwire.RolePipelineNeedsUser
	unbound.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	before := Clone(unbound)
	if _, err := ApplyRecovery(unbound, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionNudgeReceipt}, TaskFacts{Lang: "zh-Hans"}, now); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Agent 会话") {
		t.Fatalf("nudge without bound session err = %v", err)
	}
	if unbound.State != before.State || unbound.ReceiptNudge == nil || !reflect.DeepEqual(unbound.Attempts, before.Attempts) {
		t.Fatalf("nudge without bound session mutated doc: %+v", unbound)
	}
	// handoff_supervisor requires a real supervisor and records a pending handoff.
	hand := testPipeline(t, 2)
	if _, err := ApplyRecovery(hand, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor}, TaskFacts{Lang: "en"}, now); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("handoff without supervisor err = %v", err)
	}
	res, err = ApplyRecovery(hand, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, Note: "needs a human look"}, TaskFacts{Lang: "en", SupervisorSession: "sup1"}, now)
	if err != nil || !res.Changed || hand.Supervisor != "sup1" || hand.HandoffNote != "needs a human look" || !hand.HandoffNotifiedAt.IsZero() {
		t.Fatalf("handoff = %+v %v doc=%+v", res, err, hand)
	}
	// skip_review completes a passed pending review and closes an unpassed one honestly.
	pending := testPipeline(t, 2)
	pending.State = assistantwire.RolePipelinePendingReview
	pending.Current = 2
	res, err = ApplyRecovery(pending, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionSkipReview}, TaskFacts{Lang: "en"}, now)
	if err != nil || !res.Changed || pending.State != assistantwire.RolePipelineCancelled || pending.ClosedReason != assistantwire.RolePipelineClosedTaskAccepted {
		t.Fatalf("skip unpassed review = %+v %v doc=%+v", res, err, pending)
	}
	passed := testPipeline(t, 2)
	head := strings.Repeat("a", 40)
	progressToReview(t, passed, now)
	if _, err := Decide(passed, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass}, now); err != nil {
		t.Fatal(err)
	}
	res, err = ApplyRecovery(passed, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionSkipReview}, TaskFacts{Lang: "en"}, now)
	if err != nil || passed.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("skip passed review = %+v %v doc=%+v", res, err, passed)
	}
	// archive closes and hides, releasing seats; a second archive is a replay.
	arch := testPipeline(t, 2)
	arch.State = assistantwire.RolePipelineNeedsUser
	res, err = ApplyRecovery(arch, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive}, TaskFacts{Lang: "en"}, now)
	if err != nil || !res.ReleaseSeats || arch.ArchivedAt.IsZero() || arch.State != assistantwire.RolePipelineCancelled || arch.ClosedReason != assistantwire.RolePipelineClosedArchived {
		t.Fatalf("archive = %+v %v doc=%+v", res, err, arch)
	}
	sum := SummaryWithFacts(arch, nil, now, TaskFacts{Lang: "en"})
	if isTrue(sum.VisibleInDock) || sum.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("archived summary = %+v", sum)
	}
	res, err = ApplyRecovery(arch, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive}, TaskFacts{Lang: "en"}, now)
	if err != nil || !res.Replayed {
		t.Fatalf("archive replay = %+v %v", res, err)
	}
}

func TestRecoverIdempotencyIsFinalizedAfterSideEffect(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 0, IdempotencyKey: "k1"}
	fail := errors.New("dispatch unavailable")
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return fail })
	if _, replayed, err := Recover(ctx, h, "t1", in, now); !errors.Is(err, fail) || replayed {
		t.Fatalf("failed side effect = replayed %v err %v", replayed, err)
	}
	mid, _ := h.load()
	if len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.State != assistantwire.RolePipelineRunning {
		t.Fatalf("failed side effect doc = %+v ops=%+v", mid, mid.RecoveryOps)
	}
	// The same key resumes the pending side effect and only then reports replay.
	h.setSideEffect(nil)
	saved, replayed, err := Recover(ctx, h, "t1", in, now.Add(time.Second))
	if err != nil || saved == nil || len(saved.RecoveryOps) != 1 || saved.RecoveryOps[0].Pending {
		t.Fatalf("resume pending = saved %+v replayed %v err %v", saved, replayed, err)
	}
	redispatch, _, _, _, _ := h.counts()
	if redispatch != 2 {
		t.Fatalf("pending resume redispitch calls = %d, want 2", redispatch)
	}
	// A later replay applies nothing and returns the latest revision.
	latest, replayed, err := Recover(ctx, h, "t1", in, now.Add(2*time.Second))
	if err != nil || !replayed || latest.Revision != saved.Revision || h.redispatch != 2 {
		t.Fatalf("replay = %+v %v rev=%d redispatch=%d", latest, err, latest.Revision, h.redispatch)
	}
	if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive, IdempotencyKey: "k1"}, now); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("key reuse for another action err = %v", err)
	}
}

func TestRecoverConcurrentSameKeyReturnsReplayNotConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.rev, h.doc.Revision = 1, 1
	var wg sync.WaitGroup
	errs := make([]error, 8)
	replayed := make([]bool, 8)
	for i := range 8 {
		wg.Go(func() {
			_, replayed[i], errs[i] = Recover(ctx, h, "t1",
				assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 1, IdempotencyKey: "same"}, now)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d err = %v (replayed=%v)", i, err, replayed[i])
		}
	}
	final, _ := h.load()
	if len(final.RecoveryOps) != 1 || final.RecoveryOps[0].Pending || final.State != assistantwire.RolePipelineRunning {
		t.Fatalf("concurrent final doc = %+v ops=%+v", final, final.RecoveryOps)
	}
	// A different key with the same old revision is a stale revision conflict.
	if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive, ExpectedRevision: 1, IdempotencyKey: "other"}, now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale concurrent key err = %v", err)
	}
}

func TestRecoverRetryStageKeepsBindingAndActuallyRedispatches(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	saved, replayed, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "retry"}, now)
	if err != nil || replayed || saved.State != assistantwire.RolePipelineRunning || len(saved.StageSessions) == 0 {
		t.Fatalf("retry_stage = %+v replayed %v err %v", saved, replayed, err)
	}
	if redispatch, _, _, _, _ := h.counts(); redispatch != 1 {
		t.Fatalf("retry_stage did not redispatch: %d", redispatch)
	}
	// retry_start only retries the start when the task really failed.
	p2 := stoppedStagePipeline(t, now)
	p2.State = assistantwire.RolePipelineReady
	h2 := &recoveryFixture{testCASStore: newTestCASStore(p2), lang: "en", facts: TaskFacts{Lang: "en", StartFailed: true, StartFailedAt: now}, retryStarted: true}
	if _, _, err := Recover(ctx, h2, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStart, IdempotencyKey: "start"}, now); err != nil {
		t.Fatalf("retry_start err = %v", err)
	}
	if _, _, _, _, retry := h2.counts(); retry != 1 {
		t.Fatalf("retry_start calls = %d", retry)
	}
}

func TestRecoverHandoffAndSkipReviewFinalizeSideEffects(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en", SupervisorSession: "sup1"}, supervisor: "sup1"}
	saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "hand"}, now)
	if err != nil || saved == nil || !saved.HandedOffToSupervisor || saved.Supervisor != "sup1" || saved.HandoffNotifiedAt.IsZero() {
		t.Fatalf("handoff = %+v err %v", saved, err)
	}
	if _, _, notify, _, _ := h.counts(); notify != 1 {
		t.Fatalf("handoff notify calls = %d", notify)
	}
	// Replay never re-notifies.
	if _, replayed, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "hand"}, now); err != nil || !replayed {
		t.Fatalf("handoff replay = %v %v", replayed, err)
	}
	if _, _, notify, _, _ := h.counts(); notify != 1 {
		t.Fatalf("handoff replay notified again: %d", notify)
	}
	// skip_review runs the ledger hook after the pipeline commit.
	p2 := testPipeline(t, 2)
	head := strings.Repeat("a", 40)
	progressToReview(t, p2, now)
	if _, err := Decide(p2, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass}, now); err != nil {
		t.Fatal(err)
	}
	h2 := &recoveryFixture{testCASStore: newTestCASStore(p2), lang: "en", facts: TaskFacts{Lang: "en"}}
	if saved, _, err := Recover(ctx, h2, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionSkipReview, IdempotencyKey: "skip"}, now); err != nil || saved.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("skip_review = %+v err %v", saved, err)
	}
	if _, _, _, skip, _ := h2.counts(); skip != 1 {
		t.Fatalf("skip_review hook calls = %d", skip)
	}
}

func TestResumeStageGuardsRealDecisionsAndWrongSessions(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	blocked := func() *assistantwire.RolePipeline {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
		return p
	}
	working := []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}
	// A real open owner decision is never cleared by a working event.
	h := &resumeFixture{testCASStore: newTestCASStore(blocked())}
	if ResumeStageRequest(ctx, h, "t1", TaskFacts{DecisionOpen: true, Lang: "en"}, working, ResumeOnWorking(), now) {
		t.Fatal("working event cleared an open decision")
	}
	if got, _ := h.load(); got.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("doc changed with open decision: %+v", got)
	}
	// Follow-ups held ("not what I asked") likewise stay blocked.
	h = &resumeFixture{testCASStore: newTestCASStore(blocked())}
	if ResumeStageRequest(ctx, h, "t1", TaskFacts{OwnerHeld: true}, working, ResumeOnWorking(), now) {
		t.Fatal("working event cleared held follow-ups")
	}
	// An unrelated working session is not the current bound stage session.
	h = &resumeFixture{testCASStore: newTestCASStore(blocked())}
	other := []proto.Session{{MachineID: "box", SessionID: "someone-else", State: proto.StateWorking}}
	if ResumeStageRequest(ctx, h, "t1", TaskFacts{}, other, ResumeOnWorking(), now) {
		t.Fatal("unrelated working session resumed the stage")
	}
	// The bound current-stage session working clears stale blocked without re-sending a duplicate prompt.
	h = &resumeFixture{testCASStore: newTestCASStore(blocked())}
	if !ResumeStageRequest(ctx, h, "t1", TaskFacts{}, working, ResumeOnWorking(), now) {
		t.Fatal("bound working session did not resume")
	}
	got, _ := h.load()
	if got.State != assistantwire.RolePipelineRunning || got.ReceiptNudge == nil || got.ReceiptNudge.Escalated ||
		got.ReceiptNudge.Count != 2 || h.redispatch != 0 {
		t.Fatalf("worked resume = %+v redispatch=%d", got, h.redispatch)
	}
	// Answering a decision clears the stale block and redispatches when the session is not working.
	h = &resumeFixture{testCASStore: newTestCASStore(blocked())}
	idle := []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateIdle}}
	if !ResumeStageRequest(ctx, h, "t1", TaskFacts{}, idle, ResumeOnDecision(), now) {
		t.Fatal("answered decision did not resume")
	}
	if h.redispatch != 1 {
		t.Fatalf("answered decision did not redispatch: %d", h.redispatch)
	}
	// Terminal or failed-start tasks never auto-resume.
	h = &resumeFixture{testCASStore: newTestCASStore(blocked())}
	if ResumeStageRequest(ctx, h, "t1", TaskFacts{Done: true}, working, ResumeOnWorking(), now) {
		t.Fatal("closed task auto-resumed")
	}
}

func TestPrepareHotSwapOnlyCurrentStageClearsBlock(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true}
	p.HandedOffToSupervisor, p.Supervisor, p.HandoffNotifiedAt = true, "sup1", now
	// Swapping a future stage leaves the current block, reminder and handoff untouched.
	idx, from, changed, err := PrepareHotSwap(p, assistantwire.RolePipelineHotSwapRequest{StageIndex: 2, Role: "@codeinsight"}, rulesTestRoles(), now)
	if err != nil || !changed || idx != 2 || from != "@review" || p.State != assistantwire.RolePipelineNeedsUser ||
		p.ReceiptNudge == nil || !p.HandedOffToSupervisor || p.Supervisor != "sup1" || p.HandoffNotifiedAt.IsZero() {
		t.Fatalf("future-stage hot-swap touched current state: idx=%d from=%s changed=%v err=%v doc=%+v", idx, from, changed, err, p)
	}
	// Swapping the current stage resumes and clears the block/reminder/handoff.
	idx, from, changed, err = PrepareHotSwap(p, assistantwire.RolePipelineHotSwapRequest{Role: "@review"}, rulesTestRoles(), now)
	if err != nil || !changed || idx != 0 || from != "@codeinsight" || p.State != assistantwire.RolePipelineRunning ||
		p.ReceiptNudge != nil || p.HandedOffToSupervisor || !p.HandoffNotifiedAt.IsZero() {
		t.Fatalf("current hot-swap = idx %d from %s changed %v err %v doc=%+v", idx, from, changed, err, p)
	}
}

func TestBookCacheMonotonicAndParallelStartKey(t *testing.T) {
	var b Book
	now := time.Now()
	p := &assistantwire.RolePipeline{TodoID: "task", CreatedAt: now, Revision: 7}
	b.SetCached("task", p)
	p.Revision = 6
	b.SetCached("task", p)
	if got := b.Cached("task"); got.Revision != 7 {
		t.Fatalf("late revision replaced cache: %d", got.Revision)
	}
	old := Clone(p)
	p.CreatedAt = p.CreatedAt.Add(time.Second)
	p.Revision = 1
	b.SetCached("task", p)
	b.SetCached("task", old)
	if got := b.Cached("task"); !got.CreatedAt.Equal(p.CreatedAt) || got.Revision != 1 {
		t.Fatalf("old document replaced new: %+v", got)
	}
	k1 := parallelStart{TodoID: "t", CreatedAt: now, Stage: 1, Round: 0}
	k2 := parallelStart{TodoID: "t", CreatedAt: now, Stage: 1, Round: 1}
	if !b.tryStart(k1) || b.tryStart(k1) || !b.tryStart(k2) {
		t.Fatal("parallel start deduplication is not scoped by stage/round")
	}
	b.endStart(k1)
	if !b.tryStart(k1) {
		t.Fatal("ended start slot was not released")
	}
}

func TestTaskLifecycleEventsConvergePipelineDocument(t *testing.T) {
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true}
	p.HandedOffToSupervisor, p.Supervisor, p.HandoffNotifiedAt = true, "sup1", now
	p.Delivery = &assistantwire.RoleStageDelivery{Key: "k"}
	res := SyncTaskReviewDetailed(p, TaskReviewStartFailed, "", now)
	if !res.Changed || p.State != assistantwire.RolePipelineRunning || p.Delivery != nil || p.ReceiptNudge != nil || p.HandedOffToSupervisor || !p.HandoffNotifiedAt.IsZero() {
		t.Fatalf("start_failed convergence = %+v doc=%+v", res, p)
	}
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true}
	p.HandedOffToSupervisor = true
	res = SyncTaskReviewDetailed(p, TaskReviewReopened, "", now)
	if !res.Changed || !res.Dispatch || p.State != assistantwire.RolePipelineRunning || p.ReceiptNudge != nil || p.HandedOffToSupervisor {
		t.Fatalf("reopened convergence = %+v doc=%+v", res, p)
	}
	p.State = assistantwire.RolePipelineCompleted
	res = SyncTaskReviewDetailed(p, TaskReviewReopened, "", now)
	if !res.Changed || p.State != assistantwire.RolePipelineRunning || p.ClosedReason != "" {
		t.Fatalf("reopened completed pipeline = %+v doc=%+v", res, p)
	}
	res = SyncTaskReviewDetailed(p, TaskReviewCompleted, "", now)
	if !res.Changed || p.State != assistantwire.RolePipelineCancelled || p.ClosedReason != assistantwire.RolePipelineClosedTaskCompleted {
		t.Fatalf("task_completed = %+v doc=%+v", res, p)
	}
	p = testPipeline(t, 2)
	res = SyncTaskReviewDetailed(p, TaskReviewSuperseded, "", now)
	if !res.Changed || p.State != assistantwire.RolePipelineCancelled || p.ClosedReason != assistantwire.RolePipelineClosedTaskSuperseded {
		t.Fatalf("task_superseded = %+v doc=%+v", res, p)
	}
}

func TestSummaryExplicitlyEncodesFalseAttentionFlags(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineCancelled
	p.ClosedReason = assistantwire.RolePipelineClosedTaskCancelled
	raw, err := json.Marshal(SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"visible_in_dock":false`) || !strings.Contains(string(raw), `"owner_action_required":false`) {
		t.Fatalf("false attention flags were omitted: %s", raw)
	}
	var old assistantwire.RolePipelineSummary
	if err := json.Unmarshal([]byte(`{"state":"running","current":0,"total":1,"rework_rounds":0,"max_rework_rounds":0,"stages":[],"updated_at":"2026-01-01T00:00:00Z"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.VisibleInDock != nil || old.OwnerActionRequired != nil {
		t.Fatalf("an older manager's omitted flags decodable as nil: %+v", old)
	}
}

func TestBoundaryFailureSequenceRegression(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	// 1. A stopped stage without a receipt fails its first reminder, backs off, retries the same key and later
	// escalates only after the quiet period.
	p := stoppedStagePipeline(t, now)
	heal := &selfHealHost{testCASStore: newTestCASStore(p), sessions: idleSession(), known: true}
	heal.setFailSend(true)
	if err := SelfHealReceiptMissing(ctx, heal, p, now); err != nil {
		t.Fatal(err)
	}
	failed, _ := heal.load()
	if failed.ReceiptNudge == nil || failed.ReceiptNudge.Attempts != 0 || failed.ReceiptNudge.Count != 0 || failed.ReceiptNudge.DeferredChecks != 1 || !failed.ReceiptNudge.SentAt.IsZero() {
		t.Fatalf("failed reminder = %+v", failed.ReceiptNudge)
	}
	if err := SelfHealReceiptMissing(ctx, heal, failed, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if early, _ := heal.load(); early.ReceiptNudge.Attempts != 0 || !early.ReceiptNudge.SentAt.IsZero() || heal.sendCount() != 0 {
		t.Fatalf("early retry ignored backoff: %+v sends=%d", early.ReceiptNudge, heal.sendCount())
	}
	heal.setFailSend(false)
	if err := SelfHealReceiptMissing(ctx, heal, failed, failed.ReceiptNudge.NextAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	sent, _ := heal.load()
	if sent.ReceiptNudge.Attempts != 1 || sent.ReceiptNudge.Count != 1 || sent.ReceiptNudge.SentAt.IsZero() || heal.sendCount() != 1 || sent.ReceiptNudge.LastKey != failed.ReceiptNudge.LastKey {
		t.Fatalf("retry after backoff = %+v sends=%d", sent.ReceiptNudge, heal.sendCount())
	}
	if err := SelfHealReceiptMissing(ctx, heal, sent, sent.ReceiptNudge.NextAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	second, _ := heal.load()
	if second.ReceiptNudge.Count != 2 || heal.sendCount() != 2 {
		t.Fatalf("second reminder = %+v sends=%d", second.ReceiptNudge, heal.sendCount())
	}
	if err := SelfHealReceiptMissing(ctx, heal, second, second.ReceiptNudge.NextAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	escalated, _ := heal.load()
	if escalated.State != assistantwire.RolePipelineNeedsUser || escalated.ReceiptNudge == nil || !escalated.ReceiptNudge.Escalated {
		t.Fatalf("escalation = %+v nudge=%+v", escalated, escalated.ReceiptNudge)
	}
	// 2. A real owner decision is never cleared by the working event or decision-answer path.
	blocked := stoppedStagePipeline(t, now)
	blocked.State = assistantwire.RolePipelineNeedsUser
	resume := &resumeFixture{testCASStore: newTestCASStore(blocked)}
	if ResumeStageRequest(ctx, resume, "t1", TaskFacts{DecisionOpen: true}, idleSession(), ResumeOnDecision(), now) {
		t.Fatal("decision guard let resume through")
	}
	if got, _ := resume.load(); got.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("real decision cleared: %+v", got)
	}
	// 3. A recovery whose dispatch fails stays pending (never replay 200); the same key completes it once and replays
	// only after the side effect succeeds.
	rec := &recoveryFixture{testCASStore: newTestCASStore(blocked), lang: "zh-Hans", facts: TaskFacts{Lang: "zh-Hans"}}
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 1, IdempotencyKey: "seq"}
	rec.rev, rec.doc.Revision = 1, 1
	rec.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return errors.New("offline") })
	if _, replayed, err := Recover(ctx, rec, "t1", in, now); err == nil || replayed {
		t.Fatalf("failed side effect = replayed %v err %v", replayed, err)
	}
	rec.setSideEffect(nil)
	done, replayed, err := Recover(ctx, rec, "t1", in, now.Add(time.Second))
	if err != nil || !replayed || done == nil || done.State != assistantwire.RolePipelineRunning || len(done.RecoveryOps) != 1 || done.RecoveryOps[0].Pending {
		t.Fatalf("pending completion = %+v replayed=%v err=%v", done, replayed, err)
	}
	if replay, replayed, err := Recover(ctx, rec, "t1", in, now.Add(2*time.Second)); err != nil || !replayed || replay.Revision != done.Revision {
		t.Fatalf("final replay = %+v replayed=%v err=%v", replay, replayed, err)
	}
}

func isTrue(b *bool) bool { return b != nil && *b }

func containsAction(list []assistantwire.RolePipelineRecoveryAction, want assistantwire.RolePipelineRecoveryAction) bool {
	for _, a := range list {
		if a == want {
			return true
		}
	}
	return false
}
