package a2ahop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakePhysicalLaunchDevices struct {
	mu          sync.Mutex
	summaries   map[string]devices.Summary
	machines    map[string]*proto.Machine
	samples     map[string]*proto.MetricSample
	connectedAt map[string]time.Time
}

func (f *fakePhysicalLaunchDevices) Summary(id string) (devices.Summary, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.summaries[id]
	return s, ok
}

func (f *fakePhysicalLaunchDevices) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.machines[id], f.samples[id], nil
}

func (f *fakePhysicalLaunchDevices) ConnectedAt(id string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connectedAt[id]
}

type launchPrecheckDeps struct {
	*admissionTestDeps
	mu      sync.Mutex
	dev     Device
	hasDev  bool
	phys    *fakePhysicalLaunchDevices
	startFn func() (proto.Session, error)
}

func newLaunchPrecheckDeps(st *admissionMemStore, dev Device, phys *fakePhysicalLaunchDevices) *launchPrecheckDeps {
	return &launchPrecheckDeps{
		admissionTestDeps: newAdmissionTestDeps(st, 4),
		dev:               dev,
		hasDev:            true,
		phys:              phys,
	}
}

func (d *launchPrecheckDeps) MachineByName(context.Context, string) (Device, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dev, d.hasDev
}

func (d *launchPrecheckDeps) PhysicalDevices() any {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.phys == nil {
		return nil
	}
	return d.phys
}

func (d *launchPrecheckDeps) RunCtx() context.Context                       { return context.Background() }
func (d *launchPrecheckDeps) Models() *models.Component                     { return &models.Component{} }
func (d *launchPrecheckDeps) NodeExecutable(context.Context, string) string { return "" }
func (d *launchPrecheckDeps) FleetOn() bool                                 { return false }
func (d *launchPrecheckDeps) Logf(string, ...any)                           {}

func (d *launchPrecheckDeps) StartResolved(context.Context, assistantwire.ResolvedLaunchWire, map[string]any, CustodyMeta) (proto.Session, error) {
	d.startCalls.Add(1)
	d.mu.Lock()
	fn := d.startFn
	d.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return proto.Session{SessionID: "started-1"}, nil
}

