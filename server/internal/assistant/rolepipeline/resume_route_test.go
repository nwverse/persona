package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type resumeRouteFixture struct {
	*testCASStore
	mu             sync.Mutex
	facts          TaskFacts
	factsSeq       []TaskFacts
	sends          []map[string]any
	sendResult     proto.SessionSendReceipt
	sendErr        error
	sendUnknown    bool
	releasedSeats  []assistantwire.RolePipelineVerifySeat
	failRelease    atomic.Bool
	onFirstSave    func()
	firstSaveFired bool
}

func (f *resumeRouteFixture) nextFacts() TaskFacts {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.factsSeq) > 0 {
		out := f.factsSeq[0]
		f.factsSeq = f.factsSeq[1:]
		return out
	}
	return f.facts
}

func (f *resumeRouteFixture) host(t *testing.T, mux *http.ServeMux, boundMachine, boundSession string) *routeHostAdapter {
	t.Helper()
	h := NewRouteHost()
	h.HandleTodoAndTaskFn = func(todoRoute, taskRoute string, fn http.HandlerFunc) {
		mux.HandleFunc(todoRoute, fn)
		mux.HandleFunc(taskRoute, fn)
	}
	h.HandleFn = func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }
	h.FullRoleFn = func(*http.Request) bool { return true }
	h.EnabledFn = func(context.Context) bool { return true }
	h.EnsureTodosLoadedFn = func(context.Context) error { return nil }
	h.TodoOpenFn = func(context.Context, string) bool { return true }
	h.LangFn = func(context.Context) string { return "en" }
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return f.load() }
	h.SaveFn = func(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		f.mu.Lock()
		hook := f.onFirstSave
		fire := hook != nil && !f.firstSaveFired
		if fire {
			f.firstSaveFired = true
		}
		f.mu.Unlock()
		if fire {
			hook()
		}
		return f.save(p, expected, now)
	}
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return f.nextFacts() }
	h.ProjectFn = func(_ context.Context, _ string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary {
		return SummaryWithFacts(p, nil, now, TaskFacts{Lang: "en"})
	}
	h.ReleaseSeatsFn = func(_ context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
		if f.failRelease.CompareAndSwap(true, false) {
			return errors.New("transient seat release error")
		}
		f.mu.Lock()
		f.releasedSeats = append(f.releasedSeats, seats...)
		f.mu.Unlock()
		return nil
	}
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn = h.LoadFn
	mh.LoadReadOnlyFn = h.LoadFn
	mh.SaveFn = h.SaveFn
	mh.LogfFn = t.Logf
	mh.TitleFn = func(string) string { return "Resume test task" }
	mh.NotesFn = func(string) string { return "" }
	mh.LangFn = h.LangFn
	mh.AgentFn = func(string) (string, string, string, string, bool) {
		if boundMachine == "" || boundSession == "" {
			return "", "", "", "", false
		}
		return boundMachine, boundSession, "claude", "/repo", true
	}
	mh.UnknownFn = func(err error) bool { return err != nil && f.sendUnknown }
	mh.ParallelDispatchFn = func(context.Context, string, *assistantwire.RolePipeline) {}
	mh.DeliveryFn = func(string) DeliveryHost {
		return &resumeDeliveryHost{fix: f}
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, key string, now time.Time) error {
		return RedispatchStageWithKey(ctx, mh, id, p, key, now)
	}
	RegisterRoutes(h, func(s string) string { return s })
	return h
}

type resumeDeliveryHost struct {
	fix           *resumeRouteFixture
	targetOwnedFn func(machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (bool, bool)
	targetLinkFn  func(machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (time.Time, bool, bool)
	atomicSaveFn  func(ctx context.Context, p *assistantwire.RolePipeline, expected int64,
		machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID,
		linkedAt, now time.Time) (*assistantwire.RolePipeline, error)
}

func (d *resumeDeliveryHost) TargetSessionLinked(_ context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (bool, bool) {
	if d.targetOwnedFn != nil {
		return d.targetOwnedFn(machine, session)
	}
	return true, true
}
func (d *resumeDeliveryHost) TargetSessionLink(_ context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (time.Time, bool, bool) {
	if d.targetLinkFn != nil {
		return d.targetLinkFn(machine, session)
	}
	if d.targetOwnedFn != nil {
		owned, known := d.targetOwnedFn(machine, session)
		return time.Time{}, owned, known
	}
	return time.Time{}, true, true
}
func (d *resumeDeliveryHost) SaveIfTargetLinked(ctx context.Context, p *assistantwire.RolePipeline, expected int64,
	machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID,
	linkedAt, now time.Time) (*assistantwire.RolePipeline, error) {
	if d.atomicSaveFn != nil {
		return d.atomicSaveFn(ctx, p, expected, machine, session, linkedAt, now)
	}
	if d.targetLinkFn != nil {
		at, owned, known := d.targetLinkFn(machine, session)
		if !known || !owned || !linkedAt.IsZero() && !SameLinkTime(at, linkedAt) {
			return nil, ErrTargetSessionNotLinked
		}
	} else if d.targetOwnedFn != nil {
		if owned, known := d.targetOwnedFn(machine, session); !known || !owned {
			return nil, ErrTargetSessionNotLinked
		}
	}
	return d.fix.save(p, expected, now)
}

func (d *resumeDeliveryHost) On(context.Context) bool { return true }
func (d *resumeDeliveryHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return d.fix.load()
}
func (d *resumeDeliveryHost) Save(_ context.Context, p *assistantwire.RolePipeline, rev int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return d.fix.save(p, rev, now)
}
func (d *resumeDeliveryHost) Call(_ context.Context, _ string, _ string, params, out any) error {
	raw, _ := json.Marshal(params)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	d.fix.mu.Lock()
	d.fix.sends = append(d.fix.sends, m)
	res, err := d.fix.sendResult, d.fix.sendErr
	d.fix.mu.Unlock()
	if out != nil {
		b, _ := json.Marshal(res)
		_ = json.Unmarshal(b, out)
	}
	return err
}
func (d *resumeDeliveryHost) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (d *resumeDeliveryHost) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
}
func (d *resumeDeliveryHost) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (d *resumeDeliveryHost) TaskFactsFor(context.Context) TaskFacts { return d.fix.nextFacts() }
func (d *resumeDeliveryHost) Logf(string, ...any)                    {}
func (d *resumeDeliveryHost) Producer(_ context.Context, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return StageSessionFor(p, 0)
}
func (d *resumeDeliveryHost) StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error) {
	return proto.Session{}, nil
}
func (d *resumeDeliveryHost) LinkSeat(context.Context, assistantwire.RolePipelineStageSession, func(*assistantwire.RolePipeline) bool) error {
	return nil
}
func (d *resumeDeliveryHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return nil
}
func (d *resumeDeliveryHost) ReleaseProducers(context.Context) error { return nil }
func (d *resumeDeliveryHost) NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) {
}

// P1-5: Both /todos and /tasks resume aliases on a bound stage whose receipt nudges were exhausted
// must clear the escalation, persist a durable dispatch obligation with a stable key, actually send once,
// confirm delivery, and allow subsequent receipt nudges again.
func TestResumeAliasesDispatchEscalatedBoundStageAndClearEscalation(t *testing.T) {
	for _, path := range []string{"/api/v1/todos/t1/pipeline/resume", "/api/v1/tasks/t1/pipeline/resume"} {
		t.Run(path, func(t *testing.T) {
			now := time.Now().UTC()
			p := testPipeline(t, 2)
			p.Current = 0
			p.State = assistantwire.RolePipelineNeedsUser
			p.BlockedAt = now.Add(-time.Minute)
			BindStageSession(p, assistantwire.RolePipelineStageSession{
				StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo",
			}, now.Add(-2*time.Minute))
			p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
				StageIndex: 0, Round: 1, MachineID: "box", SessionID: "dev-1",
				Count: ReceiptNudgeMax, Max: ReceiptNudgeMax, Escalated: true, EscalatedAt: p.BlockedAt,
				PriorState: assistantwire.RolePipelineRunning,
			}
			fix := &resumeRouteFixture{
				testCASStore: newTestCASStore(p),
				facts:        TaskFacts{Lang: "en"},
				sendResult:   proto.SessionSendReceipt{OK: true},
			}
			mux := http.NewServeMux()
			fix.host(t, mux, "box", "dev-1")

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w.Code != http.StatusOK {
				t.Fatalf("POST %s status=%d body=%s", path, w.Code, w.Body.String())
			}
			if len(fix.sends) != 1 {
				t.Fatalf("POST %s dispatches=%d, want 1", path, len(fix.sends))
			}
			got, _ := fix.load()
			if got.State != assistantwire.RolePipelineRunning || got.ReceiptNudge != nil || got.Delivery != nil {
				t.Fatalf("resumed bound stage state=%s nudge=%+v delivery=%+v", got.State, got.ReceiptNudge, got.Delivery)
			}
			if len(got.RecoveryOps) != 1 || got.RecoveryOps[0].Pending || got.RecoveryOps[0].Stale ||
				got.RecoveryOps[0].DeliveredAt.IsZero() || got.RecoveryOps[0].DeliveredSession != "dev-1" {
				t.Fatalf("durable dispatch obligation not settled on confirmed send: %+v", got.RecoveryOps)
			}
			if key, _ := fix.sends[0]["client_msg_id"].(string); key != got.RecoveryOps[0].EffectKey {
				t.Fatalf("send client_msg_id=%q != op.EffectKey=%q", key, got.RecoveryOps[0].EffectKey)
			}
			// Subsequent automatic receipt nudges are no longer blocked by the old escalation.
			ss, ok := StageSessionFor(got, 0)
			if !ok {
				t.Fatal("missing bound stage session")
			}
			act, changed := planReceiptNudge(Clone(got), ss, now.Add(time.Minute))
			if !changed || !act.send {
				t.Fatalf("cleared escalation still blocked future planReceiptNudge: act=%+v changed=%v", act, changed)
			}
		})
	}

	// Unconfirmed (unknown) send must never return 200 OK; the durable pending obligation stays open for reconciliation.
	t.Run("unconfirmed-send-never-returns-ok", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo",
		}, now)
		fix := &resumeRouteFixture{
			testCASStore: newTestCASStore(p),
			facts:        TaskFacts{Lang: "en"},
			sendErr:      errors.New("connection dropped"),
			sendUnknown:  true,
		}
		mux := http.NewServeMux()
		fix.host(t, mux, "box", "dev-1")

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code == http.StatusOK {
			t.Fatalf("unconfirmed send must not return HTTP 200: %s", w.Body.String())
		}
		got, _ := fix.load()
		if got.Delivery == nil || len(got.RecoveryOps) != 1 || !got.RecoveryOps[0].Pending || string(got.Delivery.Key) != got.RecoveryOps[0].EffectKey {
			t.Fatalf("unconfirmed send lost durable pending claim: delivery=%+v ops=%+v", got.Delivery, got.RecoveryOps)
		}
	})
}

