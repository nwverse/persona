package a2ahop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchlimit"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// admissionMemStore is a thread-safe in-memory a2aStore with unique (Owner, Request)
// creation semantics and optimistic revision CAS on updates.
type admissionMemStore struct {
	mu          sync.Mutex
	byID        map[string]assistantwire.A2ARow
	byReq       map[[2]string]string
	createCalls int
	inserted    int
}

func newAdmissionMemStore() *admissionMemStore {
	return &admissionMemStore{
		byID:  map[string]assistantwire.A2ARow{},
		byReq: map[[2]string]string{},
	}
}

func (m *admissionMemStore) A2ACreate(_ context.Context, row assistantwire.A2ARow) (*assistantwire.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createCalls++
	key := [2]string{row.Owner, row.Request}
	if existingID, ok := m.byReq[key]; ok {
		cp := m.byID[existingID]
		return &cp, nil
	}
	if row.Revision == 0 {
		row.Revision = 1
	}
	if row.Created.IsZero() {
		row.Created = time.Now().UTC()
	}
	m.byID[row.ID] = row
	m.byReq[key] = row.ID
	m.inserted++
	cp := row
	return &cp, nil
}

func (m *admissionMemStore) A2ARequest(_ context.Context, owner, request string) (*assistantwire.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byReq[[2]string{owner, request}]
	if !ok {
		return nil, nil
	}
	cp := m.byID[id]
	return &cp, nil
}

