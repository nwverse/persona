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
	sameMachine func(session, a, b string) bool
	adapterPick func(ctx context.Context, machine string, row proto.Session, launcher string) error
	index       func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	liveTarget  func(machine string) (string, string, bool)
	pickConv    func(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	updatePick  func(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error)
}

func (s *stubLogicalHistoryCollab) SameConversationMachine(session, a, b string) bool {
	return s.sameMachine != nil && s.sameMachine(session, a, b)
}
func (s *stubLogicalHistoryCollab) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	if s.adapterPick == nil {
		return nil
	}
	return s.adapterPick(ctx, machine, row, launcher)
}
func (s *stubLogicalHistoryCollab) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	if s.index == nil {
		return nil, nil, nil
	}
	return s.index()
}
func (s *stubLogicalHistoryCollab) LogicalLiveTarget(machine string) (string, string, bool) {
	if s.liveTarget == nil {
		return "", "", false
	}
	return s.liveTarget(machine)
}
func (s *stubLogicalHistoryCollab) LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	if s.pickConv == nil {
		return nil, nil
	}
	return s.pickConv(ctx, machine, session)
}
func (s *stubLogicalHistoryCollab) LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	if s.updatePick == nil {
		return false, nil
	}
	return s.updatePick(ctx, session, change)
}

type stubScheduleCollab struct {
	taskModelOn        func(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error)
	taskTierCandidates func(ctx context.Context, tier, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error)
	taskViews          func(ctx context.Context) []assistantwire.TaskView
}