// P1-6: Resume pins first document/round/blocked instance across CAS retries, refuses TaskFacts gates on both aliases,
// and background personal Agent turns cannot bypass Waiting, DecisionOpen, or ReadFailed.
func TestResumePinsSnapshotAndEnforcesTaskFactsGates(t *testing.T) {
	t.Run("cas-loser-cannot-mutate-replacement-doc", func(t *testing.T) {
		now := time.Now().UTC()
		docA := testPipeline(t, 2)
		docA.State, docA.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		BindStageSession(docA, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "dev-1"}, now)
		docB := testPipeline(t, 2)
		docB.CreatedAt = docA.CreatedAt.Add(time.Minute)
		docB.State, docB.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(time.Minute)
		BindStageSession(docB, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "dev-2"}, now.Add(time.Minute))

		fix := &resumeRouteFixture{
			testCASStore: newTestCASStore(docA),
			facts:        TaskFacts{Lang: "en"},
			sendResult:   proto.SessionSendReceipt{OK: true},
		}
		fix.onFirstSave = func() {
			// Replace docA with docB right before docA's CAS save executes.
			fix.testCASStore.mu.Lock()
			fix.testCASStore.rev++
			docB.Revision = fix.testCASStore.rev
			fix.testCASStore.doc = *Clone(docB)
			fix.testCASStore.mu.Unlock()
		}
		mux := http.NewServeMux()
		fix.host(t, mux, "box", "dev-2")

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code != http.StatusConflict {
			t.Fatalf("CAS replacement race status=%d body=%s, want 409", w.Code, w.Body.String())
		}
		got, _ := fix.load()
		if !got.CreatedAt.Equal(docB.CreatedAt) || got.State != assistantwire.RolePipelineNeedsUser || got.Revision != docB.Revision || len(fix.sends) != 0 {
			t.Fatalf("CAS loser mutated replacement doc: got=%+v sends=%d", got, len(fix.sends))
		}
	})

	for _, tc := range []struct {
		name  string
		facts TaskFacts
		code  int
	}{
		{"read-failed", TaskFacts{ReadFailed: true}, http.StatusServiceUnavailable},
		{"waiting", TaskFacts{Waiting: true}, http.StatusConflict},
		{"decision-open", TaskFacts{DecisionOpen: true}, http.StatusConflict},
		{"owner-held", TaskFacts{OwnerHeld: true}, http.StatusConflict},
		{"done", TaskFacts{Done: true}, http.StatusConflict},
	} {
		for _, path := range []string{"/api/v1/todos/t1/pipeline/resume", "/api/v1/tasks/t1/pipeline/resume"} {
			t.Run("gate-"+tc.name+"-"+path, func(t *testing.T) {
				now := time.Now().UTC()
				p := testPipeline(t, 2)
				p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
				fix := &resumeRouteFixture{testCASStore: newTestCASStore(p), facts: tc.facts}
				mux := http.NewServeMux()
				fix.host(t, mux, "box", "dev-1")

				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
				if w.Code != tc.code {
					t.Fatalf("gate %s on %s status=%d want=%d body=%s", tc.name, path, w.Code, tc.code, w.Body.String())
				}
				got, _ := fix.load()
				if got.State != assistantwire.RolePipelineNeedsUser || got.Revision != 0 || len(fix.sends) != 0 {
					t.Fatalf("gated resume mutated pipeline or sent: rev=%d state=%s sends=%d", got.Revision, got.State, len(fix.sends))
				}
			})
		}
	}
}

type personalGateHost struct {
	*testCASStore
	mu          sync.Mutex
	facts       TaskFacts
	onResolve   func()
	onTaskFacts func()
	onSend      func()
	saveFn      func(*assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
	sendCount   atomic.Int32
	resolveDone chan struct{}
}

func (h *personalGateHost) ConnectorTool(string) bool { return true }
func (h *personalGateHost) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	if h.onResolve != nil {
		h.onResolve()
	}
	return proto.TextResult(`{"accounts":[{"account_id":"b","status":"active","assistant_control":"follow","sessions":[{"session_key":"check","can_send":true,"follow_lease":{"status":"active","remaining_turns":2,"allow_background":true}}]}]}`, false), true
}
func (h *personalGateHost) On(context.Context) bool { return true }
func (h *personalGateHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *personalGateHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	h.mu.Lock()
	fn := h.saveFn
	h.mu.Unlock()
	if fn != nil {
		return fn(p, expected, now)
	}
	return h.save(p, expected, now)
}
func (h *personalGateHost) Title() string                                               { return "Personal task" }
func (h *personalGateHost) Message(context.Context, *assistantwire.RolePipeline) string { return "go" }
func (h *personalGateHost) Send(context.Context, string, json.RawMessage, string) (proto.ToolResult, bool) {
	h.sendCount.Add(1)
	if h.onSend != nil {
		h.onSend()
	}
	return proto.TextResult(`{"session_key":"check"}`, false), true
}
func (h *personalGateHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}
func (h *personalGateHost) Logf(string, ...any) {}
func (h *personalGateHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return nil
}
func (h *personalGateHost) TaskFactsFor(context.Context) TaskFacts {
	if h.onTaskFacts != nil {
		h.onTaskFacts()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}

func TestBackgroundPersonalAgentRespectsTaskWaitAndOpenDecision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts TaskFacts
	}{
		{"waiting", TaskFacts{Waiting: true}},
		{"decision-open", TaskFacts{DecisionOpen: true}},
		{"read-failed", TaskFacts{ReadFailed: true}},
	} {
		t.Run("claim-blocked-"+tc.name, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
			h := &personalGateHost{testCASStore: newTestCASStore(p), facts: tc.facts}
			if _, err := ClaimTurn(t.Context(), h, p, "", "turn-1", time.Now().UTC()); err == nil {
				t.Fatalf("ClaimTurn bypassed %s gate", tc.name)
			}
			if h.sendCount.Load() != 0 {
				t.Fatalf("blocked ClaimTurn sent %d times", h.sendCount.Load())
			}
		})
		t.Run("sendTurn-race-blocked-"+tc.name, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
			p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn-race", StartedAt: time.Now().UTC()}
			h := &personalGateHost{testCASStore: newTestCASStore(p)}
			h.onResolve = func() {
				h.mu.Lock()
				h.facts = tc.facts
				h.mu.Unlock()
			}
			sendTurn(t.Context(), h, Clone(p), "")
			if h.sendCount.Load() != 0 {
				t.Fatalf("sendTurn bypassed %s gate after resolve: sends=%d", tc.name, h.sendCount.Load())
			}
			got, _ := h.load()
			if got.PersonalTurn != nil {
				t.Fatalf("blocked sendTurn did not clear unclaimed PersonalTurn: %+v", got.PersonalTurn)
			}
		})
	}
}

// P1-7: Resuming a blocked parallel verification stage retains exact original seat credentials (StartedAt + role-seat)
// atomically, retries failed releases, and never unlinks a later manual association on the same (machine, session).
func TestResumeParallelRetainsSeatCredentialsAndNeverUnlinksManualRebind(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	origStartedAt := now.Add(-5 * time.Minute)
	manualLinkedAt := now.Add(-1 * time.Minute)

	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-2*time.Minute)
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo"}, origStartedAt)
	p.Stages[1].VerifySeats[0] = assistantwire.RolePipelineVerifySeat{
		Role: "@qa", State: assistantwire.RolePipelineSeatStateFailed,
		MachineID: "box", SessionID: "shared-sess", StartedAt: origStartedAt,
	}
	p.Stages[1].VerifySeats[1] = assistantwire.RolePipelineVerifySeat{
		Role: "@sec", State: assistantwire.RolePipelineSeatStatePassed,
		MachineID: "box", SessionID: "sec-sess", StartedAt: origStartedAt,
	}

	// Track live task links enforcing the exact same credential fence as Service.releaseRoleStageAgent.
	type liveLink struct {
		machine, session, source string
		linkedAt                 time.Time
		active                   bool
	}
	links := []liveLink{
		{machine: "box", session: "shared-sess", source: "manual", linkedAt: manualLinkedAt, active: true},
		{machine: "box", session: "sec-sess", source: "role-seat", linkedAt: origStartedAt, active: true},
	}
	var manualUnlinks, seatUnlinks int

	fix := &resumeRouteFixture{
		testCASStore: newTestCASStore(p),
		facts:        TaskFacts{Lang: "en"},
	}
	fix.failRelease.Store(true) // First release attempt fails; credentials must stay persisted for retry.
	mux := http.NewServeMux()
	h := fix.host(t, mux, "box", "dev-1")
	h.ReleaseSeatsFn = func(_ context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
		if fix.failRelease.CompareAndSwap(true, false) {
			return errors.New("transient unlink failure")
		}
		for _, seat := range seats {
			for i := range links {
				if links[i].active && links[i].machine == string(seat.MachineID) && links[i].session == string(seat.SessionID) {
					if links[i].source == "role-seat" && SameLinkTime(links[i].linkedAt, seat.StartedAt) {
						links[i].active = false
						seatUnlinks++
					} else if links[i].source == "manual" && SameLinkTime(links[i].linkedAt, seat.StartedAt) {
						links[i].active = false
						manualUnlinks++
					}
				}
			}
		}
		fix.mu.Lock()
		fix.releasedSeats = append(fix.releasedSeats, seats...)
		fix.mu.Unlock()
		return nil
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/resume", strings.NewReader(`{}`)))
	if w.Code == http.StatusOK {
		t.Fatalf("resume succeeded despite failed seat release: %s", w.Body.String())
	}
	mid, _ := fix.load()
	if len(mid.RetiredSeats) != 2 || !mid.RetiredSeats[0].StartedAt.Equal(origStartedAt) || mid.RetiredSeats[0].SessionID != "shared-sess" {
		t.Fatalf("retired seat credentials not persisted across release failure: %+v", mid.RetiredSeats)
	}
	if !HasPendingRecovery(mid) {
		t.Fatal("failed seat release dropped from HasPendingRecovery")
	}

	// Retry via ReconcileRecovery: releases original role-seat, preserves newer manual link on shared-sess, and completes resume.
	if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
		t.Fatalf("ReconcileRecovery failed: %v", err)
	}
	after, _ := fix.load()
	if len(after.RetiredSeats) != 0 || HasPendingRecovery(after) {
		t.Fatalf("ReconcileRecovery did not finish retired seats and pending resume: retired=%+v ops=%+v", after.RetiredSeats, after.RecoveryOps)
	}
	if manualUnlinks != 0 || !links[0].active {
		t.Fatalf("resuming old parallel seat unlinked later manual association: manualUnlinks=%d active=%v", manualUnlinks, links[0].active)
	}
	if seatUnlinks != 1 || links[1].active {
		t.Fatalf("matching old role-seat was not released: seatUnlinks=%d active=%v", seatUnlinks, links[1].active)
	}
	if !PendingParallelStarts(after) {
		t.Fatalf("resumed parallel stage missing reserved start keys: %+v", after.Stages[1].VerifySeats)
	}
}