func makePendingLaunchTask(t *testing.T, st *admissionMemStore, id, machine string) *a2aTask {
	t.Helper()
	task := &a2aTask{
		A2ARow: db.A2ARow{
			ID:            id,
			Owner:         "session:mac/parent-1",
			Request:       "req-" + id,
			Context:       "ctx-" + id,
			TargetMachine: machine,
			TargetSession: "reserved-" + id,
			SourceMachine: "mac",
			SourceSession: "parent-1",
			State:         a2aSubmitted,
		},
		TaskBody: a2aBody{
			Wake: true,
			Launch: &a2aLaunch{
				CWD:      "/tmp/work",
				Pending:  true,
				Subagent: true,
				Resolved: &assistantwire.ResolvedLaunchWire{
					Machine: wireids.MachineID(machine),
				},
			},
		},
	}
	task.Append(a2aEvent{ID: "req-" + id, Kind: "message", Text: "hello", State: a2aSubmitted, Delivery: a2aQueued})
	raw, err := json.Marshal(task.TaskBody)
	if err != nil {
		t.Fatal(err)
	}
	task.Body = raw
	row, err := st.A2ACreate(t.Context(), task.A2ARow)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeA2A(row, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestA2ALaunchAndAdmitDispatchRejectOfflineOrSilentPhysicalTarget(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	from := Ref{Machine: "mac", Session: "parent-1"}

	t.Run("online but unreachable device is rejected and held", func(t *testing.T) {
		st := newAdmissionMemStore()
		deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Online: true, Reachable: false}, nil)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

		if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "req-unreach", "run", a2aLaunch{CWD: "/tmp"}, now, nil, "dispatch"); err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("AdmitDispatch = %v, want offline error", err)
		}

		task := makePendingLaunchTask(t, st, "task-unreach", "box")
		if err := eng.A2ALaunch(t.Context(), st, task); err != nil {
			t.Fatalf("A2ALaunch: %v", err)
		}
		if deps.startCalls.Load() != 0 {
			t.Fatalf("startCalls = %d, want 0", deps.startCalls.Load())
		}
		got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.State != a2aSubmitted || !got.Launch.Pending || got.Events[0].Delivery != a2aQueued || got.Events[0].DeliveryReason != a2aComputerOfflineWaitingReason {
			t.Fatalf("expected held offline launch, got state=%q pending=%v delivery=%q reason=%q", got.State, got.Launch.Pending, got.Events[0].Delivery, got.Events[0].DeliveryReason)
		}
	})

	t.Run("physically offline root with projected online hub device is rejected and held", func(t *testing.T) {
		st := newAdmissionMemStore()
		phys := &fakePhysicalLaunchDevices{
			summaries: map[string]devices.Summary{
				"box": {ID: "box", Name: "Box", Online: false, Reachable: false},
			},
		}
		deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Online: true, Reachable: true}, phys)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

		if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "req-phys-off", "run", a2aLaunch{CWD: "/tmp"}, now, nil, "dispatch"); err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("AdmitDispatch = %v, want offline error", err)
		}

		task := makePendingLaunchTask(t, st, "task-phys-off", "box")
		if err := eng.A2ALaunch(t.Context(), st, task); err != nil {
			t.Fatalf("A2ALaunch: %v", err)
		}
		if deps.startCalls.Load() != 0 {
			t.Fatalf("startCalls = %d, want 0", deps.startCalls.Load())
		}
		got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.State != a2aSubmitted || !got.Launch.Pending || got.Events[0].Delivery != a2aQueued || got.Events[0].DeliveryReason != a2aComputerOfflineWaitingReason {
			t.Fatalf("expected held offline launch, got state=%q pending=%v delivery=%q reason=%q", got.State, got.Launch.Pending, got.Events[0].Delivery, got.Events[0].DeliveryReason)
		}
	})

	t.Run("never-sampled silent node is rejected by AdmitDispatch and held by A2ALaunch", func(t *testing.T) {
		st := newAdmissionMemStore()
		phys := &fakePhysicalLaunchDevices{
			summaries: map[string]devices.Summary{
				"box": {ID: "box", Name: "Box", Online: true, Reachable: true},
			},
			connectedAt: map[string]time.Time{
				"box": now.Add(-5 * time.Minute),
			},
		}
		deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Online: true, Reachable: true}, phys)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

		if _, _, err := eng.AdmitDispatch(t.Context(), from, "box", "req-silent", "run", a2aLaunch{CWD: "/tmp"}, now, nil, "dispatch"); err == nil || !strings.Contains(err.Error(), "cannot confirm the status") {
			t.Fatalf("AdmitDispatch = %v, want unresponsive/cannot-confirm error", err)
		}

		task := makePendingLaunchTask(t, st, "task-silent", "box")
		if err := eng.A2ALaunch(t.Context(), st, task); err != nil {
			t.Fatalf("A2ALaunch: %v", err)
		}
		if deps.startCalls.Load() != 0 {
			t.Fatalf("startCalls = %d, want 0", deps.startCalls.Load())
		}
		got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.State != a2aSubmitted || !got.Launch.Pending || got.Events[0].Delivery != a2aQueued {
			t.Fatalf("expected held silent launch, got state=%q pending=%v delivery=%q", got.State, got.Launch.Pending, got.Events[0].Delivery)
		}
	})

	t.Run("removed physical host pure logical alias is rejected by AdmitDispatch, ValidateLaunchTarget, and held by A2ALaunch", func(t *testing.T) {
		st := newAdmissionMemStore()
		phys := &fakePhysicalLaunchDevices{
			summaries: map[string]devices.Summary{
				"online-host": {ID: "online-host", Name: "OnlineHost", Online: true, Reachable: true},
			},
		}
		deps := newLaunchPrecheckDeps(st, Device{ID: "removed-root", Name: "Removed", Home: "/home/u", Online: true, Reachable: true}, phys)
		eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

		if _, _, err := eng.AdmitDispatch(t.Context(), from, "removed-root", "req-removed", "run", a2aLaunch{CWD: "/tmp"}, now, nil, "dispatch"); err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("AdmitDispatch = %v, want offline error", err)
		}

		if _, err := ValidateLaunchTarget(eng, t.Context(), assistantwire.A2AConfig{}, from, Ref{Machine: "removed-root"}, "", &a2aLaunch{CWD: "/tmp"}); !errors.Is(err, ErrA2AUnavailable) {
			t.Fatalf("ValidateLaunchTarget = %v, want ErrA2AUnavailable", err)
		}

		task := makePendingLaunchTask(t, st, "task-removed", "removed-root")
		if err := eng.A2ALaunch(t.Context(), st, task); err != nil {
			t.Fatalf("A2ALaunch: %v", err)
		}
		if deps.startCalls.Load() != 0 {
			t.Fatalf("startCalls = %d, want 0", deps.startCalls.Load())
		}
		got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.State != a2aSubmitted || !got.Launch.Pending || got.Events[0].Delivery != a2aQueued || got.Events[0].DeliveryReason != a2aComputerOfflineWaitingReason {
			t.Fatalf("expected held launch for removed physical host, got state=%q pending=%v delivery=%q reason=%q", got.State, got.Launch.Pending, got.Events[0].Delivery, got.Events[0].DeliveryReason)
		}
	})
}

