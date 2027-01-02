package logicalhistory

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type physicalIsolationDevices struct {
	*projectionTestDevices
	summaries   map[string]devices.Summary
	connectedAt map[string]time.Time
	shown       map[string]devices.Shown
}

func (d *physicalIsolationDevices) Has(id string) bool {
	_, ok := d.summaries[id]
	return ok
}

func (d *physicalIsolationDevices) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(d.summaries))
	for _, s := range d.summaries {
		out = append(out, s)
	}
	return out
}

func (d *physicalIsolationDevices) Summary(id string) (devices.Summary, bool) {
	s, ok := d.summaries[id]
	return s, ok
}

func (d *physicalIsolationDevices) ConnectedAt(id string) time.Time {
	return d.connectedAt[id]
}

func (d *physicalIsolationDevices) Shown(id string) (devices.Shown, bool) {
	s, ok := d.shown[id]
	return s, ok
}

func TestPhysicalDeviceStateAndConnectedAtIsolateOfflineRoot(t *testing.T) {
	onlineAt := time.Date(2027, 1, 1, 11, 50, 0, 0, time.UTC)
	base := platformtest.NewBase(t)
	st := &projectionTestStore{
		MemStore: base.MemStore(),
		convs: []db.LogicalConversation{{
			MachineID: "offline-root",
			SessionID: "chat-1",
			Epoch:     2,
			Segments: []logwire.Segment{
				{ID: "seg-1", MachineID: "offline-root", SessionID: "chat-1", State: "retired"},
				{ID: "seg-2", MachineID: "online-host", SessionID: "seg-2", State: "active"},
			},
		}},
	}
	base.SetStore(st)
	phys := &physicalIsolationDevices{
		projectionTestDevices: &projectionTestDevices{
			byMachine: map[string][]proto.Session{
				"online-host": {{SessionID: "seg-2", Assistant: true, Status: proto.StatusIdle}},
			},
		},
		summaries: map[string]devices.Summary{
			"offline-root": {ID: "offline-root", Name: "OfflineRoot", Online: false, Reachable: false},
			"online-host":  {ID: "online-host", Name: "OnlineHost", Online: true, Reachable: true},
		},
		connectedAt: map[string]time.Time{
			"online-host": onlineAt,
		},
		shown: map[string]devices.Shown{
			"online-host": {Listed: true},
		},
	}
	wp := &projectionTestServices{}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	ld := NewLogicalDevices(phys, c)
	wp.devs = ld

	// Logical conversation access stays intact on the offline root.
	if sess, ok := ld.Session("offline-root", "chat-1"); !ok || sess.SessionID != "chat-1" {
		t.Fatalf("ld.Session(offline-root, chat-1) = (%+v, %v), want projected active segment", sess, ok)
	}
	if shown, ok := ld.Shown("offline-root"); !ok || !shown.Listed {
		t.Fatalf("ld.Shown(offline-root) = (%+v, %v), want active target shown", shown, ok)
	}

	// Physical summary and ConnectedAt must NOT leak from online-host onto offline-root.
	if sum, ok := ld.Summary("offline-root"); !ok || sum.Online || sum.Reachable {
		t.Fatalf("ld.Summary(offline-root) = (%+v, %v), want offline/unreachable", sum, ok)
	}
	if sum, ok := c.DeviceSummaryNoDB("offline-root"); !ok || sum.Online || sum.Reachable {
		t.Fatalf("DeviceSummaryNoDB(offline-root) = (%+v, %v), want offline/unreachable", sum, ok)
	}
	if got := ld.ConnectedAt("offline-root"); !got.IsZero() {
		t.Fatalf("ld.ConnectedAt(offline-root) = %v, want zero", got)
	}
	if got := c.PhysicalConnectedAt("online-host", true); !got.Equal(onlineAt) {
		t.Fatalf("PhysicalConnectedAt(online-host, true) = %v, want %v", got, onlineAt)
	}
	reconciled, physical := c.PhysicalDeviceState(assistantwire.Device{ID: "offline-root", Online: true, Reachable: true})
	if !physical || reconciled.Online || reconciled.Reachable {
		t.Fatalf("PhysicalDeviceState leaked online/reachable: dev=%+v physical=%v", reconciled, physical)
	}
}

func TestPhysicalDeviceStateExcludesRemovedPhysicalPureLogicalAlias(t *testing.T) {
	base := platformtest.NewBase(t)
	st := &projectionTestStore{
		MemStore: base.MemStore(),
		convs: []db.LogicalConversation{{
			MachineID: "removed-root",
			SessionID: "chat-1",
			Epoch:     2,
			Segments: []logwire.Segment{
				{ID: "seg-1", MachineID: "removed-root", SessionID: "chat-1", State: "retired"},
				{ID: "seg-2", MachineID: "online-host", SessionID: "seg-2", State: "active"},
			},
		}},
	}
	base.SetStore(st)
	phys := &physicalIsolationDevices{
		projectionTestDevices: &projectionTestDevices{
			byMachine: map[string][]proto.Session{
				"online-host": {{SessionID: "seg-2", Assistant: true, Status: proto.StatusIdle}},
			},
		},
		summaries: map[string]devices.Summary{
			"online-host": {ID: "online-host", Name: "OnlineHost", Online: true, Reachable: true},
		},
		shown: map[string]devices.Shown{
			"online-host": {Listed: true},
		},
	}
	wp := &projectionTestServices{}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	ld := NewLogicalDevices(phys, c)
	wp.devs = ld

	// Existing logical conversation projection on removed-root must still work.
	if sess, ok := ld.Session("removed-root", "chat-1"); !ok || sess.SessionID != "chat-1" {
		t.Fatalf("ld.Session(removed-root, chat-1) = (%+v, %v), want projected active segment", sess, ok)
	}
	if !c.IsPureLogicalAlias("removed-root") {
		t.Fatal("IsPureLogicalAlias(removed-root) = false, want true")
	}
	if c.IsPureLogicalAlias("online-host") {
		t.Fatal("IsPureLogicalAlias(online-host) = true, want false")
	}
	reconciled, physical := c.PhysicalDeviceState(assistantwire.Device{ID: "removed-root", Online: true, Reachable: true})
	if physical || reconciled.Online || reconciled.Reachable {
		t.Fatalf("PhysicalDeviceState(removed-root) = (%+v, %v), want (offline/unreachable, false)", reconciled, physical)
	}
}