func (m *admissionMemStore) A2AGet(_ context.Context, id string) (*assistantwire.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.byID[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (m *admissionMemStore) A2AList(context.Context, string, string, string, string, string, string, bool, *time.Time, int) ([]assistantwire.A2ARow, error) {
	return nil, nil
}

func (m *admissionMemStore) A2ACount(context.Context, string, string, string, string, string, *time.Time) (int, error) {
	return 0, nil
}

func (m *admissionMemStore) A2AUpdate(_ context.Context, row *assistantwire.A2ARow, _ time.Time, _ *time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.byID[row.ID]
	if !ok || cur.Revision != row.Revision {
		return false, nil
	}
	row.Revision++
	m.byID[row.ID] = *row
	return true, nil
}

func (m *admissionMemStore) A2AClaim(context.Context, int) ([]assistantwire.A2ARow, error) {
	return nil, nil
}
func (m *admissionMemStore) A2AReady(context.Context, string, string) error { return nil }
func (m *admissionMemStore) A2ADispatches(context.Context, string, string, string, time.Time) ([]assistantwire.A2ARow, error) {
	return nil, nil
}
func (m *admissionMemStore) A2ALaunchesForTargets(context.Context, string, []string) ([]assistantwire.A2ARow, error) {
	return nil, nil
}

func (m *admissionMemStore) activeLaunchCount(owner string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, row := range m.byID {
		if row.Owner == owner && !relaypriority.A2ATerminal(row.State) {
			n++
		}
	}
	return n
}

func (m *admissionMemStore) snapshotCounts() (inserted, createCalls int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inserted, m.createCalls
}

type admissionTestDeps struct {
	*stopLossA2ADeps
	st             *admissionMemStore
	helloMu        sync.RWMutex
	helloCfg       assistantwire.Hello
	limit          atomic.Int32
	allowMachine   atomic.Bool
	workdirBlocked atomic.Bool
	ceilingMu      sync.RWMutex
	ceilingLevel   string
	ceilingSource  string
	allowSendErr   atomic.Value
	budgetCalls    atomic.Int32
	capacityCalls  atomic.Int32
	stopLossCalls  atomic.Int32
	taintCalls     atomic.Int32
	startCalls     atomic.Int32
	recordedMu     sync.Mutex
	recorded       []string
	forgotten      []string
	unknownStartFn func(error) bool
}

func newAdmissionTestDeps(st *admissionMemStore, limit int) *admissionTestDeps {
	d := &admissionTestDeps{
		stopLossA2ADeps: &stopLossA2ADeps{
			targetSess: proto.Session{
				SessionID: "target-1",
				MachineID: "box",
				Status:    proto.StatusIdle,
				State:     proto.StateIdle,
			},
		},
		st:            st,
		ceilingLevel:  "full",
		ceilingSource: "test",
	}
	d.limit.Store(int32(limit))
	d.allowMachine.Store(true)
	return d
}

func (d *admissionTestDeps) setCeiling(level, source string) {
	d.ceilingMu.Lock()
	d.ceilingLevel = level
	d.ceilingSource = source
	d.ceilingMu.Unlock()
}

func (d *admissionTestDeps) setLaunchAllowed(allowed bool) {
	d.helloMu.Lock()
	v := allowed
	d.helloCfg.Agents.A2A.Launch = &v
	d.helloMu.Unlock()
}

type admissionPlatformStore struct {
	platform.Store
	*admissionMemStore
}

func (d *admissionTestDeps) Store() platform.Store {
	if d.st == nil {
		return nil
	}
	return &admissionPlatformStore{admissionMemStore: d.st}
}
func (d *admissionTestDeps) Lang(context.Context) i18n.Lang { return i18n.En }
func (d *admissionTestDeps) Hello(context.Context) assistantwire.Hello {
	d.helloMu.RLock()
	defer d.helloMu.RUnlock()
	return d.helloCfg
}
func (d *admissionTestDeps) MachineKnown(_ context.Context, _ string) bool {
	return d.allowMachine.Load()
}
func (d *admissionTestDeps) AgentWorkdirBlocked(context.Context, Device, string) bool {
	return d.workdirBlocked.Load()
}
func (d *admissionTestDeps) CallerCapabilityCeiling(context.Context, string, string, ...bool) (string, string) {
	d.ceilingMu.RLock()
	defer d.ceilingMu.RUnlock()
	return d.ceilingLevel, d.ceilingSource
}
func (d *admissionTestDeps) CheckDispatchCapacity(_ context.Context, from Ref, _ time.Time, _ string) error {
	d.capacityCalls.Add(1)
	active := d.st.activeLaunchCount(a2aSessionCaller(from).Owner)
	lim := int(d.limit.Load())
	if active >= lim {
		return fmt.Errorf("active dispatch limit %d reached", lim)
	}
	return nil
}
func (d *admissionTestDeps) AdmitA2ALaunchBudget(_ context.Context, _ Ref, _ string) error {
	d.budgetCalls.Add(1)
	return nil
}
func (d *admissionTestDeps) AdmitA2AStopLoss(_ context.Context, _, _ Ref, _, _ string) error {
	d.stopLossCalls.Add(1)
	return nil
}
func (d *admissionTestDeps) PropagateA2ATaint(_ context.Context, _ Ref, _ *proto.ContentTaint, _ string, _ bool) *proto.ContentTaint {
	d.taintCalls.Add(1)
	return nil
}
func (d *admissionTestDeps) RecordSessionContentTaint(string, string, *proto.ContentTaint) {}
func (d *admissionTestDeps) RecordA2ASubagent(t *Task) {
	d.recordedMu.Lock()
	d.recorded = append(d.recorded, t.ID)
	d.recordedMu.Unlock()
}
func (d *admissionTestDeps) ForgetA2ASubagent(taskID string) {
	d.recordedMu.Lock()
	d.forgotten = append(d.forgotten, taskID)
	d.recordedMu.Unlock()
}
func (d *admissionTestDeps) A2ACanSendMessage(context.Context, Ref, Ref, string) error {
	if v := d.allowSendErr.Load(); v != nil {
		if err, ok := v.(error); ok {
			return err
		}
	}
	return nil
}
func (d *admissionTestDeps) StartResultUnknown(err error) bool {
	if d.unknownStartFn != nil {
		return d.unknownStartFn(err)
	}
	return false
}
func (d *admissionTestDeps) SendUnknown(error) bool { return false }
func (d *admissionTestDeps) StartResolved(context.Context, assistantwire.ResolvedLaunchWire, map[string]any, CustodyMeta) (proto.Session, error) {
	d.startCalls.Add(1)
	return proto.Session{SessionID: "unexpected-replay"}, nil
}
func (d *admissionTestDeps) SessionNow(context.Context, string, string) (proto.Session, bool, error) {
	return proto.Session{}, false, nil
}
func (d *admissionTestDeps) PublishSessions(string) {}
func (d *admissionTestDeps) NotifyMCPChanges()      {}

func TestAdmissionConcurrentLaunchDedupeRace(t *testing.T) {
	st := newAdmissionMemStore()
	deps := newAdmissionTestDeps(st, 1)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
	cfg := assistantwire.A2AConfig{}
	caller := Caller{Owner: "session:mac/parent-1", Ref: Ref{Machine: "mac", Session: "parent-1"}}
	to := Ref{Machine: "box"}

	const workers = 8
	var ready sync.WaitGroup
	ready.Add(workers)
	release := make(chan struct{})
	var prepareCalls atomic.Int32

	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			opts := SendOpts{
				PrepareLaunch: func(_ Device, _ *Launch) error {
					prepareCalls.Add(1)
					ready.Done()
					<-release
					return nil
				},
			}
			task, err := eng.A2AStart(t.Context(), st, cfg, caller, to, "launch-dedupe-1", "", "Inspect repo", true, &Launch{CWD: "/code/app", Pending: true}, opts)
			errs[idx] = err
			if task != nil {
				ids[idx] = task.ID
			}
		}(i)
	}
	ready.Wait()
	close(release)
	wg.Wait()

	firstID := ""
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if ids[i] == "" {
			t.Fatalf("worker %d returned empty task ID", i)
		}
		if firstID == "" {
			firstID = ids[i]
		} else if ids[i] != firstID {
			t.Fatalf("worker %d got task ID %q, want %q", i, ids[i], firstID)
		}
	}
	inserted, _ := st.snapshotCounts()
	if inserted != 1 {
		t.Fatalf("inserted = %d, want 1", inserted)
	}
	if got := deps.budgetCalls.Load(); got != 1 {
		t.Fatalf("AdmitA2ALaunchBudget calls = %d, want 1", got)
	}
	if got := deps.capacityCalls.Load(); got != 1 {
		t.Fatalf("CheckDispatchCapacity calls = %d, want 1", got)
	}

	// Conflicting payload with the same request ID must fail with ErrA2ADuplicate without re-running PrepareLaunch.
	beforePrep := prepareCalls.Load()
	_, err := eng.A2AStart(t.Context(), st, cfg, caller, to, "launch-dedupe-1", "", "Different prompt", true, &Launch{CWD: "/code/app", Pending: true}, SendOpts{
		PrepareLaunch: func(Device, *Launch) error {
			prepareCalls.Add(1)
			return nil
		},
	})
	if !errors.Is(err, ErrA2ADuplicate) {
		t.Fatalf("conflicting retry err = %v, want ErrA2ADuplicate", err)
	}
	if prepareCalls.Load() != beforePrep {
		t.Fatal("PrepareLaunch must not run on a duplicate request")
	}

	// Idempotent retry after launches are disabled and capacity is full must still return the original task.
	disabled := false
	disabledCfg := assistantwire.A2AConfig{Launch: &disabled}
	retry, err := eng.A2AStart(t.Context(), st, disabledCfg, caller, to, "launch-dedupe-1", "", "Inspect repo", true, &Launch{CWD: "/code/app", Pending: true}, SendOpts{
		PrepareLaunch: func(Device, *Launch) error {
			t.Fatal("PrepareLaunch must not run on an idempotent retry")
			return nil
		},
	})
	if err != nil || retry == nil || retry.ID != firstID {
		t.Fatalf("idempotent retry after policy change = (%+v, %v), want task %q", retry, err, firstID)
	}
}

