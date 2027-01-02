package models

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubLogicalHistoryCollab struct {
	adapterPick func(ctx context.Context, machine string, row proto.Session, launcher string) error
	index       func(useLastGood bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	updatePick  func(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error)
}

func (s *stubLogicalHistoryCollab) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	if s.adapterPick == nil {
		return nil
	}
	return s.adapterPick(ctx, machine, row, launcher)
}
func (s *stubLogicalHistoryCollab) ReadLogicalIndex(useLastGood bool, _ ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	if s.index == nil {
		return nil, nil, nil
	}
	return s.index(useLastGood)
}
func (s *stubLogicalHistoryCollab) LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	if s.updatePick == nil {
		return false, nil
	}
	return s.updatePick(ctx, session, change)
}

type stubScheduleCollab struct {
	taskViews func(ctx context.Context) []assistantwire.TaskView
}

func (s *stubScheduleCollab) TaskViews(ctx context.Context) []assistantwire.TaskView {
	if s.taskViews == nil {
		return nil
	}
	return s.taskViews(ctx)
}

type stubDeviceLayer struct {
	canonical map[string]string
	connected map[string]time.Time
	sessions  map[string][]proto.Session
}

func (d *stubDeviceLayer) Has(id string) bool { return d.canonical[id] != "" }
func (d *stubDeviceLayer) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, devices.ErrNoMachine
}
func (d *stubDeviceLayer) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id}, d.Has(id)
}
func (d *stubDeviceLayer) Canonical(id string) string {
	if c, ok := d.canonical[id]; ok {
		return c
	}
	return id
}
func (d *stubDeviceLayer) ConnectedAt(id string) time.Time { return d.connected[id] }
func (d *stubDeviceLayer) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	var out []proto.Session
	for i := range d.sessions[id] {
		s := d.sessions[id][i]
		if keep == nil || keep(&s) {
			out = append(out, s)
		}
	}
	return out, true
}
func (d *stubDeviceLayer) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *stubDeviceLayer) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *stubDeviceLayer) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (d *stubDeviceLayer) UsageGatewaySourceForURL(string) (string, bool) { return "", false }

