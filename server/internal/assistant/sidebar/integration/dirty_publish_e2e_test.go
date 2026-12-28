package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type patchCapturingHub struct {
	hub
	mu       sync.Mutex
	order    []wireids.SessionID
	rowsByID map[wireids.SessionID]json.RawMessage
	patches  int
	fulls    int
	lastInc  bool
}

func (*patchCapturingHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:              "owner",
		Assistant:          assistantwire.Placement{MachineID: "box"},
		SessionsPatch:      true,
		IncompleteSessions: true,
	}, nil
}

func (*patchCapturingHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

func (h *patchCapturingHub) Tell(event string, payload any) error {
	raw, ok := payload.(rpc.Marshaled)
	if !ok {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		raw = rpc.Marshaled(b)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch event {
	case assistantwire.EventFleetSessions:
		var msg struct {
			Sessions   []json.RawMessage `json:"sessions"`
			Incomplete bool              `json:"incomplete"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return err
		}
		h.fulls++
		h.lastInc = msg.Incomplete
		if !msg.Incomplete || h.rowsByID == nil {
			h.rowsByID = make(map[wireids.SessionID]json.RawMessage, len(msg.Sessions))
			h.order = make([]wireids.SessionID, 0, len(msg.Sessions))
		}
		for _, r := range msg.Sessions {
			var idOnly struct {
				SessionID wireids.SessionID `json:"session_id"`
			}
			_ = json.Unmarshal(r, &idOnly)
			if !msg.Incomplete {
				h.order = append(h.order, idOnly.SessionID)
			} else if _, exists := h.rowsByID[idOnly.SessionID]; !exists {
				h.order = append(h.order, idOnly.SessionID)
			}
			h.rowsByID[idOnly.SessionID] = bytes.Clone(r)
		}
	case assistantwire.EventFleetSessionsPatch:
		var p assistantwire.FleetSessionsPatch
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		h.patches++
		h.lastInc = false
		if h.rowsByID == nil {
			h.rowsByID = make(map[wireids.SessionID]json.RawMessage)
		}
		for id, r := range p.Rows {
			h.rowsByID[id] = bytes.Clone(r)
		}
		if p.Order != nil {
			h.order = slices.Clone(*p.Order)
			kept := make(map[wireids.SessionID]struct{}, len(h.order))
			for _, id := range h.order {
				kept[id] = struct{}{}
			}
			for id := range h.rowsByID {
				if _, ok := kept[id]; !ok {
					delete(h.rowsByID, id)
				}
			}
		}
	}
	return nil
}

func (h *patchCapturingHub) snapshot() ([]wireids.SessionID, map[wireids.SessionID]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[wireids.SessionID]string, len(h.rowsByID))
	for k, v := range h.rowsByID {
		out[k] = string(v)
	}
	return slices.Clone(h.order), out
}

type deltaInventory struct {
	inventory
	mu         sync.Mutex
	gen        *byte
	complete   bool
	deltaRev   uint64
	delta      devices.SessionDelta
	supportDel bool
}

func (d *deltaInventory) SessionGeneration(string) *byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

func (d *deltaInventory) SessionsSnapshot(id string) ([]proto.Session, bool, bool) {
	rows, ok := d.Sessions(id)
	d.mu.Lock()
	complete := d.complete
	d.mu.Unlock()
	return rows, ok, complete
}

func (d *deltaInventory) SessionDeltaSince(_ string, sinceRev uint64) (devices.SessionDelta, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.supportDel {
		return devices.NewFullSessionDelta(0), false
	}
	if sinceRev == 0 || d.delta.IsFull() {
		return devices.NewFullSessionDelta(d.deltaRev), true
	}
	return d.delta, true
}

func (d *deltaInventory) update(rows []proto.Session, complete bool, changed, removed []string, reconnect bool) {
	d.inventory.mu.Lock()
	d.inventory.rows["box"] = slices.Clone(rows)
	d.inventory.mu.Unlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.complete = complete
	if reconnect {
		b := byte(1)
		d.gen = &b
	}
	d.deltaRev++
	if !complete || reconnect || (changed == nil && removed == nil) {
		d.delta = devices.NewFullSessionDelta(d.deltaRev)
		return
	}
	chg := make(map[string]struct{}, len(changed))
	for _, id := range changed {
		chg[id] = struct{}{}
	}
	rem := make(map[string]struct{}, len(removed))
	for _, id := range removed {
		rem[id] = struct{}{}
	}
	d.delta = devices.NewPatchSessionDelta(d.deltaRev, chg, rem, false)
}

type logicalMemStore struct {
	*platformtest.MemStore
	mu   sync.Mutex
	rows []db.LogicalConversation
}

func (s *logicalMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows), nil
}

func (s *logicalMemStore) setLogical(rows []db.LogicalConversation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = slices.Clone(rows)
}

func TestRealServiceDirtyPublishMatchesFullPublishBitForBit(t *testing.T) {
	ctx := context.Background()
	makeSvc := func(supportDelta bool) (*assistant.Service, *deltaInventory, *patchCapturingHub, *logicalMemStore) {
		st := &logicalMemStore{MemStore: &platformtest.MemStore{}}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "box", "main": "main-0", "main_machine_id": "box",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "assistant.origins", map[string]any{
			"main-0":        map[string]any{"origin": "user"},
			"phys-switched": map[string]any{"origin": "user"},
			"switched-root": map[string]any{"origin": "user"},
		}); err != nil {
			t.Fatal(err)
		}
		g := byte(1)
		inv := &deltaInventory{
			inventory:  inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}},
			gen:        &g,
			complete:   true,
			supportDel: supportDelta,
		}
		h := &patchCapturingHub{
			hub: hub{devices: []assistantwire.Device{{ID: "box", Home: "/home/me", Online: true, Reachable: true}}},
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     h,
			Devices: inv,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    func(string, ...any) {},
		})
		return svc, inv, h, st
	}

	svcDirty, invDirty, hubDirty, stDirty := makeSvc(true)
	svcFull, invFull, hubFull, stFull := makeSvc(false)

	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	buildRows := func(
		rev0 int64, workerWorking, sideWorking, grandWorking, includeRemChild, includeExtra bool,
	) []proto.Session {
		wStatus := proto.StatusDone
		if workerWorking {
			wStatus = proto.StatusWorking
		}
		sStatus := proto.StatusDone
		if sideWorking {
			sStatus = proto.StatusWorking
		}
		gStatus := proto.StatusDone
		if grandWorking {
			gStatus = proto.StatusWorking
		}
		side := proto.Session{
			MachineID: "box", SessionID: "side-1", Origin: "aside", Status: sStatus,
			UpdatedAt: t0, Rev: 10, Cwd: "/work/app",
		}
		side.SetParentAgentID("main-side")
		rows := []proto.Session{
			{MachineID: "box", SessionID: "main-0", Assistant: true, Status: proto.StatusIdle, UpdatedAt: t0, Rev: rev0, Cwd: "/home/me/.persona/assistant"},
			{MachineID: "box", SessionID: "lead-1", Space: "sp1", TabID: "tab-1", PaneIndex: proto.Int(0), Status: proto.StatusDone, UpdatedAt: t0, Rev: 20, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "worker-1", Space: "sp1", TabID: "tab-1", PaneIndex: proto.Int(1), Status: wStatus, UpdatedAt: t0, Rev: 21, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "main-side", Status: proto.StatusDone, UpdatedAt: t0, Rev: 30, Cwd: "/work/app"},
			side,
			{MachineID: "box", SessionID: "root-3", Status: proto.StatusDone, UpdatedAt: t0, Rev: 40, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "mid-3", ParentSessionID: "root-3", IsSubagent: true, Status: proto.StatusDone, UpdatedAt: t0, Rev: 41, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "leaf-3", ParentSessionID: "mid-3", IsSubagent: true, Status: gStatus, UpdatedAt: t0, Rev: 42, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "parent-rem", Status: proto.StatusDone, UpdatedAt: t0, Rev: 50, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "settled-1", Status: proto.StatusIdle, UpdatedAt: t0, Rev: 60, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "settled-2", Status: proto.StatusIdle, UpdatedAt: t0, Rev: 61, Cwd: "/work/app"},
			{MachineID: "box", SessionID: "phys-switched", Assistant: true, Status: proto.StatusIdle, UpdatedAt: t0, Rev: 70, Cwd: "/home/me/.persona/assistant"},
		}
		if includeRemChild {
			rows = append(rows, proto.Session{
				MachineID: "box", SessionID: "child-rem", ParentSessionID: "parent-rem", IsSubagent: true,
				Status: proto.StatusWorking, UpdatedAt: t0, Rev: 51, Cwd: "/work/app",
			})
		}
		if includeExtra {
			rows = append(rows, proto.Session{
				MachineID: "box", SessionID: "added-1", Status: proto.StatusIdle, UpdatedAt: t0, Rev: 80, Cwd: "/work/app",
			})
		}
		return rows
	}

	// Register a switched logical conversation (Epoch == 2) whose Revision can grow independently.
	setSwitchedRev := func(rev int64) {
		lrows := []db.LogicalConversation{{
			MachineID: "box",
			SessionID: "switched-root",
			Epoch:     2,
			Revision:  rev,
			Segments: []logwire.Segment{
				{ID: "seg-1", Ordinal: 1, MachineID: "box", SessionID: "old-phys", State: "retired"},
				{ID: "seg-2", Ordinal: 2, MachineID: "box", SessionID: "phys-switched", State: "active"},
			},
		}}
		stDirty.setLogical(lrows)
		stFull.setLogical(lrows)
	}
	setSwitchedRev(100)

	// Normalize dynamic timestamps (e.g. state_since) that depend on wall-clock time between the two services.
	normalizeRow := func(raw string) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return raw
		}
		delete(m, "state_since")
		b, _ := json.Marshal(m)
		return string(b)
	}

	step := func(name string, rows []proto.Session, complete bool, changed, removed []string, reconnect bool) {
		t.Helper()
		invDirty.update(rows, complete, changed, removed, reconnect)
		invFull.update(rows, complete, changed, removed, reconnect)
		svcDirty.NodeEvent("box", "sessions.changed", json.RawMessage(`{}`))
		svcFull.NodeEvent("box", "sessions.changed", json.RawMessage(`{}`))

		ordD, rowsD := hubDirty.snapshot()
		ordF, rowsF := hubFull.snapshot()
		if !slices.Equal(ordD, ordF) {
			t.Fatalf("%s: order diverged:\ndirty=%v\n full=%v", name, ordD, ordF)
		}
		if len(rowsD) != len(rowsF) {
			t.Fatalf("%s: row count diverged: dirty=%d full=%d", name, len(rowsD), len(rowsF))
		}
		for id, wantRaw := range rowsF {
			gotRaw := rowsD[id]
			ng, nw := normalizeRow(gotRaw), normalizeRow(wantRaw)
			if ng != nw {
				t.Fatalf("%s: row %s diverged!\n normDirty: %s\n  normFull: %s\n  rawDirty: %s\n   rawFull: %s", name, id, ng, nw, gotRaw, wantRaw)
			}
		}
	}

	step("initial-full", buildRows(1, true, true, true, true, false), true, nil, nil, false)
	step("single-row-rev", buildRows(2, true, true, true, true, false), true, []string{"main-0"}, nil, false)
	step("worker-done-updates-lead", buildRows(2, false, true, true, true, false), true, []string{"worker-1"}, nil, false)
	step("side-done-updates-main", buildRows(2, false, false, true, true, false), true, []string{"side-1"}, nil, false)
	step("grandchild-done-updates-root", buildRows(2, false, false, false, true, false), true, []string{"leaf-3"}, nil, false)
	step("child-removed-updates-parent", buildRows(2, false, false, false, false, false), true, nil, []string{"child-rem"}, false)
	step("session-added", buildRows(2, false, false, false, false, true), true, []string{"added-1"}, nil, false)

	// Logical Epoch > 1 Revision advances with zero physical row changes.
	setSwitchedRev(101)
	step("switched-logical-rev-bump", buildRows(2, false, false, false, false, true), true, []string{}, []string{}, false)

	// Incomplete snapshot must emit full EventFleetSessions, followed by clean complete recovery.
	step("incomplete-snapshot", buildRows(3, false, false, false, false, true), false, []string{"main-0"}, nil, false)
	step("complete-recovery", buildRows(4, false, false, false, false, true), true, []string{"main-0"}, nil, false)

	// Reconnect / generation change resets patch baseline cleanly.
	step("reconnect-reset", buildRows(5, false, false, false, false, true), true, []string{"main-0"}, nil, true)
	step("post-reconnect-patch", buildRows(6, false, false, false, false, true), true, []string{"main-0"}, nil, false)

	hubDirty.mu.Lock()
	patches, fulls := hubDirty.patches, hubDirty.fulls
	hubDirty.mu.Unlock()
	if patches < 6 {
		t.Fatalf("expected incremental patches to fire on dirty service, got patches=%d fulls=%d", patches, fulls)
	}
}