func TestAdmissionContinueTaskDedupeAndOneShotConfirm(t *testing.T) {
	st := newAdmissionMemStore()
	deps := newAdmissionTestDeps(st, 4)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
	cfg := assistantwire.A2AConfig{}
	caller := Caller{Owner: "session:mac/parent-1", Ref: Ref{Machine: "mac", Session: "parent-1"}}
	target := Ref{Machine: "box", Session: "target-1"}

	// Seed a task waiting in input_required.
	task, err := eng.A2AStart(t.Context(), st, cfg, caller, target, "req-start-1", "", "Run checks", true, nil)
	if err != nil {
		t.Fatalf("A2AStart: %v", err)
	}
	// Drain initial start signal.
	select {
	case <-eng.a2aWake:
	default:
	}
	task.Events[0].Delivery = a2aDelivered
	task.Append(Event{ID: "ask-1", Kind: "status", State: Input, Text: "Which env?"})
	if err := eng.A2ASave(t.Context(), st, task); err != nil {
		t.Fatalf("A2ASave: %v", err)
	}
	select {
	case <-eng.a2aWake:
	default:
	}

	var confirmCalls int
	opts := ContinueOpts{
		ExpectedTarget:  &target,
		ExpectedContext: task.Context,
		CheckSendPolicy: true,
		Confirm: func(got Ref) error {
			confirmCalls++
			if got != target {
				t.Fatalf("Confirm target = %+v, want %+v", got, target)
			}
			return nil
		},
	}

	// Wrong target or context fails before confirmation.
	wrongTarget := Ref{Machine: "box", Session: "other"}
	if _, err := eng.A2AContinueTask(t.Context(), st, cfg, caller, task.ID, "ans-1", "staging", ContinueOpts{ExpectedTarget: &wrongTarget}); !errors.Is(err, ErrA2ANotFound) {
		t.Fatalf("wrong target err = %v, want ErrA2ANotFound", err)
	}
	if _, err := eng.A2AContinueTask(t.Context(), st, cfg, caller, task.ID, "ans-1", "staging", ContinueOpts{ExpectedContext: "wrong-ctx"}); !errors.Is(err, ErrA2AInvalid) {
		t.Fatalf("wrong context err = %v, want ErrA2AInvalid", err)
	}

	// First continue confirms once, commits once, and triggers wake signal.
	continued, err := eng.A2AContinueTask(t.Context(), st, cfg, caller, task.ID, "ans-1", "staging", opts)
	if err != nil {
		t.Fatalf("first A2AContinueTask: %v", err)
	}
	if confirmCalls != 1 {
		t.Fatalf("confirmCalls = %d, want 1", confirmCalls)
	}
	if continued.State != a2aSubmitted {
		t.Fatalf("continued.State = %q, want %q", continued.State, a2aSubmitted)
	}
	select {
	case <-eng.a2aWake:
	default:
		t.Fatal("expected A2AContinueTask commit to signal delivery loop")
	}
	eventCount := len(continued.Events)

	// Identical retry must be idempotent: zero extra Confirm calls, zero duplicate events.
	retried, err := eng.A2AContinueTask(t.Context(), st, cfg, caller, task.ID, "ans-1", "staging", opts)
	if err != nil {
		t.Fatalf("retry A2AContinueTask: %v", err)
	}
	if confirmCalls != 1 {
		t.Fatalf("confirmCalls after retry = %d, want 1", confirmCalls)
	}
	if len(retried.Events) != eventCount {
		t.Fatalf("retry grew events from %d to %d", eventCount, len(retried.Events))
	}

	// Conflicting text with the same message_id returns ErrA2ADuplicate without re-confirming.
	if _, err := eng.A2AContinueTask(t.Context(), st, cfg, caller, task.ID, "ans-1", "production", opts); !errors.Is(err, ErrA2ADuplicate) {
		t.Fatalf("conflicting continue err = %v, want ErrA2ADuplicate", err)
	}
	if confirmCalls != 1 {
		t.Fatalf("confirmCalls after conflicting retry = %d, want 1", confirmCalls)
	}
}