// TestNilCollaboratorsFailClosed verifies that nil *Component, omitted options, nil options,
// nil getters, nil-returning getters, and typed-nil interface values never panic and fail closed.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	var typedNilLogical *stubLogicalHistoryCollab
	var typedNilSchedule *stubScheduleCollab
	var typedNilDevices *stubDeviceLayer

	cases := []struct {
		name string
		comp *Component
	}{
		{name: "nil_component", comp: nil},
		{name: "omitted_options", comp: New(nil)},
		{name: "nil_option", comp: New(nil, nil)},
		{name: "all_nil_getters", comp: New(nil,
			WithLogicalHistory(nil, nil),
			WithSchedule(nil),
			WithDevices(nil),
			WithProfileChanged(nil),
			WithStartEventWrite(nil),
		)},
		{name: "nil_returning_getters", comp: New(nil,
			WithLogicalHistory(
				func() LogicalHistoryCollaborator { return nil },
				func() DeviceLayer { return nil },
			),
			WithSchedule(func() ScheduleCollaborator { return nil }),
			WithDevices(func() DeviceLayer { return nil }),
		)},
		{name: "typed_nil_interfaces", comp: New(nil,
			WithLogicalHistory(
				func() LogicalHistoryCollaborator { return typedNilLogical },
				func() DeviceLayer { return typedNilDevices },
			),
			WithSchedule(func() ScheduleCollaborator { return typedNilSchedule }),
			WithDevices(func() DeviceLayer { return typedNilDevices }),
		)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp

			if c.deviceLayer() != nil {
				t.Fatal("deviceLayer() != nil, want nil")
			}
			if c.physicalDeviceLayer() != nil {
				t.Fatal("physicalDeviceLayer() != nil, want nil")
			}
			if c.fleetOn() {
				t.Fatal("fleetOn() = true, want false")
			}
			if got := c.canonicalMachine("m1"); got != "m1" {
				t.Fatalf("canonicalMachine = %q, want m1", got)
			}
			if !c.samePhysicalMachine("m1", "m1") || c.samePhysicalMachine("m1", "m2") || c.samePhysicalMachine("", "m1") {
				t.Fatal("samePhysicalMachine fallback mismatch")
			}
			if got := c.rootMachine("s1", "m1"); got != "m1" {
				t.Fatalf("rootMachine = %q, want m1", got)
			}
			if c.sameConversationMachine("s1", "a", "b") {
				t.Fatal("sameConversationMachine = true, want false")
			}
			if got := c.logicalExecutionMachine(ctx, "m1", "s1"); got != "m1" {
				t.Fatalf("logicalExecutionMachine = %q, want m1", got)
			}
			if lc, err := c.logicalPickConversation(ctx, "m1", "s1"); lc != nil || err != nil {
				t.Fatalf("logicalPickConversation = (%v, %v), want (nil, nil)", lc, err)
			}
			if err := c.logicalAdapterPick(ctx, "m1", proto.Session{SessionID: "s1"}, "claude"); !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalAdapterPick err = %v, want %v", err, errLogicalHistoryUnavailable)
			}
			if rows, idx, err := c.logicalIndex(false); rows != nil || idx != nil || !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalIndex(false) = (%v, %v, %v), want (nil, nil, %v)", rows, idx, err, errLogicalHistoryUnavailable)
			}
			if rows, idx, err := c.logicalIndex(true); rows != nil || idx != nil || !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalIndex(true) = (%v, %v, %v), want (nil, nil, %v)", rows, idx, err, errLogicalHistoryUnavailable)
			}
			if target, canon, ok := c.logicalLiveTarget("m1"); target != "" || canon != "" || ok {
				t.Fatalf("logicalLiveTarget = (%q, %q, %v), want empty/false", target, canon, ok)
			}
			if handled, err := c.logicalUpdatePick(ctx, "s1", func(p ModelPick, _ bool) (*ModelPick, bool) { return &p, true }); handled || err != nil {
				t.Fatalf("logicalUpdatePick = (%v, %v), want (false, nil)", handled, err)
			}
			if views := c.taskViews(ctx); views != nil {
				t.Fatalf("taskViews = %+v, want nil", views)
			}
			if kept := c.nodeSessionsWhere("m1", func(*proto.Session) bool { return true }); kept != nil {
				t.Fatalf("nodeSessionsWhere = %+v, want nil", kept)
			}
			if got := c.DeviceConnectedAt("m1"); !got.IsZero() {
				t.Fatalf("DeviceConnectedAt = %v, want zero", got)
			}
			if snap := c.CapacitySnapshot(ctx); len(snap.Providers) != 0 {
				t.Fatalf("CapacitySnapshot = %+v, want empty providers", snap)
			}
			if c.modelRelayNodeAnnounced("m1") {
				t.Fatal("modelRelayNodeAnnounced = true, want false")
			}
			if c.localNodeAnnounced("m1") || c.localNodeOutdated("m1") {
				t.Fatal("localNodeAnnounced/Outdated = true, want false")
			}
			if c.machineRemote("m1") {
				t.Fatal("machineRemote = true, want false")
			}

			// One-way callbacks must safely no-op (including nil write function).
			c.profileChanged(ctx)
			c.startEventWrite(nil)
			ran := false
			c.startEventWrite(func() { ran = true })
			if ran {
				t.Fatal("startEventWrite invoked callback when unwired")
			}
		})
	}
}

