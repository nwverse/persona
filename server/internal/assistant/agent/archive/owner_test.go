package archive

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type testBlockedDirs struct {
	blockedSession string
}

func (d testBlockedDirs) Withholds(machine string) func(*proto.Session) bool {
	return func(s *proto.Session) bool {
		return machine == "mac" && s.SessionID == d.blockedSession
	}
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	row := proto.Session{
		MachineID: "mac",
		SessionID: "blocked-agent",
		Agent:     "claude",
		Cwd:       "/code/worktree",
		Status:    proto.StatusBlocked,
		State:     proto.StateNeedsYou,
		UpdatedAt: time.Now().Add(-time.Hour).UTC(),
	}
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{name: "omitted WithCollaborators", opts: nil},
		{name: "nil getters", opts: []Option{WithCollaborators(nil, nil, nil, nil, nil)}},
		{name: "nil returning getters", opts: []Option{WithCollaborators(
			func() string { return "" },
			func() *managedworkspace.Component { return nil },
			func() ports.Devices { return nil },
			func() ports.Devices { return nil },
			func() any { return nil },
		)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{st: new(platformtest.MemStore), rows: []proto.Session{row}}
			h := &fakeHost{FakeBase: new(platformtest.FakeBase), f: f}
			h.SetStore(f.st)
			o := new(Owner).Connect(h, tc.opts...)

			if got := o.managerID(); got != "" {
				t.Fatalf("managerID = %q, want empty", got)
			}
			if _, ok := o.physicalSession("mac", row.SessionID); ok {
				t.Fatal("physicalSession reported present without physical devices")
			}
			if err := o.nodeCall(t.Context(), "mac", "session.close", map[string]any{"session_id": row.SessionID}, nil); !errors.Is(err, assistantwire.ErrNoDevice) {
				t.Fatalf("nodeCall err = %v, want ErrNoDevice", err)
			}
			// ReclaimOnArchiveAsync is skipped cleanly without panicking when workspaces is nil.
			o.reclaimOnArchiveAsync(t.Context(), "mac", row.SessionID, row.Cwd)
			// ForceClose fails closed with ErrNoDevice when devices is nil and rolls back the provisional fence.
			if err := o.ForceClose(t.Context(), "mac", row.SessionID); !errors.Is(err, assistantwire.ErrNoDevice) {
				t.Fatalf("ForceClose err = %v, want ErrNoDevice", err)
			}
			// ListHTTP succeeds with empty manager and no blocked-bot filtering when agentDirs is nil.
			offline := row
			offline.Status, offline.State = proto.StatusOffline, proto.StateOffline
			f.list([]proto.Session{offline})
			if _, err := o.Set(t.Context(), "mac", offline.SessionID, true); err != nil {
				t.Fatal(err)
			}
			got := archiveRows(t, o)
			if len(got) != 1 || got[0].SessionID != offline.SessionID || got[0].Manager != "" {
				t.Fatalf("archiveRows = %+v", got)
			}
		})
	}
}