func TestA2ALaunchExpiresAfterRestartEvenWhenTargetRecoversOnline(t *testing.T) {
	now := time.Now().UTC()
	st := newAdmissionMemStore()
	phys := &fakePhysicalLaunchDevices{
		summaries: map[string]devices.Summary{
			"box": {ID: "box", Name: "Box", Online: true, Reachable: true},
		},
		samples: map[string]*proto.MetricSample{
			"box": {T: now.Add(-5 * time.Second).Unix()},
		},
		connectedAt: map[string]time.Time{
			"box": now.Add(-2 * time.Minute),
		},
	}
	deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Online: true, Reachable: true}, phys)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

	task := &a2aTask{
		A2ARow: db.A2ARow{
			ID:            "task-expired-restart",
			Owner:         "session:mac/parent-1",
			Request:       "req-expired-restart",
			Context:       "ctx-expired-restart",
			TargetMachine: "box",
			TargetSession: "reserved-expired",
			SourceMachine: "mac",
			SourceSession: "parent-1",
			State:         a2aSubmitted,
		},
		TaskBody: a2aBody{
			Wake: true,
			Launch: &a2aLaunch{
				CWD:      "/tmp/work",
				Pending:  true,
				Subagent: true,
				Resolved: &assistantwire.ResolvedLaunchWire{
					Machine: wireids.MachineID("box"),
				},
			},
		},
	}
	task.Append(a2aEvent{
		ID:             "req-expired-restart",
		Kind:           "message",
		Text:           "hello",
		State:          a2aSubmitted,
		Delivery:       a2aQueued,
		WaitingSince:   now.Add(-a2aConfirmFor - time.Minute),
		DeliveryReason: a2aComputerOfflineWaitingReason,
	})
	raw, err := json.Marshal(task.TaskBody)
	if err != nil {
		t.Fatal(err)
	}
	task.Body = raw
	row, err := st.A2ACreate(t.Context(), task.A2ARow)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := DecodeA2A(row, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.A2ALaunch(t.Context(), st, loaded); err != nil {
		t.Fatalf("A2ALaunch: %v", err)
	}
	if deps.startCalls.Load() != 0 {
		t.Fatalf("expired launch started %d times after target recovered online, want 0", deps.startCalls.Load())
	}
	got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got.State != a2aFailed || got.Launch.Pending || got.Events[0].Delivery != a2aDiscarded {
		t.Fatalf("want expired failed launch, got state=%q pending=%v delivery=%q", got.State, got.Launch.Pending, got.Events[0].Delivery)
	}
	last := got.Events[len(got.Events)-1]
	if last.State != a2aFailed || !strings.Contains(last.Text, "ten minutes") {
		t.Fatalf("want expiration failure message, got %+v", last)
	}
	deps.recordedMu.Lock()
	forgotten := append([]string(nil), deps.forgotten...)
	deps.recordedMu.Unlock()
	if len(forgotten) != 1 || forgotten[0] != task.ID {
		t.Fatalf("forgotten subagents = %v, want [%s]", forgotten, task.ID)
	}
}