// TestDynamicCollaboratorGettersSeeLiveUpdates verifies that lazy getters read the latest
// collaborator values on each call instead of snapshotting at construction time.
func TestDynamicCollaboratorGettersSeeLiveUpdates(t *testing.T) {
	ctx := t.Context()

	var currentDevs DeviceLayer
	var currentPhys DeviceLayer
	var currentLogical LogicalHistoryCollaborator
	var currentSched ScheduleCollaborator
	var profileCalls int
	var eventWrites int
	var sawUseLastGood []bool

	c := New(nil,
		WithDevices(func() DeviceLayer { return currentDevs }),
		WithLogicalHistory(
			func() LogicalHistoryCollaborator { return currentLogical },
			func() DeviceLayer { return currentPhys },
		),
		WithSchedule(func() ScheduleCollaborator { return currentSched }),
		WithProfileChanged(func(context.Context) { profileCalls++ }),
		WithStartEventWrite(func(write func()) {
			eventWrites++
			write()
		}),
	)

	// Initially all lazy getters return nil -> fail closed.
	if c.fleetOn() {
		t.Fatal("fleetOn should be false before devices are assigned")
	}
	if _, _, err := c.logicalIndex(true); !errors.Is(err, errLogicalHistoryUnavailable) {
		t.Fatalf("logicalIndex before wiring = %v, want %v", err, errLogicalHistoryUnavailable)
	}
	if views := c.taskViews(ctx); views != nil {
		t.Fatalf("taskViews before wiring = %v, want nil", views)
	}

	// Swap in live collaborators after construction.
	t1 := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	currentDevs = &stubDeviceLayer{
		canonical: map[string]string{"alias-a": "phys-1", "alias-b": "phys-1"},
		connected: map[string]time.Time{"alias-a": t1},
		sessions:  map[string][]proto.Session{"alias-a": {{SessionID: "s1", Launcher: "claude"}}},
	}
	currentPhys = &stubDeviceLayer{
		canonical: map[string]string{"alias-a": "phys-1", "alias-b": "phys-2"},
	}
	currentLogical = &stubLogicalHistoryCollab{
		index: func(useLastGood bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			sawUseLastGood = append(sawUseLastGood, useLastGood)
			return []db.LogicalConversation{{MachineID: "m1", SessionID: "s1"}}, nil, nil
		},
		updatePick: func(context.Context, string, func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
			return true, nil
		},
		adapterPick: func(context.Context, string, proto.Session, string) error { return nil },
	}
	currentSched = &stubScheduleCollab{
		taskViews: func(context.Context) []assistantwire.TaskView {
			return []assistantwire.TaskView{{ID: "morning", Label: "Morning"}}
		},
	}

	if !c.fleetOn() {
		t.Fatal("fleetOn should observe live devices assignment")
	}
	if got := c.canonicalMachine("alias-a"); got != "phys-1" {
		t.Fatalf("canonicalMachine = %q, want phys-1", got)
	}
	if got := c.DeviceConnectedAt("alias-a"); !got.Equal(t1) {
		t.Fatalf("DeviceConnectedAt = %v, want %v", got, t1)
	}
	if kept := c.nodeSessionsWhere("alias-a", func(s *proto.Session) bool { return s.Launcher == "claude" }); len(kept) != 1 || kept[0].SessionID != "s1" {
		t.Fatalf("nodeSessionsWhere = %+v, want [s1]", kept)
	}
	// Physical device layer overrides logical device layer for samePhysicalMachine.
	if c.samePhysicalMachine("alias-a", "alias-b") {
		t.Fatal("samePhysicalMachine should consult live physicalDeviceLayer")
	}
	if rows, _, err := c.logicalIndex(true); err != nil || len(rows) != 1 || rows[0].SessionID != "s1" {
		t.Fatalf("logicalIndex(true) = (%+v, %v)", rows, err)
	}
	if _, _, err := c.logicalIndex(false); err != nil {
		t.Fatalf("logicalIndex(false) err = %v", err)
	}
	if len(sawUseLastGood) != 2 || !sawUseLastGood[0] || sawUseLastGood[1] {
		t.Fatalf("sawUseLastGood = %v, want [true false]", sawUseLastGood)
	}
	if handled, err := c.logicalUpdatePick(ctx, "s1", nil); !handled || err != nil {
		t.Fatalf("logicalUpdatePick = (%v, %v)", handled, err)
	}
	if err := c.logicalAdapterPick(ctx, "m1", proto.Session{SessionID: "s1"}, "claude"); err != nil {
		t.Fatalf("logicalAdapterPick = %v", err)
	}
	if views := c.taskViews(ctx); len(views) != 1 || views[0].ID != "morning" {
		t.Fatalf("taskViews = %+v", views)
	}

	c.profileChanged(ctx)
	ran := false
	c.startEventWrite(func() { ran = true })
	if profileCalls != 1 || eventWrites != 1 || !ran {
		t.Fatalf("callbacks: profileCalls=%d eventWrites=%d ran=%v", profileCalls, eventWrites, ran)
	}

	// Clearing collaborators dynamically returns to fail-closed immediately.
	currentDevs, currentPhys, currentLogical, currentSched = nil, nil, nil, nil
	if c.fleetOn() {
		t.Fatal("fleetOn should become false after devices cleared")
	}
	if views := c.taskViews(ctx); views != nil {
		t.Fatalf("taskViews after clear = %v, want nil", views)
	}
}