func waitCondition(cond func() bool) {
	deadline := time.Now().Add(2 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !cond() && time.Now().Before(deadline) {
		<-tick.C
	}
}

// Round-14 P1-5: Async new-seat start exceeding 200ms without a start receipt, zero execution,
// or unknown start outcome must never return HTTP 200; the pending recovery obligation keeps its EffectKey.
func TestResumeAsyncWorkerLateStartZeroExecutionAndUnknownResult(t *testing.T) {
	setupAsync := func(t *testing.T, startFn func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error), resolveErr error, unknown bool) (*resumeRouteFixture, *routeHostAdapter, *http.ServeMux) {
		t.Helper()
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.Current = 1
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "dev-0", Agent: "claude", Cwd: "/repo",
		}, now.Add(-2*time.Minute))
		fix := &resumeRouteFixture{
			testCASStore: newTestCASStore(p),
			facts:        TaskFacts{Lang: "en"},
			sendUnknown:  unknown,
		}
		mux := http.NewServeMux()
		h := fix.host(t, mux, "", "")
		mh := NewManagerHost()
		mh.OnFn = func(context.Context) bool { return true }
		mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
		mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
		mh.TitleFn = func(string) string { return "Async resume task" }
		mh.NotesFn = func(string) string { return "" }
		mh.AgentFn = func(string) (string, string, string, string, bool) { return "", "", "", "", false }
		mh.ConfirmedFn = func(context.Context, string, assistantwire.RolePipelineStage) (any, string, string, error) {
			return nil, "", "", nil
		}
		mh.NonGitFn = func(context.Context, string, any) bool { return true }
		mh.ResolvedLaunchForFn = func(string, string) (assistantwire.ResolvedLaunchWire, bool) {
			return assistantwire.ResolvedLaunchWire{}, false
		}
		mh.ObservedModeFn = func(string, string) string { return "" }
		mh.CheckWorkerModeFn = func(string, string, string, string) error { return nil }
		mh.ApplyReceiptFn = func(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, exp int64, at time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
			return ApplyPipelineReceipt(ctx, mh, id, in, exp, at)
		}
		mh.NewWorktreeFn = func(_ context.Context, _ string, _ int, _, cwd string, _ WorkspacePermit) (string, error) {
			return cwd, nil
		}
		mh.UnknownFn = func(err error) bool { return err != nil && fix.sendUnknown }
		mh.DeliveryFn = func(string) DeliveryHost { return &resumeDeliveryHost{fix: fix} }
		mh.ResolveLaunchFn = func(context.Context, string, assistantwire.LaunchDraftInput, any) (assistantwire.ResolvedLaunchWire, any, error) {
			if resolveErr != nil {
				return assistantwire.ResolvedLaunchWire{}, nil, resolveErr
			}
			return assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: "/repo", Runtime: "claude"}, nil, nil
		}
		mh.StartWorkerFn = startFn
		h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
			return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
		}
		return fix, h, mux
	}

	for _, path := range []string{"/api/v1/todos/t1/pipeline/resume", "/api/v1/tasks/t1/pipeline/resume"} {
		t.Run("late-start-over-200ms-"+path, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			done := make(chan struct{})
			var starts atomic.Int32
			fix, h, mux := setupAsync(t, func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error) {
				starts.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				defer close(done)
				return proto.Session{MachineID: "box", SessionID: "worker-late", Agent: "claude", Cwd: "/repo"}, nil
			}, nil, false)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w.Code == http.StatusOK {
				t.Fatalf("POST %s returned HTTP 200 while async worker still starting after 200ms: %s", path, w.Body.String())
			}
			if w.Code != http.StatusConflict {
				t.Fatalf("POST %s status = %d, want 409 Conflict: %s", path, w.Code, w.Body.String())
			}
			<-entered
			mid, _ := fix.load()
			if len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.Delivery == nil || string(mid.Delivery.Key) != mid.RecoveryOps[0].EffectKey {
				t.Fatalf("late start lost durable pending recovery op: delivery=%+v ops=%+v", mid.Delivery, mid.RecoveryOps)
			}
			effectKey := mid.RecoveryOps[0].EffectKey
			close(release)
			<-done
			waitCondition(func() bool {
				cur, _ := fix.load()
				return cur.Delivery == nil && len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].DeliveredAt.IsZero()
			})
			if err := ReconcileRecovery(t.Context(), h, "t1", time.Now().UTC()); err != nil {
				t.Fatalf("ReconcileRecovery after late start: %v", err)
			}
			after, _ := fix.load()
			if starts.Load() != 1 || len(after.RecoveryOps) != 1 || after.RecoveryOps[0].Pending ||
				after.RecoveryOps[0].EffectKey != effectKey || after.RecoveryOps[0].DeliveredSession != "worker-late" {
				t.Fatalf("late start did not settle cleanly once: starts=%d ops=%+v", starts.Load(), after.RecoveryOps)
			}
		})
	}

	t.Run("zero-execution-refusal-never-returns-200", func(t *testing.T) {
		var starts atomic.Int32
		fix, _, mux := setupAsync(t, func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error) {
			starts.Add(1)
			return proto.Session{}, nil
		}, errors.New("launch config refused"), false)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code == http.StatusOK {
			t.Fatalf("zero-execution async start returned HTTP 200: %s", w.Body.String())
		}
		if starts.Load() != 0 {
			t.Fatalf("StartWorker called %d times on refused resolve, want 0", starts.Load())
		}
		got, _ := fix.load()
		if len(got.RecoveryOps) != 1 || !got.RecoveryOps[0].DeliveredAt.IsZero() {
			t.Fatalf("zero-execution start recorded delivery: %+v", got.RecoveryOps)
		}
	})

	t.Run("unknown-start-result-never-returns-200", func(t *testing.T) {
		var starts atomic.Int32
		fix, _, mux := setupAsync(t, func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error) {
			starts.Add(1)
			return proto.Session{}, errors.New("transport dropped during start")
		}, nil, true)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code == http.StatusOK {
			t.Fatalf("unknown async start result returned HTTP 200: %s", w.Body.String())
		}
		waitCondition(func() bool { return starts.Load() > 0 })
		got, _ := fix.load()
		if starts.Load() != 1 || got.Delivery == nil || len(got.RecoveryOps) != 1 || !got.RecoveryOps[0].Pending || string(got.Delivery.Key) != got.RecoveryOps[0].EffectKey {
			t.Fatalf("unknown async start lost pending recovery claim: starts=%d delivery=%+v ops=%+v", starts.Load(), got.Delivery, got.RecoveryOps)
		}
	})
}