func TestAdmissionFinishDispatchNoReplayOnUnknownOrDefiniteFailure(t *testing.T) {
	errAmbiguous := errors.New("rpc timeout after send")

	t.Run("unknown start transitions to uncertain and A2ALaunch does not replay", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		deps.unknownStartFn = func(err error) bool { return errors.Is(err, errAmbiguous) }
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		task := a2aTask{
			A2ARow: assistantwire.A2ARow{
				ID: "disp-unknown-1", Owner: "session:mac/parent-1", Request: "req-u1", Context: "ctx-u1",
				TargetMachine: "box", TargetSession: "reserved-sid-1", SourceMachine: "mac", SourceSession: "parent-1",
			},
			TaskBody: a2aBody{
				Wake:   true,
				Launch: &Launch{CWD: "/code/app", Dispatch: true, Pending: true, Subagent: true},
			},
		}
		task.Append(Event{ID: "req-u1", Kind: "message", Text: "work", State: a2aSubmitted, Delivery: a2aSending, Attempted: time.Now().UTC()})
		committed, created, err := eng.commitNewTask(t.Context(), st, &task, task.Target(), "", "work", true, task.Launch, SendOpts{})
		if err != nil || !created {
			t.Fatalf("commitNewTask = (%+v, %v, %v)", committed, created, err)
		}

		eng.FinishDispatch(t.Context(), &DispatchStart{Store: st, Task: committed}, proto.Session{}, true, errAmbiguous)

		after, err := DecodeA2A(st.A2AGet(t.Context(), committed.ID))
		if err != nil || after == nil {
			t.Fatalf("A2AGet: %v", err)
		}
		if after.Events[0].Delivery != a2aUncertain {
			t.Fatalf("Delivery = %q, want %q", after.Events[0].Delivery, a2aUncertain)
		}
		if !after.Launch.Pending {
			t.Fatal("Launch.Pending must remain true while reconciling uncertain start")
		}
		// Running A2ALaunch on an uncertain row must probe sessionNow and never call StartResolved again.
		if err := eng.A2ALaunch(t.Context(), st, after); err != nil {
			t.Fatalf("A2ALaunch: %v", err)
		}
		if deps.startCalls.Load() != 0 {
			t.Fatalf("A2ALaunch replayed StartResolved %d times on uncertain dispatch", deps.startCalls.Load())
		}
	})

	t.Run("definite failure discards event, clears pending, forgets subagent, and is idempotent", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		task := a2aTask{
			A2ARow: assistantwire.A2ARow{
				ID: "disp-fail-1", Owner: "session:mac/parent-1", Request: "req-f1", Context: "ctx-f1",
				TargetMachine: "box", TargetSession: "reserved-sid-2", SourceMachine: "mac", SourceSession: "parent-1",
			},
			TaskBody: a2aBody{
				Wake:   true,
				Launch: &Launch{CWD: "/code/app", Dispatch: true, Pending: true, Subagent: true},
			},
		}
		task.Append(Event{ID: "req-f1", Kind: "message", Text: "work", State: a2aSubmitted, Delivery: a2aSending, Attempted: time.Now().UTC()})
		committed, created, err := eng.commitNewTask(t.Context(), st, &task, task.Target(), "", "work", true, task.Launch, SendOpts{})
		if err != nil || !created {
			t.Fatalf("commitNewTask = (%+v, %v, %v)", committed, created, err)
		}

		start := &DispatchStart{Store: st, Task: committed}
		eng.FinishDispatch(t.Context(), start, proto.Session{}, true, errors.New("permission denied"))
		// Second FinishDispatch must be an idempotent no-op.
		eng.FinishDispatch(t.Context(), start, proto.Session{}, true, errors.New("permission denied"))

		after, err := DecodeA2A(st.A2AGet(t.Context(), committed.ID))
		if err != nil || after == nil {
			t.Fatalf("A2AGet: %v", err)
		}
		if after.State != a2aFailed {
			t.Fatalf("State = %q, want %q", after.State, a2aFailed)
		}
		if after.Launch.Pending {
			t.Fatal("Launch.Pending must be false after definite failure")
		}
		if after.Events[0].Delivery != a2aDiscarded {
			t.Fatalf("Events[0].Delivery = %q, want %q", after.Events[0].Delivery, a2aDiscarded)
		}
		if len(after.Events) != 2 {
			t.Fatalf("len(Events) = %d, want 2 (no duplicate failure status)", len(after.Events))
		}
		if !strings.Contains(after.Events[1].Text, "permission denied") {
			t.Fatalf("failure event text = %q, want permission denied reason", after.Events[1].Text)
		}
		deps.recordedMu.Lock()
		forgotten := append([]string(nil), deps.forgotten...)
		deps.recordedMu.Unlock()
		if len(forgotten) != 1 || forgotten[0] != committed.ID {
			t.Fatalf("forgotten subagents = %v, want [%s]", forgotten, committed.ID)
		}
	})
}