type outerOverrideSpyHost struct {
	*serviceHost
	indexCalls   int
	adapterCalls int
	updateCalls  int
	phys         DeviceLayer
	devs         DeviceLayer
	tasks        []assistantwire.TaskView
	profileCalls int
	writeCalls   int
}

func (h *outerOverrideSpyHost) LogicalIndex(bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	h.indexCalls++
	conv := db.LogicalConversation{MachineID: "server", SessionID: "session-spy"}
	return []db.LogicalConversation{conv}, map[[2]string]*db.LogicalConversation{{"server", "session-spy"}: &conv}, nil
}

func (h *outerOverrideSpyHost) LogicalAdapterPick(context.Context, string, proto.Session, string) error {
	h.adapterCalls++
	return nil
}

func (h *outerOverrideSpyHost) LogicalUpdatePick(context.Context, string, func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	h.updateCalls++
	return true, nil
}

func (h *outerOverrideSpyHost) PhysicalDeviceLayer() DeviceLayer { return h.phys }
func (h *outerOverrideSpyHost) DeviceLayer() DeviceLayer         { return h.devs }
func (h *outerOverrideSpyHost) TaskViews(context.Context) []assistantwire.TaskView {
	return h.tasks
}
func (h *outerOverrideSpyHost) ProfileChanged(context.Context) { h.profileCalls++ }
func (h *outerOverrideSpyHost) StartEventWrite(fn func()) {
	h.writeCalls++
	if fn != nil {
		fn()
	}
}