// Round-14 P1-6: Late temporary task gates appearing after save or after Delivery claim
// must keep the pending recovery op with its original EffectKey (never marking permanently stale
// and never leaving a zero-send stuck polling echo), then send exactly once when unblocked.
func TestResumeLateTemporaryGatesPreserveEffectKeyAndSendOnce(t *testing.T) {
	t.Run("late-gate-after-save", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo",
		}, now)
		fix := &resumeRouteFixture{
			testCASStore: newTestCASStore(p),
			factsSeq: []TaskFacts{
				{Lang: "en"},                // initial Resume CAS check passes
				{Lang: "en", Waiting: true}, // late temporary gate appears after save, before Delivery claim
			},
			facts:      TaskFacts{Lang: "en", Waiting: true},
			sendResult: proto.SessionSendReceipt{OK: true},
		}
		mux := http.NewServeMux()
		h := fix.host(t, mux, "box", "dev-1")

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code != http.StatusConflict {
			t.Fatalf("late gate after save status = %d, want 409: %s", w.Code, w.Body.String())
		}
		mid, _ := fix.load()
		if len(fix.sends) != 0 || mid.Delivery != nil || len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale {
			t.Fatalf("late gate after save broke pending op: sends=%d delivery=%+v ops=%+v", len(fix.sends), mid.Delivery, mid.RecoveryOps)
		}
		effectKey := mid.RecoveryOps[0].EffectKey

		// Clear temporary gate and reconcile -> sends exactly once with original EffectKey.
		fix.mu.Lock()
		fix.facts = TaskFacts{Lang: "en"}
		fix.mu.Unlock()
		if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
			t.Fatalf("ReconcileRecovery after gate cleared: %v", err)
		}
		after, _ := fix.load()
		if len(fix.sends) != 1 {
			t.Fatalf("sends after gate cleared = %d, want 1", len(fix.sends))
		}
		if gotKey, _ := fix.sends[0]["client_msg_id"].(string); gotKey != effectKey {
			t.Fatalf("sent client_msg_id=%q != original EffectKey=%q", gotKey, effectKey)
		}
		if after.Delivery != nil || after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale || after.RecoveryOps[0].DeliveredAt.IsZero() {
			t.Fatalf("op not settled cleanly after gate cleared: delivery=%+v ops=%+v", after.Delivery, after.RecoveryOps)
		}
	})

	t.Run("late-gate-after-delivery-claim", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo",
		}, now)
		fix := &resumeRouteFixture{
			testCASStore: newTestCASStore(p),
			factsSeq: []TaskFacts{
				{Lang: "en"},                     // 1. Resume CAS check
				{Lang: "en"},                     // 2. performRecoverySideEffect
				{Lang: "en"},                     // 3. claimStageDelivery succeeds (SendPending=true)
				{Lang: "en", DecisionOpen: true}, // 4. authorizeStageSend sees late temporary gate before RPC
			},
			facts:      TaskFacts{Lang: "en", DecisionOpen: true},
			sendResult: proto.SessionSendReceipt{OK: true},
		}
		mux := http.NewServeMux()
		h := fix.host(t, mux, "box", "dev-1")

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/t1/pipeline/resume", strings.NewReader(`{}`)))
		if w.Code != http.StatusConflict {
			t.Fatalf("late gate after delivery claim status = %d, want 409: %s", w.Code, w.Body.String())
		}
		mid, _ := fix.load()
		if len(fix.sends) != 0 || mid.Delivery != nil || len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale || mid.RecoveryOps[0].DeliveryTarget != nil {
			t.Fatalf("late gate after claim did not reset unsubmitted delivery cleanly: sends=%d delivery=%+v ops=%+v", len(fix.sends), mid.Delivery, mid.RecoveryOps)
		}
		effectKey := mid.RecoveryOps[0].EffectKey

		// Clear temporary gate and reconcile -> sends exactly once with original EffectKey.
		fix.mu.Lock()
		fix.facts = TaskFacts{Lang: "en"}
		fix.mu.Unlock()
		if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
			t.Fatalf("ReconcileRecovery after post-claim gate cleared: %v", err)
		}
		after, _ := fix.load()
		if len(fix.sends) != 1 {
			t.Fatalf("sends after post-claim gate cleared = %d, want 1", len(fix.sends))
		}
		if gotKey, _ := fix.sends[0]["client_msg_id"].(string); gotKey != effectKey {
			t.Fatalf("sent client_msg_id=%q != original EffectKey=%q", gotKey, effectKey)
		}
		if after.Delivery != nil || after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale || after.RecoveryOps[0].DeliveredAt.IsZero() {
			t.Fatalf("op not settled cleanly after post-claim gate cleared: delivery=%+v ops=%+v", after.Delivery, after.RecoveryOps)
		}
	})
}

// Round-14 P1-7 & P1-8: Background personal Agent resume only settles on actual send confirmation
// (retaining the pending obligation when a pre-send gate clears the turn on both REST aliases),
// and non-background personal Agent resume refuses cleanly before mutating state so it never deadlocks.
func TestResumePersonalAgentConsistencyAndNoDeadlock(t *testing.T) {
	setupPersonal := func(t *testing.T, background bool, initialTurn *assistantwire.RolePersonalTurn) (*personalGateHost, *routeHostAdapter, *http.ServeMux) {
		t.Helper()
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
		p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: background}
		p.PersonalTurn = initialTurn
		ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en"}}
		mux := http.NewServeMux()
		h := NewRouteHost()
		h.HandleTodoAndTaskFn = func(todoRoute, taskRoute string, fn http.HandlerFunc) {
			mux.HandleFunc(todoRoute, fn)
			mux.HandleFunc(taskRoute, fn)
		}
		h.HandleFn = func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }
		h.FullRoleFn = func(*http.Request) bool { return true }
		h.EnabledFn = func(context.Context) bool { return true }
		h.EnsureTodosLoadedFn = func(context.Context) error { return nil }
		h.TodoOpenFn = func(context.Context, string) bool { return true }
		h.LangFn = func(context.Context) string { return "en" }
		h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
		h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return ph.save(doc, exp, at)
		}
		h.TaskFactsFn = func(context.Context, string) TaskFacts { return ph.TaskFactsFor(context.Background()) }
		h.ProjectFn = func(_ context.Context, _ string, doc *assistantwire.RolePipeline, at time.Time) *assistantwire.RolePipelineSummary {
			return SummaryWithFacts(doc, nil, at, TaskFacts{Lang: "en"})
		}
		var turnSeq atomic.Int32
		h.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
			id := assistantwire.RoleTurnID("turn-" + strings.Repeat("a", int(turnSeq.Add(1))))
			return ClaimTurn(ctx, ph, doc, device, id, time.Now().UTC())
		}
		mh := NewManagerHost()
		mh.OnFn = func(context.Context) bool { return true }
		mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
		mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
		mh.BeginPersonalFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
			return h.BeginPersonalFn(ctx, id, doc, "")
		}
		h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
			return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
		}
		RegisterRoutes(h, func(s string) string { return s })
		return ph, h, mux
	}

	// P1-7: Pre-send gate clears background personal turn -> resume does NOT return 200 and keeps pending obligation;
	// clearing gate and reconciling sends exactly once on both /todos and /tasks aliases.
	for _, path := range []string{"/api/v1/todos/t1/pipeline/resume", "/api/v1/tasks/t1/pipeline/resume"} {
		t.Run("background-pre-send-gate-"+path, func(t *testing.T) {
			ph, h, mux := setupPersonal(t, true, nil)
			var gateOnce atomic.Bool
			gateOnce.Store(true)
			ph.onResolve = func() {
				if gateOnce.CompareAndSwap(true, false) {
					ph.mu.Lock()
					ph.facts = TaskFacts{Lang: "en", Waiting: true}
					ph.mu.Unlock()
				}
			}

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w.Code == http.StatusOK {
				t.Fatalf("POST %s returned HTTP 200 despite pre-send gate clearing turn: %s", path, w.Body.String())
			}
			// Wait for sendTurn goroutine to clear the turn and retain the pending op.
			waitCondition(func() bool {
				cur, _ := ph.load()
				return cur.PersonalTurn == nil
			})
			mid, _ := ph.load()
			if ph.sendCount.Load() != 0 || mid.PersonalTurn != nil || len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale {
				t.Fatalf("pre-send gate did not retain pending obligation: sends=%d turn=%+v ops=%+v", ph.sendCount.Load(), mid.PersonalTurn, mid.RecoveryOps)
			}
			effectKey := mid.RecoveryOps[0].EffectKey

			// Clear gate and reconcile -> sends exactly once and settles op with confirmed session key.
			ph.mu.Lock()
			ph.facts = TaskFacts{Lang: "en"}
			ph.mu.Unlock()
			_ = ReconcileRecovery(t.Context(), h, "t1", time.Now().UTC().Add(time.Second))
			waitCondition(func() bool {
				cur, _ := ph.load()
				return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
			})
			after, _ := ph.load()
			if ph.sendCount.Load() != 1 || after.PersonalTurn == nil || after.PersonalTurn.SessionKey != "check" ||
				after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale || after.RecoveryOps[0].EffectKey != effectKey ||
				after.RecoveryOps[0].DeliveredAt.IsZero() || after.RecoveryOps[0].DeliveredSession != "check" {
				t.Fatalf("personal stage did not settle once after gate cleared: sends=%d turn=%+v ops=%+v", ph.sendCount.Load(), after.PersonalTurn, after.RecoveryOps)
			}
		})
	}

	// P1-8: Non-background personal Agent resume refuses cleanly before mutating state (no deadlock).
	for _, path := range []string{"/api/v1/todos/t1/pipeline/resume", "/api/v1/tasks/t1/pipeline/resume"} {
		t.Run("non-background-refuses-cleanly-"+path, func(t *testing.T) {
			ph, _, mux := setupPersonal(t, false, &assistantwire.RolePersonalTurn{})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w.Code != http.StatusConflict {
				t.Fatalf("non-background resume %s status=%d want=409 body=%s", path, w.Code, w.Body.String())
			}
			mid, _ := ph.load()
			if mid.State != assistantwire.RolePipelineNeedsUser || mid.Revision != 0 || mid.PersonalTurn == nil || mid.PersonalTurn.ID != "" || len(mid.RecoveryOps) != 0 || ph.sendCount.Load() != 0 {
				t.Fatalf("non-background resume mutated document into deadlock: state=%s rev=%d turn=%+v ops=%+v sends=%d",
					mid.State, mid.Revision, mid.PersonalTurn, mid.RecoveryOps, ph.sendCount.Load())
			}
			// Granting background authorization allows subsequent resume to succeed (proving no deadlock).
			ph.testCASStore.mu.Lock()
			ph.testCASStore.doc.Stages[0].PersonalAgent.Background = true
			ph.testCASStore.mu.Unlock()
			w2 := httptest.NewRecorder()
			mux.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w2.Code != http.StatusOK {
				t.Fatalf("retry resume after enabling background auth status=%d body=%s", w2.Code, w2.Body.String())
			}
			if ph.sendCount.Load() != 1 {
				t.Fatalf("sends after retry resume = %d, want 1", ph.sendCount.Load())
			}
		})
	}

	// P1-8 companion: PrepareResume on a non-background personal stage keeps an empty confirmable turn so
	// POST /pipeline/personal/confirm with a device header remains usable and never deadlocks.
	t.Run("non-background-prepare-resume-preserves-device-confirm", func(t *testing.T) {
		ph, _, mux := setupPersonal(t, false, &assistantwire.RolePersonalTurn{})
		doc, _ := ph.load()
		if _, err := PrepareResume(doc, time.Now().UTC()); err != nil {
			t.Fatalf("PrepareResume: %v", err)
		}
		if doc.PersonalTurn == nil || doc.PersonalTurn.ID != "" {
			t.Fatalf("PrepareResume cleared device-confirmable empty turn: %+v", doc.PersonalTurn)
		}
		saved, err := ph.save(doc, doc.Revision, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/pipeline/dispatch", strings.NewReader(`{"expected_revision":1}`))
		req.Header.Set("X-Persona-Device-ID", "iphone-1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("device confirm after PrepareResume status=%d body=%s (rev=%d)", w.Code, w.Body.String(), saved.Revision)
		}
	})
}