func TestA2AExpireDeliveryPreservesLaunchedSubagentOnFollowUpTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending bool
		events  []a2aEvent
		idx     int
	}{
		{
			name:    "follow-up message timeout on already-launched subagent keeps parent-child link",
			pending: false,
			events: []a2aEvent{
				{Seq: 1, ID: "ev-launch", Kind: "message", Text: "Start child", Delivery: a2aDelivered},
				{
					Seq:            2,
					ID:             "ev-followup",
					Kind:           "message",
					Text:           "Follow up",
					Delivery:       a2aQueued,
					DeliveryReason: a2aComputerOfflineWaitingReason,
					WaitingSince:   time.Now().UTC().Add(-a2aConfirmFor - time.Minute),
				},
			},
			idx: 1,
		},
		{
			name:    "already-sent uncertain launch timeout keeps subagent link",
			pending: true,
			events: []a2aEvent{
				{
					Seq:       1,
					ID:        "ev-launch",
					Kind:      "message",
					Text:      "Start child",
					Delivery:  a2aSending,
					Attempted: time.Now().UTC().Add(-a2aConfirmFor - time.Minute),
				},
			},
			idx: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newAdmissionMemStore()
			deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Online: false, Reachable: false}, nil)
			eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}, &inturn.Book[inTurnNote]{})

			task := &a2aTask{
				A2ARow: db.A2ARow{
					ID:            "task-launched-subagent",
					Owner:         "session:mac/parent-1",
					Request:       "req-launched-subagent",
					Context:       "ctx-launched-subagent",
					TargetMachine: "box",
					TargetSession: "child-session-1",
					SourceMachine: "mac",
					SourceSession: "parent-1",
					State:         a2aSubmitted,
				},
				TaskBody: a2aBody{
					Wake: true,
					Launch: &a2aLaunch{
						CWD:      "/tmp/work",
						Pending:  tc.pending,
						Subagent: true,
					},
					Events: tc.events,
				},
			}
			raw, err := json.Marshal(task.TaskBody)
			if err != nil {
				t.Fatal(err)
			}
			task.Body = raw
			task, err = DecodeA2A(st.A2ACreate(t.Context(), task.A2ARow))
			if err != nil {
				t.Fatal(err)
			}

			changed, err := eng.A2AExpireDelivery(t.Context(), st, task, tc.idx)
			if err != nil || !changed {
				t.Fatalf("A2AExpireDelivery = (%v, %v), want (true, nil)", changed, err)
			}
			got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
			if err != nil {
				t.Fatal(err)
			}
			if got.State != a2aFailed {
				t.Fatalf("task state = %q, want %q", got.State, a2aFailed)
			}
			deps.recordedMu.Lock()
			forgotten := append([]string(nil), deps.forgotten...)
			deps.recordedMu.Unlock()
			if len(forgotten) != 0 {
				t.Fatalf("forgotten subagents = %v, want empty (must preserve parent-child link)", forgotten)
			}
		})
	}
}

func TestA2AStartIdempotentRetrySucceedsAfterPhysicalHostRemoved(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	st := newAdmissionMemStore()
	phys := &fakePhysicalLaunchDevices{
		summaries: map[string]devices.Summary{
			"box": {ID: "box", Name: "Box", Online: true, Reachable: true},
		},
		samples: map[string]*proto.MetricSample{
			"box": {T: now.Add(-10 * time.Second).Unix()},
		},
		connectedAt: map[string]time.Time{
			"box": now.Add(-5 * time.Minute),
		},
	}
	deps := newLaunchPrecheckDeps(st, Device{ID: "box", Name: "Box", Home: "/home/dev", Online: true, Reachable: true}, phys)
	eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})

	caller := a2aSessionCaller(Ref{Machine: "mac", Session: "parent-1"})
	cfg := assistantwire.A2AConfig{}
	created, err := eng.A2AStart(t.Context(), st, cfg, caller, Ref{Machine: "box"}, "req-retry-after-removal", "", "Run check", true,
		&a2aLaunch{CWD: "/tmp/work", Pending: true})
	if err != nil || created == nil {
		t.Fatalf("initial A2AStart = (%+v, %v), want task", created, err)
	}

	// Simulate physical host removal while its pure logical alias remains in hub devices.
	phys.mu.Lock()
	delete(phys.summaries, "box")
	phys.mu.Unlock()

	retried, err := eng.A2AStart(t.Context(), st, cfg, caller, Ref{Machine: "box"}, "req-retry-after-removal", "", "Run check", true,
		&a2aLaunch{CWD: "/tmp/work", Pending: true})
	if err != nil || retried == nil || retried.ID != created.ID {
		t.Fatalf("idempotent retry A2AStart = (%+v, %v), want existing task %q", retried, err, created.ID)
	}

	fresh, err := eng.A2AStart(t.Context(), st, cfg, caller, Ref{Machine: "box"}, "req-new-after-removal", "", "Run check", true,
		&a2aLaunch{CWD: "/tmp/work", Pending: true})
	if !errors.Is(err, ErrA2AUnavailable) || fresh != nil {
		t.Fatalf("new launch to removed physical alias = (%+v, %v), want (nil, ErrA2AUnavailable)", fresh, err)
	}
}