// TestServiceHostReplacementDispatchesToOuterOverrides verifies that replacing c.host on a
// component created via newServiceOn (the pattern used by overrideTestHost, pinTestHost,
// sourceTestHost, botMainTestHost, resetHost, etc.) dispatches all lazy collaborators to the
// outer test host overrides instead of remaining stuck on the initial *serviceHost or falling
// back to an embedded ReadLogicalIndex receiver.
func TestServiceHostReplacementDispatchesToOuterOverrides(t *testing.T) {
	ctx := t.Context()
	c, f, _ := modelService(t)

	// Verify real overrideTestHost -> pinTestHost -> sourceTestHost replacement chain.
	oh := &overrideTestHost{
		inheritanceTestHost: &inheritanceTestHost{serviceHost: f, manager: "fixture-manager"},
		formerID:            "former-server",
	}
	c.host = oh

	if phys := c.physicalDeviceLayer(); phys == nil || phys.Canonical("former-server") != "server" {
		t.Fatalf("overrideTestHost PhysicalDeviceLayer not reached: got %v", phys)
	}
	rows, idx, err := c.logicalIndex(false)
	if err != nil || len(rows) != 1 || idx[[2]string{"server", "session-pinned"}] == nil {
		t.Fatalf("overrideTestHost LogicalIndex not reached: rows=%+v idx=%+v err=%v", rows, idx, err)
	}
	if handled, err := c.logicalUpdatePick(ctx, "session-pinned", nil); handled || err != nil {
		t.Fatalf("overrideTestHost LogicalUpdatePick = (%v, %v), want (false, nil)", handled, err)
	}

	// pinTestHost and sourceTestHost wrap *overrideTestHost and preserve its LogicalIndex & PhysicalDeviceLayer.
	c.host = pinTestHost{oh}
	if phys := c.physicalDeviceLayer(); phys == nil || phys.Canonical("former-server") != "server" {
		t.Fatalf("pinTestHost PhysicalDeviceLayer not reached: got %v", phys)
	}
	if rows, _, err := c.logicalIndex(false); err != nil || len(rows) != 1 || rows[0].SessionID != "session-pinned" {
		t.Fatalf("pinTestHost LogicalIndex not reached: rows=%+v err=%v", rows, err)
	}

	c.host = sourceTestHost{pinTestHost{oh}}
	if err := c.logicalAdapterPick(ctx, "server", proto.Session{SessionID: "s-app"}, "claude"); err != nil {
		t.Fatalf("sourceTestHost LogicalAdapterPick err = %v", err)
	}
	if phys := c.physicalDeviceLayer(); phys == nil || phys.Canonical("former-server") != "server" {
		t.Fatalf("sourceTestHost PhysicalDeviceLayer not reached: got %v", phys)
	}

	// Verify spy outer overrides are invoked instead of embedded *serviceHost methods.
	spyPhys := &stubDeviceLayer{canonical: map[string]string{"old": "new"}}
	spyDevs := &stubDeviceLayer{canonical: map[string]string{"dev-old": "dev-new"}}
	spy := &outerOverrideSpyHost{
		serviceHost: f,
		phys:        spyPhys,
		devs:        spyDevs,
		tasks:       []assistantwire.TaskView{{ID: "spy-task"}},
	}
	c.host = spy

	if rows, _, err := c.logicalIndex(true); err != nil || len(rows) != 1 || rows[0].SessionID != "session-spy" || spy.indexCalls != 1 {
		t.Fatalf("spy LogicalIndex = (%+v, %v) calls=%d", rows, err, spy.indexCalls)
	}
	if err := c.logicalAdapterPick(ctx, "server", proto.Session{SessionID: "s1"}, "claude"); err != nil || spy.adapterCalls != 1 {
		t.Fatalf("spy LogicalAdapterPick err=%v calls=%d", err, spy.adapterCalls)
	}
	if handled, err := c.logicalUpdatePick(ctx, "s1", nil); !handled || err != nil || spy.updateCalls != 1 {
		t.Fatalf("spy LogicalUpdatePick = (%v, %v) calls=%d", handled, err, spy.updateCalls)
	}
	if got := c.physicalDeviceLayer(); got != spyPhys {
		t.Fatalf("spy PhysicalDeviceLayer = %v, want %v", got, spyPhys)
	}
	if got := c.deviceLayer(); got != spyDevs {
		t.Fatalf("spy DeviceLayer = %v, want %v", got, spyDevs)
	}
	if views := c.taskViews(ctx); len(views) != 1 || views[0].ID != "spy-task" {
		t.Fatalf("spy TaskViews = %+v", views)
	}
	c.profileChanged(ctx)
	ran := false
	c.startEventWrite(func() { ran = true })
	if spy.profileCalls != 1 || spy.writeCalls != 1 || !ran {
		t.Fatalf("spy callbacks: profile=%d write=%d ran=%v", spy.profileCalls, spy.writeCalls, ran)
	}
}