// Round-15 P1-6: Ordinary stage advance (no RecoveryOp) to an existing bound session must keep its
// SendPending claim and original delivery key across temporary gates and poller passes, then send
// exactly once under that original key once unblocked.
func TestOrdinaryAdvanceSendPendingSurvivesGateAndPoller(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineRunning
	target := assistantwire.RolePipelineStageSession{
		StageIndex: 0, MachineID: "box", SessionID: "dev-1", Agent: "claude", Cwd: "/repo",
	}
	fix := &resumeRouteFixture{
		testCASStore: newTestCASStore(p),
		factsSeq: []TaskFacts{
			{Lang: "en"},                     // 1. claimStageDelivery succeeds (SendPending=true, no RecoveryOp)
			{Lang: "en", DecisionOpen: true}, // 2. authorizeStageSend sees late temporary gate
		},
		facts:      TaskFacts{Lang: "en", DecisionOpen: true},
		sendResult: proto.SessionSendReceipt{OK: true},
	}
	dh := &resumeDeliveryHost{fix: fix}
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return fix.load() }
	mh.LoadReadOnlyFn = mh.LoadFn
	mh.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return fix.save(doc, exp, at)
	}
	mh.TitleFn = func(string) string { return "Task" }
	mh.NotesFn = func(string) string { return "" }
	mh.LangFn = func(context.Context) string { return "en" }
	mh.DeliveryFn = func(string) DeliveryHost { return dh }
	mh.UnknownFn = func(error) bool { return false }

	err := SendStage(t.Context(), dh, p, target, "stage handoff", mh.Unknown)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("SendStage under late temporary gate = %v, want ErrConflict", err)
	}
	mid, _ := fix.load()
	if len(fix.sends) != 0 || mid.Delivery == nil || !mid.Delivery.SendPending || mid.Delivery.Key == "" || len(mid.RecoveryOps) != 0 {
		t.Fatalf("ordinary advance lost SendPending claim under late gate: sends=%d delivery=%+v ops=%+v",
			len(fix.sends), mid.Delivery, mid.RecoveryOps)
	}
	origKey := mid.Delivery.Key

	// Poller passes while still gated (both with and without ManagerHost) must preserve Delivery + origKey.
	if err := ReconcileDelivery(t.Context(), dh, mid, now.Add(time.Second)); err != nil {
		t.Fatalf("ReconcileDelivery (no manager, gated): %v", err)
	}
	if err := ReconcileDelivery(t.Context(), dh, mid, now.Add(2*time.Second), mh); err != nil {
		t.Fatalf("ReconcileDelivery (with manager, gated): %v", err)
	}
	stillGated, _ := fix.load()
	if len(fix.sends) != 0 || stillGated.Delivery == nil || !stillGated.Delivery.SendPending || stillGated.Delivery.Key != origKey {
		t.Fatalf("poller dropped ordinary SendPending while gated: sends=%d delivery=%+v", len(fix.sends), stillGated.Delivery)
	}

	// Clear temporary gate: poller without ManagerHost still keeps claim; poller with ManagerHost sends once under origKey.
	fix.mu.Lock()
	fix.facts = TaskFacts{Lang: "en"}
	fix.mu.Unlock()
	if err := ReconcileDelivery(t.Context(), dh, stillGated, now.Add(3*time.Second)); err != nil {
		t.Fatalf("ReconcileDelivery (no manager, unblocked): %v", err)
	}
	if cur, _ := fix.load(); len(fix.sends) != 0 || cur.Delivery == nil || cur.Delivery.Key != origKey {
		t.Fatalf("poller without manager dropped SendPending: sends=%d delivery=%+v", len(fix.sends), cur.Delivery)
	}
	unblocked, _ := fix.load()
	if err := ReconcileDelivery(t.Context(), dh, unblocked, now.Add(4*time.Second), mh); err != nil {
		t.Fatalf("ReconcileDelivery (with manager, unblocked): %v", err)
	}
	after, _ := fix.load()
	if len(fix.sends) != 1 {
		t.Fatalf("sends after gate cleared = %d, want 1", len(fix.sends))
	}
	if gotKey, _ := fix.sends[0]["client_msg_id"].(string); gotKey != string(origKey) {
		t.Fatalf("replayed client_msg_id=%q != original key=%q", gotKey, origKey)
	}
	if after.Delivery != nil || !StageBoundToAgent(after, "box", "dev-1") {
		t.Fatalf("ordinary advance did not finish cleanly: delivery=%+v sessions=%+v", after.Delivery, after.StageSessions)
	}
}

// Round-15 P1-7a: Supervisor handoff occurring between ClaimTurn and Resolve returning must
// atomically retire the unsent personal turn and block sendTurn at final check (0 sends, 0 settlements).
func TestPersonalTurnSupervisorHandoffBeforeResolveSendsZero(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
	ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en", SupervisorSession: "sup-1"}}

	resolveEntered := make(chan struct{})
	releaseResolve := make(chan struct{})
	var enteredOnce sync.Once
	ph.onResolve = func() {
		enteredOnce.Do(func() { close(resolveEntered) })
		<-releaseResolve
	}

	h := NewRouteHost()
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
	h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return ph.save(doc, exp, at)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return ph.TaskFactsFor(context.Background()) }
	h.NotifySupervisorFn = func(context.Context, string, *assistantwire.RolePipeline, string, string, time.Time) error {
		return nil
	}
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
	mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
	mh.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		return ClaimTurn(ctx, ph, doc, "", "turn-handoff-race", time.Now().UTC())
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
		return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
	}

	resumeDone := make(chan error, 1)
	go func() {
		_, err := Resume(t.Context(), h, "t1", now)
		resumeDone <- err
	}()
	<-resolveEntered

	// Supervisor takes over while Resolve is still in flight.
	handed, _, err := Recover(t.Context(), h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action:         assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
		IdempotencyKey: "sup-takeover",
		Note:           "supervisor taking over",
	}, now.Add(time.Second))
	if err != nil {
		close(releaseResolve)
		t.Fatalf("HandoffSupervisor during Resolve failed: %v", err)
	}
	if !handed.HandedOffToSupervisor || handed.PersonalTurn != nil {
		close(releaseResolve)
		t.Fatalf("HandoffSupervisor did not atomically retire unsent PersonalTurn: handed=%v turn=%+v",
			handed.HandedOffToSupervisor, handed.PersonalTurn)
	}

	// Let Resolve finish and verify sendTurn aborts with 0 sends and 0 success settlements.
	close(releaseResolve)
	if rerr := <-resumeDone; rerr == nil {
		t.Fatal("Resume unexpectedly succeeded after supervisor takeover")
	}
	waitCondition(func() bool {
		cur, _ := ph.load()
		return len(cur.RecoveryOps) > 0 && !cur.RecoveryOps[0].Pending
	})
	final, _ := ph.load()
	if ph.sendCount.Load() != 0 {
		t.Fatalf("personal turn sent %d times after supervisor takeover, want 0", ph.sendCount.Load())
	}
	if !final.HandedOffToSupervisor || final.PersonalTurn != nil {
		t.Fatalf("supervisor handoff state clobbered: handed=%v turn=%+v", final.HandedOffToSupervisor, final.PersonalTurn)
	}
	if len(final.RecoveryOps) < 1 || final.RecoveryOps[0].Pending || !final.RecoveryOps[0].Stale || !final.RecoveryOps[0].DeliveredAt.IsZero() {
		t.Fatalf("taken-over recovery op was settled or left pending: %+v", final.RecoveryOps)
	}
}

// Round-15 P1-7b: When two pending recovery ops exist on the same background personal stage,
// ReconcileRecovery claiming earlier op A must thread A's exact EffectKey and lease through
// BeginPersonal -> ClaimTurn -> sendTurn and settle A (never reverse-picking later op B).
func TestPersonalTwoPendingOpsSettlesExactClaimedKey(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State = assistantwire.RolePipelineRunning
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
	p.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{
		{
			Key: "op-a", Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: 1,
			At: now.Add(-2 * time.Minute), Pending: true, DocCreatedAt: p.CreatedAt,
			EffectKey: "eff-a", StageIndex: 0, StageID: p.Stages[0].ID,
			ReworkRounds: p.ReworkRounds, StageGeneration: p.Stages[0].VerifyGeneration,
		},
		{
			Key: "op-b", Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: 1,
			At: now.Add(-time.Minute), Pending: true, DocCreatedAt: p.CreatedAt,
			EffectKey: "eff-b", StageIndex: 0, StageID: p.Stages[0].ID,
			ReworkRounds: p.ReworkRounds, StageGeneration: p.Stages[0].VerifyGeneration,
		},
	}
	ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en"}}
	h := NewRouteHost()
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
	h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return ph.save(doc, exp, at)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return ph.TaskFactsFor(context.Background()) }
	var turnSeq atomic.Int32
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
	mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
	mh.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		id := assistantwire.RoleTurnID("turn-" + strings.Repeat("b", int(turnSeq.Add(1))))
		return ClaimTurn(ctx, ph, doc, "", id, time.Now().UTC())
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
		return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
	}

	_ = ReconcileRecovery(t.Context(), h, "t1", now)
	waitCondition(func() bool {
		cur, _ := ph.load()
		return len(cur.RecoveryOps) == 2 && !cur.RecoveryOps[0].Pending
	})
	after, _ := ph.load()
	if ph.sendCount.Load() != 1 {
		t.Fatalf("sends = %d, want 1", ph.sendCount.Load())
	}
	if after.PersonalTurn == nil || after.PersonalTurn.RecoveryKey != "eff-a" || after.PersonalTurn.SessionKey != "check" {
		t.Fatalf("turn bound to wrong recovery key: %+v", after.PersonalTurn)
	}
	opA, opB := after.RecoveryOps[0], after.RecoveryOps[1]
	if opA.Pending || opA.Stale || opA.DeliveredAt.IsZero() || opA.DeliveredSession != "check" {
		t.Fatalf("claimed earlier op A was not settled: %+v", opA)
	}
	if !opB.Pending || !opB.DeliveredAt.IsZero() || opB.DeliveredSession != "" {
		t.Fatalf("later op B was erroneously settled instead of A: %+v", opB)
	}
}