type notifyA2AStore struct {
	*admissionMemStore
	updated chan struct{}
}

func (n *notifyA2AStore) A2AUpdate(ctx context.Context, row *db.A2ARow, status time.Time, next *time.Time) (bool, error) {
	ok, err := n.admissionMemStore.A2AUpdate(ctx, row, status, next)
	if ok && err == nil {
		select {
		case n.updated <- struct{}{}:
		default:
		}
	}
	return ok, err
}

func TestA2ALaunchRequeuesOnPreWriteErrOffline(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name         string
		startErr     error
		wantTerminal bool
	}{
		{
			name:         "apierr.ErrOffline requeues instead of terminal failure",
			startErr:     apierr.ErrOffline,
			wantTerminal: false,
		},
		{
			name:         "machine_offline rpc error requeues instead of terminal failure",
			startErr:     &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "machine is offline"},
			wantTerminal: false,
		},
		{
			name:         "definite launch error still fails terminally",
			startErr:     errors.New("Failed to authenticate"),
			wantTerminal: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseSt := newAdmissionMemStore()
			st := &notifyA2AStore{admissionMemStore: baseSt, updated: make(chan struct{}, 8)}
			phys := &fakePhysicalLaunchDevices{
				summaries: map[string]devices.Summary{
					"box": {ID: "box", Name: "Box", Online: true, Reachable: true},
				},
				samples: map[string]*proto.MetricSample{
					"box": {T: now.Add(-10 * time.Second).Unix()},
				},
				connectedAt: map[string]time.Time{
					"box": now.Add(-5 * time.Minute),
				},
			}
			deps := newLaunchPrecheckDeps(baseSt, Device{ID: "box", Name: "Box", Online: true, Reachable: true}, phys)
			done := make(chan struct{})
			deps.startFn = func() (proto.Session, error) {
				defer close(done)
				return proto.Session{}, tc.startErr
			}
			eng := New(deps, &a2aWakeBook{NowFn: func() time.Time { return now }}, &inturn.Book[inTurnNote]{})
			task := makePendingLaunchTask(t, baseSt, "task-offline", "box")
			if err := eng.A2ALaunch(t.Context(), st, task); err != nil {
				t.Fatalf("A2ALaunch: %v", err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for StartResolved")
			}

			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			for {
				got, err := DecodeA2A(st.A2AGet(t.Context(), task.ID))
				if err != nil {
					t.Fatal(err)
				}
				if got.Events[0].Delivery != a2aSending {
					if tc.wantTerminal {
						if got.State != a2aFailed || got.Launch.Pending {
							t.Fatalf("want terminal failure, got state=%q pending=%v", got.State, got.Launch.Pending)
						}
					} else {
						if got.State != a2aSubmitted || !got.Launch.Pending || got.Events[0].Delivery != a2aQueued || got.Events[0].DeliveryReason != a2aComputerOfflineWaitingReason || got.Events[0].WaitingSince.IsZero() {
							t.Fatalf("want requeued launch with offline reason and WaitingSince, got state=%q pending=%v delivery=%q reason=%q waitingSince=%v",
								got.State, got.Launch.Pending, got.Events[0].Delivery, got.Events[0].DeliveryReason, got.Events[0].WaitingSince)
						}
					}
					return
				}
				select {
				case <-st.updated:
				case <-timer.C:
					t.Fatal("launch never settled out of sending state")
				}
			}
		})
	}
}