func TestAdmissionSharedCapacityAcrossA2AAndDispatchRace(t *testing.T) {
	st := newAdmissionMemStore()
	deps := newAdmissionTestDeps(st, 1)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
	cfg := assistantwire.A2AConfig{}
	from := Ref{Machine: "mac", Session: "parent-1"}
	caller := Caller{Owner: "session:mac/parent-1", Ref: from}

	startGate := make(chan struct{})
	var a2aTask *Task
	var a2aErr error
	var dispStart *DispatchStart
	var dispExisting bool
	var dispErr error

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		a2aTask, a2aErr = eng.A2AStart(t.Context(), st, cfg, caller, Ref{Machine: "box"}, "race-a2a-1", "", "via a2a_send", true, &Launch{CWD: "/code/app", Pending: true})
	}()
	go func() {
		defer wg.Done()
		<-startGate
		dispStart, dispExisting, dispErr = eng.AdmitDispatch(t.Context(), from, "box", "race-disp-1", "via dispatch_start", Launch{CWD: "/code/app"}, time.Now().UTC(), nil, dispatchlimit.SurfaceDispatch)
	}()
	close(startGate)
	wg.Wait()

	a2aOK := a2aErr == nil && a2aTask != nil
	dispOK := dispErr == nil && dispStart != nil && !dispExisting
	if a2aOK == dispOK {
		t.Fatalf("expected exactly one admitted launch across A2AStart and AdmitDispatch: a2a=(%v, %v) disp=(%v, existing=%v, %v)",
			a2aOK, a2aErr, dispOK, dispExisting, dispErr)
	}
	rejectedErr := a2aErr
	if a2aOK {
		rejectedErr = dispErr
	}
	if rejectedErr == nil || !strings.Contains(rejectedErr.Error(), "active dispatch limit 1 reached") {
		t.Fatalf("rejected path err = %v, want capacity rejection", rejectedErr)
	}
	inserted, _ := st.snapshotCounts()
	if inserted != 1 {
		t.Fatalf("inserted rows = %d, want 1", inserted)
	}
	if got := deps.budgetCalls.Load(); got != 1 {
		t.Fatalf("budget reservations = %d, want 1 (rejected launch must not consume budget)", got)
	}
}