// Round-16 P1-C: Ordinary SendPending blocked by a temporary gate must verify current target session ownership
// before sending once unblocked; if the old session was unlinked or rebound to another task while waiting,
// polling sends 0 messages to the old session and safely blocks the pipeline with an explicit redispatch obligation.
func TestOrdinaryAdvanceSendPendingUnlinkedOrReboundBlocksSafely(t *testing.T) {
	for _, scenario := range []string{"unlinked-while-gated", "rebound-to-other-task-while-gated"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now().UTC()
			p := testPipeline(t, 2)
			p.State = assistantwire.RolePipelineRunning
			target := assistantwire.RolePipelineStageSession{
				StageIndex: 0, MachineID: "box", SessionID: "dev-old", Agent: "claude", Cwd: "/repo",
			}
			fix := &resumeRouteFixture{
				testCASStore: newTestCASStore(p),
				factsSeq: []TaskFacts{
					{Lang: "en"},                     // 1. claimStageDelivery succeeds (SendPending=true, no RecoveryOp)
					{Lang: "en", DecisionOpen: true}, // 2. authorizeStageSend sees late temporary gate
				},
				facts:      TaskFacts{Lang: "en", DecisionOpen: true},
				sendResult: proto.SessionSendReceipt{OK: true},
			}
			var linkedSession atomic.Pointer[string]
			initial := "dev-old"
			linkedSession.Store(&initial)
			dh := &resumeDeliveryHost{
				fix: fix,
				targetOwnedFn: func(m assistantwire.RolePipelineMachineID, s assistantwire.RolePipelineSessionID) (bool, bool) {
					cur := linkedSession.Load()
					return m == "box" && cur != nil && string(s) == *cur, true
				},
			}
			mh := NewManagerHost()
			mh.OnFn = func(context.Context) bool { return true }
			mh.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return fix.load() }
			mh.LoadReadOnlyFn = mh.LoadFn
			mh.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
				return fix.save(doc, exp, at)
			}
			mh.TitleFn = func(string) string { return "Task" }
			mh.NotesFn = func(string) string { return "" }
			mh.LangFn = func(context.Context) string { return "en" }
			mh.AgentFn = func(string) (string, string, string, string, bool) {
				cur := linkedSession.Load()
				if cur == nil || *cur == "" {
					return "", "", "", "", false
				}
				return "box", *cur, "claude", "/repo", true
			}
			mh.DeliveryFn = func(string) DeliveryHost { return dh }
			mh.UnknownFn = func(error) bool { return false }

			if err := SendStage(t.Context(), dh, p, target, "stage handoff", mh.Unknown); !errors.Is(err, ErrConflict) {
				t.Fatalf("SendStage under gate = %v, want ErrConflict", err)
			}
			mid, _ := fix.load()
			if len(fix.sends) != 0 || mid.Delivery == nil || !mid.Delivery.SendPending {
				t.Fatalf("expected pending ordinary delivery while gated: sends=%d delivery=%+v", len(fix.sends), mid.Delivery)
			}

			// While gated, the old session is unlinked or rebound to another task.
			empty := ""
			linkedSession.Store(&empty)
			// Gate clears; poller runs ReconcileDelivery -> must send 0 messages to dev-old and safely block.
			fix.mu.Lock()
			fix.facts = TaskFacts{Lang: "en"}
			fix.mu.Unlock()
			if err := ReconcileDelivery(t.Context(), dh, mid, now.Add(time.Second), mh); !errors.Is(err, ErrConflict) {
				t.Fatalf("ReconcileDelivery after %s = %v, want ErrConflict", scenario, err)
			}
			blocked, _ := fix.load()
			if len(fix.sends) != 0 {
				t.Fatalf("poller sent %d messages to unowned old session: %+v", len(fix.sends), fix.sends)
			}
			if blocked.State != assistantwire.RolePipelineNeedsUser || blocked.BlockedAt.IsZero() || blocked.Delivery != nil ||
				len(blocked.Attempts) == 0 || blocked.Attempts[len(blocked.Attempts)-1].Kind != assistantwire.RoleReceiptBlocked ||
				StageBoundToAgent(blocked, "box", "dev-old") {
				t.Fatalf("pipeline was not safely blocked after %s: state=%s blockedAt=%v delivery=%+v attempts=%+v sessions=%+v",
					scenario, blocked.State, blocked.BlockedAt, blocked.Delivery, blocked.Attempts, blocked.StageSessions)
			}
			// Explicit redispatch obligation remains actionable: binding a replacement session and resuming dispatches to it.
			replacement := "dev-new"
			linkedSession.Store(&replacement)
			rh := NewRouteHost()
			rh.LoadFn, rh.SaveFn, rh.LangFn = mh.LoadFn, mh.SaveFn, mh.LangFn
			rh.TaskFactsFn = func(context.Context, string) TaskFacts { return fix.nextFacts() }
			rh.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
				return SendStageWithKey(ctx, dh, doc, assistantwire.RolePipelineStageSession{
					StageIndex: doc.Current, MachineID: "box", SessionID: "dev-new", Agent: "claude", Cwd: "/repo",
				}, "redispatched stage handoff", mh.Unknown, key)
			}
			resumed, err := Resume(t.Context(), rh, "t1", now.Add(2*time.Second))
			if err != nil {
				t.Fatalf("Resume with replacement session failed: %v", err)
			}
			if len(fix.sends) != 1 || fix.sends[0]["session_id"] != "dev-new" || !StageBoundToAgent(resumed, "box", "dev-new") {
				t.Fatalf("redispatch did not deliver once to replacement session: sends=%+v sessions=%+v", fix.sends, resumed.StageSessions)
			}
		})
	}
}

// Round-16 P1-D (1): HandoffSupervisor completing while sendTurn is reading TaskFacts (before the send-commit CAS)
// must retire the uncommitted PersonalTurn and abort sendTurn with 0 tool calls.
func TestPersonalTurnSupervisorHandoffDuringTaskFactsBeforeCommitSendsZero(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
	ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en", SupervisorSession: "sup-1"}}

	var inSendTurn atomic.Bool
	factsEntered := make(chan struct{})
	releaseFacts := make(chan struct{})
	var enteredOnce sync.Once
	ph.onResolve = func() { inSendTurn.Store(true) }
	ph.onTaskFacts = func() {
		if inSendTurn.Load() {
			enteredOnce.Do(func() { close(factsEntered) })
			<-releaseFacts
		}
	}

	h := NewRouteHost()
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
	h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return ph.save(doc, exp, at)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.TaskFactsFn = func(context.Context, string) TaskFacts {
		ph.mu.Lock()
		defer ph.mu.Unlock()
		return ph.facts
	}
	h.NotifySupervisorFn = func(context.Context, string, *assistantwire.RolePipeline, string, string, time.Time) error {
		return nil
	}
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
	mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
	mh.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		return ClaimTurn(ctx, ph, doc, "", "turn-facts-race", time.Now().UTC())
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
		return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
	}

	resumeDone := make(chan error, 1)
	go func() {
		_, err := Resume(t.Context(), h, "t1", now)
		resumeDone <- err
	}()
	<-factsEntered

	// Confirm the turn is still SendPending before the commit CAS, then trigger HandoffSupervisor.
	pre, _ := ph.load()
	if pre.PersonalTurn == nil || !pre.PersonalTurn.SendPending || pre.PersonalTurn.SessionKey != "" {
		close(releaseFacts)
		t.Fatalf("expected uncommitted SendPending PersonalTurn at TaskFacts breakpoint: %+v", pre.PersonalTurn)
	}
	handed, _, err := Recover(t.Context(), h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "sup-facts-race", Note: "takeover",
	}, now.Add(time.Second))
	if err != nil {
		close(releaseFacts)
		t.Fatalf("HandoffSupervisor during TaskFacts failed: %v", err)
	}
	if !handed.HandedOffToSupervisor || handed.PersonalTurn != nil {
		close(releaseFacts)
		t.Fatalf("HandoffSupervisor did not retire uncommitted turn: handed=%v turn=%+v", handed.HandedOffToSupervisor, handed.PersonalTurn)
	}

	close(releaseFacts)
	if rerr := <-resumeDone; rerr == nil {
		t.Fatal("Resume unexpectedly succeeded after supervisor takeover during TaskFacts")
	}
	final, _ := ph.load()
	if ph.sendCount.Load() != 0 {
		t.Fatalf("sendTurn called h.Send %d times after HandoffSupervisor during TaskFacts, want 0", ph.sendCount.Load())
	}
	if !final.HandedOffToSupervisor || final.PersonalTurn != nil || len(final.RecoveryOps) < 1 ||
		final.RecoveryOps[0].Pending || !final.RecoveryOps[0].Stale || !final.RecoveryOps[0].DeliveredAt.IsZero() {
		t.Fatalf("unexpected final state after TaskFacts takeover: handed=%v turn=%+v ops=%+v",
			final.HandedOffToSupervisor, final.PersonalTurn, final.RecoveryOps)
	}
}