func (s *stubScheduleCollab) TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	if s.taskModelOn == nil {
		return inherited, nil
	}
	return s.taskModelOn(ctx, machine, inherited)
}
func (s *stubScheduleCollab) TaskTierCandidates(ctx context.Context, tier, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
	if s.taskTierCandidates == nil {
		return candidates, nil
	}
	return s.taskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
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
			WithDesktopNamer(nil),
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
			if c.sameConversationMachine("s1", "a", "b") {
				t.Fatal("sameConversationMachine = true, want false")
			}
			if err := c.logicalAdapterPick(ctx, "m1", proto.Session{SessionID: "s1"}, "claude"); !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalAdapterPick err = %v, want %v", err, errLogicalHistoryUnavailable)
			}
			if rows, idx, err := c.logicalIndex(); rows != nil || idx != nil || !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalIndex = (%v, %v, %v), want (nil, nil, %v)", rows, idx, err, errLogicalHistoryUnavailable)
			}
			if target, canon, ok := c.logicalLiveTarget("m1"); target != "" || canon != "" || ok {
				t.Fatalf("logicalLiveTarget = (%q, %q, %v), want empty/false", target, canon, ok)
			}
			if lc, err := c.logicalPickConversation(ctx, "m1", "s1"); lc != nil || err != nil {
				t.Fatalf("logicalPickConversation = (%v, %v), want (nil, nil)", lc, err)
			}
			if handled, err := c.logicalUpdatePick(ctx, "s1", func(p ModelPick, _ bool) (*ModelPick, bool) { return &p, true }); handled || err != nil {
				t.Fatalf("logicalUpdatePick = (%v, %v), want (false, nil)", handled, err)
			}
			if b, err := c.taskModelOn(ctx, "m1", assistantwire.ModelBinding{Provider: "launcher.claude"}); b != (assistantwire.ModelBinding{}) || !errors.Is(err, errScheduleUnavailable) {
				t.Fatalf("taskModelOn = (%+v, %v), want zero + %v", b, err, errScheduleUnavailable)
			}
			if got, err := c.taskTierCandidates(ctx, "core", "m1", []assistantwire.TierCandidate{{Launcher: "claude"}}, true); got != nil || !errors.Is(err, errScheduleUnavailable) {
				t.Fatalf("taskTierCandidates = (%+v, %v), want nil + %v", got, err, errScheduleUnavailable)
			}
			if views := c.taskViews(ctx); views != nil {
				t.Fatalf("taskViews = %+v, want nil", views)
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
			c.nameDesktopStart("m1", assistantwire.StartedSession{SessionID: "s1"})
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
	var named []string
	var profileCalls int
	var eventWrites int

	c := New(nil,
		WithDevices(func() DeviceLayer { return currentDevs }),
		WithLogicalHistory(
			func() LogicalHistoryCollaborator { return currentLogical },
			func() DeviceLayer { return currentPhys },
		),
		WithSchedule(func() ScheduleCollaborator { return currentSched }),
		WithDesktopNamer(func(machine string, started assistantwire.StartedSession) {
			named = append(named, machine+"/"+string(started.SessionID))
		}),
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
	if _, _, err := c.logicalIndex(); !errors.Is(err, errLogicalHistoryUnavailable) {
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
	}
	currentPhys = &stubDeviceLayer{
		canonical: map[string]string{"alias-a": "phys-1", "alias-b": "phys-2"},
	}
	currentLogical = &stubLogicalHistoryCollab{
		sameMachine: func(_ string, a, b string) bool { return a == "x" && b == "y" },
		liveTarget:  func(m string) (string, string, bool) { return m + "-live", "phys-1", true },
		index: func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			return []db.LogicalConversation{{MachineID: "m1", SessionID: "s1"}}, nil, nil
		},
		pickConv: func(_ context.Context, m, s string) (*db.LogicalConversation, error) {
			return &db.LogicalConversation{MachineID: m, SessionID: s}, nil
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
		taskModelOn: func(_ context.Context, _ string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
			b.Model = "resolved-model"
			return b, nil
		},
		taskTierCandidates: func(_ context.Context, _, _ string, cands []assistantwire.TierCandidate, _ bool) ([]assistantwire.TierCandidate, error) {
			return cands[:1], nil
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
	// Physical device layer overrides logical device layer for samePhysicalMachine.
	if c.samePhysicalMachine("alias-a", "alias-b") {
		t.Fatal("samePhysicalMachine should consult live physicalDeviceLayer")
	}
	if !c.sameConversationMachine("s1", "x", "y") {
		t.Fatal("sameConversationMachine should consult live logicalHistory")
	}
	if target, canon, ok := c.logicalLiveTarget("m1"); target != "m1-live" || canon != "phys-1" || !ok {
		t.Fatalf("logicalLiveTarget = (%q, %q, %v)", target, canon, ok)
	}
	if rows, _, err := c.logicalIndex(); err != nil || len(rows) != 1 || rows[0].SessionID != "s1" {
		t.Fatalf("logicalIndex = (%+v, %v)", rows, err)
	}
	if lc, err := c.logicalPickConversation(ctx, "m1", "s1"); err != nil || lc == nil || lc.SessionID != "s1" {
		t.Fatalf("logicalPickConversation = (%+v, %v)", lc, err)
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
	if b, err := c.taskModelOn(ctx, "m1", assistantwire.ModelBinding{Provider: "launcher.claude"}); err != nil || b.Model != "resolved-model" {
		t.Fatalf("taskModelOn = (%+v, %v)", b, err)
	}
	if cands, err := c.taskTierCandidates(ctx, "core", "m1", []assistantwire.TierCandidate{{Launcher: "a"}, {Launcher: "b"}}, false); err != nil || len(cands) != 1 || cands[0].Launcher != "a" {
		t.Fatalf("taskTierCandidates = (%+v, %v)", cands, err)
	}

	c.nameDesktopStart("m1", assistantwire.StartedSession{SessionID: "s9"})
	c.profileChanged(ctx)
	ran := false
	c.startEventWrite(func() { ran = true })
	if len(named) != 1 || named[0] != "m1/s9" || profileCalls != 1 || eventWrites != 1 || !ran {
		t.Fatalf("callbacks: named=%v profileCalls=%d eventWrites=%d ran=%v", named, profileCalls, eventWrites, ran)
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