func TestAdmissionConcurrentDispatchDedupeAndNoBudgetLeakOnInvalid(t *testing.T) {
	st := newAdmissionMemStore()
	deps := newAdmissionTestDeps(st, 2)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
	from := Ref{Machine: "mac", Session: "parent-1"}

	// Invalid requestID must fail before consuming workflow budget or creating a row.
	if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "bad id with spaces", "work", Launch{CWD: "/code/app"}, time.Now().UTC(), nil, dispatchlimit.SurfaceDispatch); !errors.Is(err, ErrA2AInvalid) {
		t.Fatalf("invalid requestID err = %v, want ErrA2AInvalid", err)
	}
	if got := deps.budgetCalls.Load(); got != 0 {
		t.Fatalf("invalid requestID consumed budget %d times", got)
	}

	// Disallowed target machine must fail before consuming workflow budget.
	deps.allowMachine.Store(false)
	if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "disallowed-1", "work", Launch{CWD: "/code/app"}, time.Now().UTC(), nil, dispatchlimit.SurfaceDispatch); !errors.Is(err, ErrA2AUnavailable) {
		t.Fatalf("disallowed endpoint err = %v, want ErrA2AUnavailable", err)
	}
	if got := deps.budgetCalls.Load(); got != 0 {
		t.Fatalf("disallowed endpoint consumed budget %d times", got)
	}
	deps.allowMachine.Store(true)

	// Concurrent retries of the same dispatch request ID must admit once and return existing for the rest.
	const workers = 8
	gate := make(chan struct{})
	starts := make([]*DispatchStart, workers)
	existing := make([]bool, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-gate
			starts[idx], existing[idx], errs[idx] = eng.AdmitDispatch(t.Context(), from, "box", "disp-dedupe-1", "inspect build", Launch{CWD: "/code/app"}, time.Now().UTC(), nil, dispatchlimit.SurfaceDispatch)
		}(i)
	}
	close(gate)
	wg.Wait()

	freshCount := 0
	firstID := ""
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if starts[i] == nil || starts[i].Task == nil {
			t.Fatalf("worker %d returned nil task", i)
		}
		if !existing[i] {
			freshCount++
		}
		if firstID == "" {
			firstID = starts[i].Task.ID
		} else if starts[i].Task.ID != firstID {
			t.Fatalf("worker %d task ID = %q, want %q", i, starts[i].Task.ID, firstID)
		}
	}
	if freshCount != 1 {
		t.Fatalf("fresh admissions = %d, want 1", freshCount)
	}
	inserted, _ := st.snapshotCounts()
	if inserted != 1 {
		t.Fatalf("inserted = %d, want 1", inserted)
	}
	if got := deps.budgetCalls.Load(); got != 1 {
		t.Fatalf("budgetCalls = %d, want 1", got)
	}

	// Conflicting prompt with the same request ID must fail with ErrA2ADuplicate.
	if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "disp-dedupe-1", "different prompt", Launch{CWD: "/code/app"}, time.Now().UTC(), nil, dispatchlimit.SurfaceDispatch); !errors.Is(err, ErrA2ADuplicate) {
		t.Fatalf("conflicting dispatch retry err = %v, want ErrA2ADuplicate", err)
	}
}