// Round-16 P1-D (2): HandoffSupervisor occurring after the send-commit CAS succeeds while h.Send is in flight
// (SessionKey == "") must preserve the committed PersonalTurn credential and recovery op, and h.Send returning
// must settle both cleanly.
func TestPersonalTurnSupervisorHandoffDuringInFlightSendPreservesCredentialAndSettles(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
	ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en", SupervisorSession: "sup-1"}}

	sendEntered := make(chan struct{})
	releaseSend := make(chan struct{})
	var enteredOnce sync.Once
	ph.onSend = func() {
		enteredOnce.Do(func() { close(sendEntered) })
		<-releaseSend
	}

	h := NewRouteHost()
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
	h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return ph.save(doc, exp, at)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.TaskFactsFn = func(context.Context, string) TaskFacts {
		ph.mu.Lock()
		defer ph.mu.Unlock()
		return ph.facts
	}
	h.NotifySupervisorFn = func(context.Context, string, *assistantwire.RolePipeline, string, string, time.Time) error {
		return nil
	}
	mh := NewManagerHost()
	mh.OnFn = func(context.Context) bool { return true }
	mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
	mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
	mh.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		return ClaimTurn(ctx, ph, doc, "", "turn-inflight-race", time.Now().UTC())
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
		return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
	}

	resumeDone := make(chan error, 1)
	go func() {
		_, err := Resume(t.Context(), h, "t1", now)
		resumeDone <- err
	}()
	<-sendEntered

	// Confirm commit CAS persisted SendPending=false while SessionKey is still empty.
	inFlight, _ := ph.load()
	if inFlight.PersonalTurn == nil || inFlight.PersonalTurn.ID != "turn-inflight-race" ||
		inFlight.PersonalTurn.SendPending || inFlight.PersonalTurn.SessionKey != "" {
		close(releaseSend)
		t.Fatalf("expected committed in-flight PersonalTurn: %+v", inFlight.PersonalTurn)
	}
	// Trigger HandoffSupervisor while h.Send is in flight.
	handed, _, err := Recover(t.Context(), h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "sup-inflight", Note: "takeover",
	}, now.Add(time.Second))
	if err != nil {
		close(releaseSend)
		t.Fatalf("HandoffSupervisor during in-flight send failed: %v", err)
	}
	if !handed.HandedOffToSupervisor || handed.PersonalTurn == nil || handed.PersonalTurn.ID != "turn-inflight-race" ||
		handed.PersonalTurn.SendPending || handed.PersonalTurn.SessionKey != "" {
		close(releaseSend)
		t.Fatalf("HandoffSupervisor deleted in-flight PersonalTurn credential: handed=%v turn=%+v", handed.HandedOffToSupervisor, handed.PersonalTurn)
	}
	if len(handed.RecoveryOps) < 1 || !handed.RecoveryOps[0].Pending || handed.RecoveryOps[0].Stale {
		close(releaseSend)
		t.Fatalf("HandoffSupervisor marked in-flight recovery op stale: %+v", handed.RecoveryOps)
	}
	// A concurrent ReconcileRecovery pass while h.Send is still in flight must also keep the op pending (not stale).
	_ = ReconcileRecovery(t.Context(), h, "t1", now.Add(2*time.Second))
	stillInFlight, _ := ph.load()
	if stillInFlight.PersonalTurn == nil || !stillInFlight.RecoveryOps[0].Pending || stillInFlight.RecoveryOps[0].Stale {
		close(releaseSend)
		t.Fatalf("ReconcileRecovery clobbered in-flight personal op: turn=%+v ops=%+v", stillInFlight.PersonalTurn, stillInFlight.RecoveryOps)
	}

	// Release h.Send and verify the in-flight turn and recovery op settle cleanly with SessionKey="check".
	close(releaseSend)
	<-resumeDone
	waitCondition(func() bool {
		cur, _ := ph.load()
		return cur.PersonalTurn != nil && cur.PersonalTurn.SessionKey == "check" && len(cur.RecoveryOps) > 0 && !cur.RecoveryOps[0].Pending
	})
	final, _ := ph.load()
	if ph.sendCount.Load() != 1 {
		t.Fatalf("sendCount = %d, want 1", ph.sendCount.Load())
	}
	if !final.HandedOffToSupervisor || final.PersonalTurn == nil || final.PersonalTurn.SessionKey != "check" {
		t.Fatalf("in-flight turn did not settle SessionKey while preserving handoff: handed=%v turn=%+v",
			final.HandedOffToSupervisor, final.PersonalTurn)
	}
	op := final.RecoveryOps[0]
	if op.Pending || op.Stale || op.DeliveredAt.IsZero() || op.DeliveredSession != "check" {
		t.Fatalf("in-flight recovery op did not settle cleanly: %+v", op)
	}
}

// Round-17 P1-C: Even when preflight target ownership check passes, an unlink, rebind to another task,
// or link generation replacement occurring in the gap before the atomic send-commit CAS must fail the
// commit CAS with 0 sends to the old session, safely blocking ordinary advances and preserving recovery ops.
func TestStageSendAtomicOwnershipCASRejectsGapUnlinkOrRebind(t *testing.T) {
	for _, kind := range []string{"ordinary", "recovery"} {
		for _, mutation := range []string{"unlink-in-gap", "rebind-other-task-in-gap", "relink-new-generation-in-gap"} {
			t.Run(kind+"/"+mutation, func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				origLinkedAt := now.Add(-time.Minute)
				p := testPipeline(t, 2)
				p.State = assistantwire.RolePipelineRunning
				key := ""
				if kind == "recovery" {
					key = "eff-gap-1"
					p.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{
						Key: "op-gap-1", Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: 0,
						At: now, Pending: true, DocCreatedAt: p.CreatedAt, EffectKey: key,
						StageIndex: 0, StageID: p.Stages[0].ID, ReworkRounds: p.ReworkRounds,
					}}
				}
				target := assistantwire.RolePipelineStageSession{
					StageIndex: 0, MachineID: "box", SessionID: "dev-old", Agent: "claude", Cwd: "/repo",
				}
				fix := &resumeRouteFixture{
					testCASStore: newTestCASStore(p),
					facts:        TaskFacts{Lang: "en"},
					sendResult:   proto.SessionSendReceipt{OK: true},
				}
				var mu sync.Mutex
				ownerTodo := "t1"
				curLinkedAt := origLinkedAt
				preflightChecks := 0
				dh := &resumeDeliveryHost{fix: fix}
				dh.targetLinkFn = func(m assistantwire.RolePipelineMachineID, s assistantwire.RolePipelineSessionID) (time.Time, bool, bool) {
					mu.Lock()
					defer mu.Unlock()
					if m != "box" || s != "dev-old" || ownerTodo != "t1" {
						return time.Time{}, false, true
					}
					preflightChecks++
					return curLinkedAt, true, true
				}
				dh.atomicSaveFn = func(ctx context.Context, doc *assistantwire.RolePipeline, expected int64,
					m assistantwire.RolePipelineMachineID, s assistantwire.RolePipelineSessionID,
					linkedAt, at time.Time) (*assistantwire.RolePipeline, error) {
					// Breakpoint: preflight ownership check already passed; mutate task membership BEFORE the atomic CAS.
					mu.Lock()
					switch mutation {
					case "unlink-in-gap":
						ownerTodo = ""
					case "rebind-other-task-in-gap":
						ownerTodo = "t-other"
					case "relink-new-generation-in-gap":
						curLinkedAt = origLinkedAt.Add(10 * time.Second)
					}
					owned := m == "box" && s == "dev-old" && ownerTodo == "t1"
					matchesGen := linkedAt.IsZero() || SameLinkTime(curLinkedAt, linkedAt)
					mu.Unlock()
					if !owned || !matchesGen {
						return nil, ErrTargetSessionNotLinked
					}
					return fix.save(doc, expected, at)
				}

				err := SendStageWithKey(t.Context(), dh, p, target, "stage prompt", func(error) bool { return false }, key)
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("%s/%s err = %v, want ErrConflict", kind, mutation, err)
				}
				if preflightChecks < 2 {
					t.Fatalf("expected preflight checks to pass before atomic CAS gap, got %d", preflightChecks)
				}
				if len(fix.sends) != 0 {
					t.Fatalf("sent %d times to old session despite gap mutation: %+v", len(fix.sends), fix.sends)
				}
				after, _ := fix.load()
				if after.Delivery != nil || StageBoundToAgent(after, "box", "dev-old") {
					t.Fatalf("old delivery/binding leaked: delivery=%+v sessions=%+v", after.Delivery, after.StageSessions)
				}
				if kind == "ordinary" {
					if after.State != assistantwire.RolePipelineNeedsUser || after.BlockedAt.IsZero() ||
						len(after.Attempts) == 0 || after.Attempts[len(after.Attempts)-1].Kind != assistantwire.RoleReceiptBlocked {
						t.Fatalf("ordinary advance not safely blocked: state=%s blockedAt=%v attempts=%+v",
							after.State, after.BlockedAt, after.Attempts)
					}
				} else {
					if len(after.RecoveryOps) != 1 || !after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale ||
						after.RecoveryOps[0].DeliveryTarget != nil {
						t.Fatalf("recovery op not returned to pending: %+v", after.RecoveryOps)
					}
				}
			})
		}
	}
}