func TestWiredCollaboratorsApplyManagerIDAndAgentDirs(t *testing.T) {
	now := time.Now().Add(-time.Hour).UTC()
	keep := proto.Session{MachineID: "mac", SessionID: "keep-agent", Agent: "claude", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: now}
	hide := proto.Session{MachineID: "mac", SessionID: "blocked-bot", Agent: "claude", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: now}
	f := &fixture{st: new(platformtest.MemStore), rows: []proto.Session{keep, hide}}
	h := &fakeHost{FakeBase: new(platformtest.FakeBase), f: f}
	h.SetStore(f.st)
	devs := fakeDevices{f: f}
	o := new(Owner).Connect(h, WithCollaborators(
		func() string { return "mgr-42" },
		nil,
		func() ports.Devices { return devs },
		func() ports.Devices { return devs },
		func() any { return testBlockedDirs{blockedSession: hide.SessionID} },
	))
	for _, row := range []proto.Session{keep, hide} {
		if err := o.Record(t.Context(), row, true); err != nil {
			t.Fatal(err)
		}
	}
	got := archiveRows(t, o)
	if len(got) != 1 || got[0].SessionID != keep.SessionID || got[0].Manager != "mgr-42" {
		t.Fatalf("archiveRows = %+v, want only %s with manager mgr-42", got, keep.SessionID)
	}
	if row, ok := (nativeHost{o}).PhysicalSession("mac", keep.SessionID); !ok || row.SessionID != keep.SessionID {
		t.Fatalf("PhysicalSession = (%+v, %v), want %s", row, ok, keep.SessionID)
	}
	if err := o.nodeCall(context.Background(), "mac", "session.retire", map[string]any{"session_id": keep.SessionID}, nil); err != nil {
		t.Fatalf("nodeCall: %v", err)
	}
	if len(f.retired) != 1 || f.retired[0] != keep.SessionID {
		t.Fatalf("retired via nodeCall = %v, want [%s]", f.retired, keep.SessionID)
	}
}

type modeActorSpyDevices struct {
	ports.Devices
	actor  *devicewire.Actor
	method string
}

func (d *modeActorSpyDevices) CallNode(ctx context.Context, _, method string, _ json.RawMessage) (json.RawMessage, error) {
	d.method = method
	d.actor = devicewire.ModeActorOf(ctx)
	return json.RawMessage(`{}`), nil
}

func TestOwnerNodeCallModeActorTagging(t *testing.T) {
	explicit := &devicewire.Actor{Kind: "client", DeviceName: "laptop"}
	wantDefault := devicewire.AssistantModeActor()

	for _, tc := range []struct {
		name      string
		method    string
		ctx       context.Context
		wantNil   bool
		wantActor *devicewire.Actor
		wantSame  bool
	}{
		{
			name:      "DeviceSessionModes defaults missing mode actor to assistant",
			method:    assistantwire.DeviceSessionModes,
			ctx:       context.Background(),
			wantActor: wantDefault,
		},
		{
			name:      "DeviceSessionModes preserves explicit mode actor",
			method:    assistantwire.DeviceSessionModes,
			ctx:       devicewire.WithModeActor(context.Background(), explicit),
			wantActor: explicit,
			wantSame:  true,
		},
		{
			name:    "non-DeviceSessionModes does not inject mode actor",
			method:  "session.close",
			ctx:     context.Background(),
			wantNil: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &modeActorSpyDevices{}
			f := &fixture{st: new(platformtest.MemStore)}
			h := &fakeHost{FakeBase: new(platformtest.FakeBase), f: f}
			h.SetStore(f.st)
			o := new(Owner).Connect(h, WithCollaborators(
				nil,
				nil,
				func() ports.Devices { return spy },
				nil,
				nil,
			))

			if err := o.nodeCall(tc.ctx, "mac", tc.method, map[string]any{"session_id": "s1"}, nil); err != nil {
				t.Fatalf("nodeCall(%q): %v", tc.method, err)
			}
			if spy.method != tc.method {
				t.Fatalf("CallNode method = %q, want %q", spy.method, tc.method)
			}
			if tc.wantNil {
				if spy.actor != nil {
					t.Fatalf("mode actor = %+v, want nil", spy.actor)
				}
				return
			}
			if spy.actor == nil {
				t.Fatalf("mode actor = nil, want %+v", tc.wantActor)
			}
			if tc.wantSame && spy.actor != tc.wantActor {
				t.Fatalf("mode actor pointer = %p (%+v), want preserved %p (%+v)", spy.actor, spy.actor, tc.wantActor, tc.wantActor)
			}
			if *spy.actor != *tc.wantActor {
				t.Fatalf("mode actor = %+v, want %+v", spy.actor, tc.wantActor)
			}
		})
	}
}