func TestAdmissionRevalidatesPolicyAfterPrepareLaunchRace(t *testing.T) {
	caller := Caller{Owner: "session:mac/parent-1", Ref: Ref{Machine: "mac", Session: "parent-1"}}
	to := Ref{Machine: "box"}
	cfg := assistantwire.A2AConfig{}
	bypassProof := proto.SourcePermission{
		At:         time.Now().UTC(),
		Session:    caller.Ref.Session,
		Generation: "gen-1",
		Class:      "bypass",
		Digest:     proto.SourceCallDigest("a2a_send", []byte(`{}`)),
	}
	waitEntered := func(t *testing.T, entered, done <-chan struct{}, errPtr *error) {
		t.Helper()
		select {
		case <-entered:
		case <-done:
			t.Fatalf("A2AStart returned before PrepareLaunch: %v", *errPtr)
		}
	}

	assertNoSideEffects := func(t *testing.T, st *admissionMemStore, deps *admissionTestDeps, eng *Engine) {
		t.Helper()
		inserted, createCalls := st.snapshotCounts()
		if inserted != 0 || createCalls != 0 {
			t.Fatalf("store counts = (inserted=%d, createCalls=%d), want (0, 0)", inserted, createCalls)
		}
		if got := deps.budgetCalls.Load(); got != 0 {
			t.Fatalf("AdmitA2ALaunchBudget calls = %d, want 0", got)
		}
		if got := deps.capacityCalls.Load(); got != 0 {
			t.Fatalf("CheckDispatchCapacity calls = %d, want 0", got)
		}
		if got := deps.stopLossCalls.Load(); got != 0 {
			t.Fatalf("AdmitA2AStopLoss calls = %d, want 0", got)
		}
		deps.recordedMu.Lock()
		recCount := len(deps.recorded)
		deps.recordedMu.Unlock()
		if recCount != 0 {
			t.Fatalf("recorded subagents = %d, want 0", recCount)
		}
		select {
		case <-eng.a2aWake:
			t.Fatal("rejected launch must not signal delivery loop")
		default:
		}
	}

	t.Run("workdir blocked during confirmation fails closed", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		entered := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		var task *Task
		var err error
		go func() {
			defer close(done)
			task, err = eng.A2AStart(t.Context(), st, cfg, caller, to, "reval-dir-1", "", "Inspect repo", true,
				&Launch{CWD: "/code/app", Pending: true},
				SendOpts{
					PrepareLaunch: func(Device, *Launch) error {
						close(entered)
						<-resume
						return nil
					},
				})
		}()

		waitEntered(t, entered, done, &err)
		deps.workdirBlocked.Store(true)
		close(resume)
		<-done

		if !errors.Is(err, ErrA2ATrackDir) || task != nil {
			t.Fatalf("A2AStart = (%+v, %v), want (nil, ErrA2ATrackDir)", task, err)
		}
		assertNoSideEffects(t, st, deps, eng)
	})

	t.Run("permission mode fails closed when caller ceiling downgrades during confirmation", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		deps.setCeiling("full", "session_mode")
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
		ctx := devicewire.WithSourcePermission(t.Context(), bypassProof)

		entered := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		var task *Task
		var err error
		go func() {
			defer close(done)
			task, err = eng.A2AStart(ctx, st, cfg, caller, to, "reval-perm-1", "", "Apply patch", true,
				&Launch{CWD: "/code/app", PermissionMode: "bypassPermissions", Pending: true},
				SendOpts{
					PrepareLaunch: func(_ Device, launch *Launch) error {
						launch.Resolved = &assistantwire.ResolvedLaunchWire{LegacyMode: launch.PermissionMode}
						close(entered)
						<-resume
						return nil
					},
				})
		}()

		waitEntered(t, entered, done, &err)
		deps.setCeiling("workspace", "session_mode")
		close(resume)
		<-done

		if !errors.Is(err, ErrA2AInvalid) || task != nil {
			t.Fatalf("A2AStart = (%+v, %v), want (nil, ErrA2AInvalid)", task, err)
		}
		assertNoSideEffects(t, st, deps, eng)
	})

	t.Run("resolved capability fails closed when caller ceiling downgrades during confirmation", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		deps.setCeiling("full", "session_mode")
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		entered := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		var task *Task
		var err error
		go func() {
			defer close(done)
			task, err = eng.A2AStart(t.Context(), st, cfg, caller, to, "reval-cap-1", "", "Edit files", true,
				&Launch{CWD: "/code/app", Capability: "full", Pending: true},
				SendOpts{
					PrepareLaunch: func(_ Device, launch *Launch) error {
						launch.Resolved = &assistantwire.ResolvedLaunchWire{Capability: "full", LegacyMode: "bypassPermissions"}
						close(entered)
						<-resume
						return nil
					},
				})
		}()

		waitEntered(t, entered, done, &err)
		deps.setCeiling("readonly", "session_mode")
		close(resume)
		<-done

		if !errors.Is(err, ErrA2AInvalid) || task != nil {
			t.Fatalf("A2AStart = (%+v, %v), want (nil, ErrA2AInvalid)", task, err)
		}
		assertNoSideEffects(t, st, deps, eng)
	})

	t.Run("downgraded ceiling is refreshed on permitted readonly launch", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		deps.setCeiling("full", "assistant_default")
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		entered := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		var task *Task
		var err error
		go func() {
			defer close(done)
			task, err = eng.A2AStart(t.Context(), st, cfg, caller, to, "reval-refresh-1", "", "Inspect repo", true,
				&Launch{CWD: "/code/app", PermissionMode: "plan", Pending: true},
				SendOpts{
					PrepareLaunch: func(_ Device, launch *Launch) error {
						launch.Resolved = &assistantwire.ResolvedLaunchWire{Capability: "readonly", LegacyMode: "plan"}
						close(entered)
						<-resume
						return nil
					},
				})
		}()

		waitEntered(t, entered, done, &err)
		deps.setCeiling("readonly", "session_mode")
		close(resume)
		<-done

		if err != nil || task == nil || task.Launch == nil {
			t.Fatalf("A2AStart = (%+v, %v), want committed readonly launch", task, err)
		}
		if task.Launch.CallerCeiling != "readonly" || task.Launch.CallerCeilingSource != "session_mode" {
			t.Fatalf("persisted caller ceiling = (%q, %q), want (readonly, session_mode)",
				task.Launch.CallerCeiling, task.Launch.CallerCeilingSource)
		}
	})

	t.Run("launch disabled during confirmation fails closed", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

		entered := make(chan struct{})
		resume := make(chan struct{})
		done := make(chan struct{})
		var task *Task
		var err error
		go func() {
			defer close(done)
			task, err = eng.A2AStart(t.Context(), st, cfg, caller, to, "reval-disabled-1", "", "Inspect repo", true,
				&Launch{CWD: "/code/app", Pending: true},
				SendOpts{
					PrepareLaunch: func(Device, *Launch) error {
						close(entered)
						<-resume
						return nil
					},
				})
		}()

		waitEntered(t, entered, done, &err)
		deps.setLaunchAllowed(false)
		close(resume)
		<-done

		if !errors.Is(err, ErrA2ALaunchDisabled) || task != nil {
			t.Fatalf("A2AStart = (%+v, %v), want (nil, ErrA2ALaunchDisabled)", task, err)
		}
		assertNoSideEffects(t, st, deps, eng)
	})

	t.Run("concurrent idempotent retry still succeeds after policy tightens", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newAdmissionTestDeps(st, 2)
		deps.setCeiling("full", "session_mode")
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})
		ctx := devicewire.WithSourcePermission(t.Context(), bypassProof)

		entered1, entered2 := make(chan struct{}), make(chan struct{})
		resume1, resume2 := make(chan struct{}), make(chan struct{})
		done1, done2 := make(chan struct{}), make(chan struct{})
		var task1, task2 *Task
		var err1, err2 error

		go func() {
			defer close(done1)
			task1, err1 = eng.A2AStart(ctx, st, cfg, caller, to, "reval-retry-1", "", "Apply patch", true,
				&Launch{CWD: "/code/app", PermissionMode: "bypassPermissions", Pending: true},
				SendOpts{
					PrepareLaunch: func(Device, *Launch) error {
						close(entered1)
						<-resume1
						return nil
					},
				})
		}()
		go func() {
			defer close(done2)
			task2, err2 = eng.A2AStart(ctx, st, cfg, caller, to, "reval-retry-1", "", "Apply patch", true,
				&Launch{CWD: "/code/app", PermissionMode: "bypassPermissions", Pending: true},
				SendOpts{
					PrepareLaunch: func(Device, *Launch) error {
						close(entered2)
						<-resume2
						return nil
					},
				})
		}()

		waitEntered(t, entered1, done1, &err1)
		waitEntered(t, entered2, done2, &err2)
		close(resume1)
		<-done1
		if err1 != nil || task1 == nil {
			t.Fatalf("first launch = (%+v, %v), want success", task1, err1)
		}

		deps.workdirBlocked.Store(true)
		deps.setCeiling("readonly", "session_mode")
		close(resume2)
		<-done2

		if err2 != nil || task2 == nil || task2.ID != task1.ID {
			t.Fatalf("concurrent retry = (%+v, %v), want task %q", task2, err2, task1.ID)
		}
		inserted, _ := st.snapshotCounts()
		if inserted != 1 || deps.budgetCalls.Load() != 1 {
			t.Fatalf("inserted=%d budgetCalls=%d, want 1/1", inserted, deps.budgetCalls.Load())
		}
	})
}