// Round-17 P1-D: PersonalTurn uncommitted SendPending=true vs committed in-flight SendPending=false recovery:
// (1) commit CAS write failure leaving SendPending=true reclaims under same original recovery key and sends once;
// (2) uncertain commit CAS write error where SendPending=false actually landed reconciles via re-read and sends once;
// (3) process restart leaving SendPending=true (>17m old) is NOT expired by Poll and reclaims under same key once;
// (4) direct race between original goroutine and ReconcileRecovery sends strictly once regardless of CAS winner.
func TestPersonalTurnSendPendingRecoveryAndSingleSend(t *testing.T) {
	newHarness := func(t *testing.T, p *assistantwire.RolePipeline) (*personalGateHost, *routeHostAdapter) {
		t.Helper()
		ph := &personalGateHost{testCASStore: newTestCASStore(p), facts: TaskFacts{Lang: "en"}}
		h := NewRouteHost()
		h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return ph.load() }
		h.SaveFn = func(ctx context.Context, doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return ph.Save(ctx, doc, exp, at)
		}
		h.LangFn = func(context.Context) string { return "en" }
		h.TaskFactsFn = func(context.Context, string) TaskFacts { return ph.TaskFactsFor(context.Background()) }
		var seq atomic.Int32
		mh := NewManagerHost()
		mh.OnFn = func(context.Context) bool { return true }
		mh.LoadFn, mh.LoadReadOnlyFn, mh.SaveFn = h.LoadFn, h.LoadFn, h.SaveFn
		mh.LogfFn, mh.LangFn = t.Logf, h.LangFn
		mh.BeginPersonalFn = func(ctx context.Context, _ string, doc *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
			n := seq.Add(1)
			return ClaimTurn(ctx, ph, doc, "", assistantwire.RoleTurnID("turn-"+strings.Repeat("r", int(n))), time.Now().UTC())
		}
		h.RedispatchKeyedFn = func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
			return RedispatchStageWithKey(ctx, mh, id, doc, key, at)
		}
		return ph, h
	}

	t.Run("commit-cas-write-failure-uncommitted-reclaims-same-key", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
		p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
		ph, h := newHarness(t, p)

		// Fail BOTH the SendPending->false commit write AND the immediate clear write so SendPending=true remains on disk.
		var failedCommit, failedClear atomic.Bool
		ph.mu.Lock()
		ph.saveFn = func(doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
			cur, _ := ph.load()
			if cur.PersonalTurn != nil && cur.PersonalTurn.SendPending {
				if doc.PersonalTurn != nil && !doc.PersonalTurn.SendPending && failedCommit.CompareAndSwap(false, true) {
					return nil, errors.New("transient postgres write failure before commit")
				}
				if doc.PersonalTurn == nil && failedCommit.Load() && failedClear.CompareAndSwap(false, true) {
					return nil, errors.New("transient postgres write failure on clear")
				}
			}
			return ph.save(doc, exp, at)
		}
		ph.mu.Unlock()

		_, err := Resume(t.Context(), h, "t1", now)
		if err == nil {
			t.Fatal("Resume unexpectedly succeeded despite commit CAS write failure")
		}
		waitCondition(func() bool { return failedClear.Load() })
		mid, _ := ph.load()
		if ph.sendCount.Load() != 0 || mid.PersonalTurn == nil || !mid.PersonalTurn.SendPending ||
			len(mid.RecoveryOps) != 1 || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale {
			t.Fatalf("uncommitted failure left wrong state: sends=%d turn=%+v ops=%+v", ph.sendCount.Load(), mid.PersonalTurn, mid.RecoveryOps)
		}
		origEffectKey := mid.RecoveryOps[0].EffectKey

		// Poll must NOT expire uncommitted SendPending=true even after 20 minutes.
		if rec := Poll(t.Context(), ph, mid, now.Add(20*time.Minute)); rec != nil {
			t.Fatalf("Poll expired uncommitted SendPending turn: %+v", rec)
		}

		// ReconcileRecovery reclaims under the SAME original EffectKey and sends strictly once.
		if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second)); err != nil {
			// recoveryInProgressErr is expected while async sendTurn runs
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("ReconcileRecovery unexpected error: %v", err)
			}
		}
		waitCondition(func() bool {
			cur, _ := ph.load()
			return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
		})
		after, _ := ph.load()
		if ph.sendCount.Load() != 1 || after.PersonalTurn == nil || after.PersonalTurn.SessionKey != "check" ||
			after.RecoveryOps[0].EffectKey != origEffectKey || after.RecoveryOps[0].Stale ||
			after.RecoveryOps[0].DeliveredAt.IsZero() || after.RecoveryOps[0].DeliveredSession != "check" {
			t.Fatalf("did not recover and settle once under original key: sends=%d turn=%+v ops=%+v",
				ph.sendCount.Load(), after.PersonalTurn, after.RecoveryOps)
		}
	})

	t.Run("commit-cas-write-error-uncertain-actually-committed-sends-once", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
		p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
		ph, h := newHarness(t, p)

		// Simulate uncertain write error: DB commit SUCCEEDS (SendPending=false persisted) but returns error.
		var uncertainFired atomic.Bool
		sendEntered := make(chan struct{})
		releaseSend := make(chan struct{})
		var sendOnce sync.Once
		ph.onSend = func() {
			sendOnce.Do(func() { close(sendEntered) })
			<-releaseSend
		}
		ph.mu.Lock()
		ph.saveFn = func(doc *assistantwire.RolePipeline, exp int64, at time.Time) (*assistantwire.RolePipeline, error) {
			cur, _ := ph.load()
			if cur.PersonalTurn != nil && cur.PersonalTurn.SendPending && doc.PersonalTurn != nil && !doc.PersonalTurn.SendPending &&
				uncertainFired.CompareAndSwap(false, true) {
				if _, err := ph.save(doc, exp, at); err != nil {
					return nil, err
				}
				return nil, errors.New("connection dropped after commit")
			}
			return ph.save(doc, exp, at)
		}
		ph.mu.Unlock()

		resumeDone := make(chan error, 1)
		go func() {
			_, err := Resume(t.Context(), h, "t1", now)
			resumeDone <- err
		}()
		<-sendEntered

		// While committed in-flight, ReconcileRecovery must see SendPending=false and NOT reclaim/resend.
		_ = ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second))
		close(releaseSend)
		<-resumeDone
		waitCondition(func() bool {
			cur, _ := ph.load()
			return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
		})
		after, _ := ph.load()
		if !uncertainFired.Load() || ph.sendCount.Load() != 1 || after.PersonalTurn == nil || after.PersonalTurn.SessionKey != "check" ||
			after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale || after.RecoveryOps[0].DeliveredSession != "check" {
			t.Fatalf("uncertain committed write did not settle once: fired=%v sends=%d turn=%+v ops=%+v",
				uncertainFired.Load(), ph.sendCount.Load(), after.PersonalTurn, after.RecoveryOps)
		}
	})

	t.Run("process-restart-orphan-send-pending-reclaims-same-key", func(t *testing.T) {
		now := time.Now().UTC()
		p := testPipeline(t, 2)
		p.State = assistantwire.RolePipelineRunning
		p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
		p.PersonalTurn = &assistantwire.RolePersonalTurn{
			ID: "orphan-before-restart", StartedAt: now.Add(-30 * time.Minute),
			RecoveryKey: "eff-restart-1", SendPending: true,
		}
		p.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{
			Key: "op-restart-1", Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: 1,
			At: now.Add(-30 * time.Minute), Pending: true, DocCreatedAt: p.CreatedAt,
			EffectKey: "eff-restart-1", StageIndex: 0, StageID: p.Stages[0].ID, ReworkRounds: p.ReworkRounds,
		}}
		ph, h := newHarness(t, p)

		// PollTurn on >17m orphan SendPending turn must NOT expire or mark recovery op stale.
		PollTurn(t.Context(), ph, now)
		mid, _ := ph.load()
		if mid.PersonalTurn == nil || !mid.PersonalTurn.SendPending || !mid.RecoveryOps[0].Pending || mid.RecoveryOps[0].Stale {
			t.Fatalf("PollTurn expired restarted SendPending orphan: turn=%+v ops=%+v", mid.PersonalTurn, mid.RecoveryOps)
		}

		// ReconcileRecovery reclaims under the same original key and sends strictly once.
		_ = ReconcileRecovery(t.Context(), h, "t1", now)
		waitCondition(func() bool {
			cur, _ := ph.load()
			return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
		})
		after, _ := ph.load()
		if ph.sendCount.Load() != 1 || after.PersonalTurn == nil || after.PersonalTurn.ID == "orphan-before-restart" ||
			after.PersonalTurn.SessionKey != "check" || after.RecoveryOps[0].EffectKey != "eff-restart-1" ||
			after.RecoveryOps[0].Stale || after.RecoveryOps[0].DeliveredSession != "check" {
			t.Fatalf("restarted orphan did not recover once under same key: sends=%d turn=%+v ops=%+v",
				ph.sendCount.Load(), after.PersonalTurn, after.RecoveryOps)
		}
	})

	for _, winner := range []string{"reconcile-wins-cas", "original-wins-cas"} {
		t.Run("race-with-original-goroutine/"+winner, func(t *testing.T) {
			now := time.Now().UTC()
			p := testPipeline(t, 2)
			p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now.Add(-time.Minute)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check", Background: true}
			ph, h := newHarness(t, p)

			origBlocked := make(chan struct{})
			releaseOrig := make(chan struct{})
			var blockOnce sync.Once
			if winner == "reconcile-wins-cas" {
				// Pause original goroutine in Resolve (before commit CAS), let ReconcileRecovery win CAS and send.
				var resolveCalls atomic.Int32
				ph.onResolve = func() {
					if resolveCalls.Add(1) == 1 {
						blockOnce.Do(func() { close(origBlocked) })
						<-releaseOrig
					}
				}
			} else {
				// Let original goroutine win commit CAS (SendPending=false), pause in h.Send, then run ReconcileRecovery.
				ph.onSend = func() {
					blockOnce.Do(func() { close(origBlocked) })
					<-releaseOrig
				}
			}

			resumeDone := make(chan error, 1)
			go func() {
				_, err := Resume(t.Context(), h, "t1", now)
				resumeDone <- err
			}()
			<-origBlocked

			if winner == "reconcile-wins-cas" {
				// Wait until Resume's finishRecoveryOp releases its short claim lease while original sendTurn is still stuck in Resolve.
				waitCondition(func() bool {
					cur, _ := ph.load()
					return len(cur.RecoveryOps) == 1 && cur.RecoveryOps[0].ClaimUntil.IsZero()
				})
				// ReconcileRecovery reclaims turn-r, replaces it with turn-rr under same EffectKey, and settles.
				_ = ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second))
				waitCondition(func() bool {
					cur, _ := ph.load()
					return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
				})
				close(releaseOrig)
				<-resumeDone
			} else {
				// ReconcileRecovery sees SendPending=false and leaves the in-flight turn alone.
				_ = ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Second))
				close(releaseOrig)
				<-resumeDone
				waitCondition(func() bool {
					cur, _ := ph.load()
					return len(cur.RecoveryOps) == 1 && !cur.RecoveryOps[0].Pending
				})
			}

			after, _ := ph.load()
			if ph.sendCount.Load() != 1 || after.PersonalTurn == nil || after.PersonalTurn.SessionKey != "check" ||
				after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale || after.RecoveryOps[0].DeliveredSession != "check" {
				t.Fatalf("race (%s) violated exactly-once send: sends=%d turn=%+v ops=%+v",
					winner, ph.sendCount.Load(), after.PersonalTurn, after.RecoveryOps)
			}
		})
	}
}
