package logicalhistory

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type recentStartStubDevices struct {
	ports.Devices
	sessions map[string][]proto.Session
	onCall   func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error)
}

func (s *recentStartStubDevices) Has(machine string) bool         { return machine == "devbox" }
func (s *recentStartStubDevices) Canonical(machine string) string { return machine }
func (s *recentStartStubDevices) Summary(machine string) (devices.Summary, bool) {
	if machine != "devbox" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "devbox", Online: true, Reachable: true}, true
}
func (s *recentStartStubDevices) Shown(machine string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, machine == "devbox"
}
func (s *recentStartStubDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range s.sessions[machine] {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (s *recentStartStubDevices) Sessions(machine string) ([]proto.Session, bool) {
	return append([]proto.Session(nil), s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	return append(dst, s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if s.onCall != nil {
		return s.onCall(ctx, machine, method, raw)
	}
	return nil, nil
}

type recentStartWiring struct {
	WritePort
}

func (recentStartWiring) PhysicalAliases(machine string) []string { return []string{machine} }
func (recentStartWiring) PhysicalLogicalIndex(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (recentStartWiring) LogicalCall(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (recentStartWiring) ForgetSearchRefusals() {}

func TestLogicalDevicesObservesAssistantStartUntilNodeListsIt(t *testing.T) {
	devs := &recentStartStubDevices{
		sessions: map[string][]proto.Session{"devbox": {}},
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != "assistant.send" {
				return json.RawMessage(`{}`), nil
			}
			return json.RawMessage(`{"session_id":"0cc1bb7d-8fef-45bf-a645-ea48416b0aa5","permission_mode":"bypassPermissions"}`), nil
		},
	}
	base := platformtest.NewBase(t)
	c := New(fakeHost{base}, nil)
	c.w = recentStartWiring{}
	ld := NewLogicalDevices(devs, c)

	reqRaw, _ := json.Marshal(map[string]any{
		"cwd":      "/home/user/.persona/assistant",
		"launcher": "claude",
		"model":    "claude-opus",
		"text":     "Check the source code",
	})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", reqRaw); err != nil {
		t.Fatalf("CallNode(assistant.send): %v", err)
	}

	// 1. Before node lists it, ReadSession and ReadSessionsSnapshot both return the newly started row.
	row, ok, err := ld.ReadSession("devbox", "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5", false)
	if err != nil || !ok || !row.Assistant || row.Status != proto.StatusWorking || row.Launcher != "claude" {
		t.Fatalf("ReadSession before node list = (%+v, ok=%v, err=%v)", row, ok, err)
	}
	list, found, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].SessionID != "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5" {
		t.Fatalf("ReadSessionsSnapshot before node list = (%+v, found=%v, err=%v)", list, found, err)
	}

	// 2. Follow-up sends (with non-empty session_id) do not fabricate new recent-start entries.
	followRaw, _ := json.Marshal(map[string]any{"session_id": "existing-chat", "text": "hello"})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", followRaw); err != nil {
		t.Fatalf("follow-up CallNode: %v", err)
	}

	// 3. Once the node reports the real row, the real row replaces and clears the fallback.
	devs.sessions["devbox"] = []proto.Session{{
		MachineID: "devbox",
		SessionID: "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5",
		Assistant: true,
		Title:     "Real node title",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}}
	list, found, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].Title != "Real node title" || list[0].Status != proto.StatusIdle {
		t.Fatalf("ReadSessionsSnapshot after node list = (%+v, found=%v, err=%v)", list, found, err)
	}
	devs.sessions["devbox"] = nil
	list, _, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ReadSessionsSnapshot after reconciliation = (%+v, err=%v), want empty", list, err)
	}
}

func TestLogicalDevicesObservesWorkSessionStartAndClose(t *testing.T) {
	for _, startMethod := range []string{"session.start", devicewire.MethodStartWorkSession} {
		t.Run(startMethod, func(t *testing.T) {
			const sid = "1aa2bb3c-4dd5-4678-9abc-def012345678"
			devs := &recentStartStubDevices{
				sessions: map[string][]proto.Session{"devbox": {}},
				onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
					if method == startMethod {
						return json.Marshal(map[string]any{
							"session": proto.Session{
								SessionID:        sid,
								Agent:            "claude",
								Cwd:              "/workspace/repo",
								Status:           proto.StatusIdle,
								Starting:         true,
								StartedByPersona: true,
							},
						})
					}
					return json.RawMessage(`{"ok":true}`), nil
				},
			}
			base := platformtest.NewBase(t)
			c := New(fakeHost{base}, nil)
			c.w = recentStartWiring{}
			ld := NewLogicalDevices(devs, c)

			if _, err := ld.CallNode(context.Background(), "devbox", startMethod, json.RawMessage(`{"cwd":"/workspace/repo"}`)); err != nil {
				t.Fatalf("CallNode(%s): %v", startMethod, err)
			}

			// Immediately visible before sessions.list catches up.
			row, ok, err := ld.ReadSession("devbox", sid, false)
			if err != nil || !ok || row.Assistant || row.Agent != "claude" || !row.Starting {
				t.Fatalf("ReadSession after %s = (%+v, ok=%v, err=%v)", startMethod, row, ok, err)
			}
			list, found, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
			if err != nil || !found || len(list) != 1 || list[0].SessionID != sid {
				t.Fatalf("ReadSessionsSnapshot after %s = (%+v, found=%v, err=%v)", startMethod, list, found, err)
			}

			// Explicit close clears the temporary recent-start entry immediately.
			closeRaw, _ := json.Marshal(map[string]any{"session_id": sid})
			if _, err := ld.CallNode(context.Background(), "devbox", "session.close", closeRaw); err != nil {
				t.Fatalf("CallNode(session.close): %v", err)
			}
			list, _, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
			if err != nil || len(list) != 0 {
				t.Fatalf("ReadSessionsSnapshot after session.close = (%+v, err=%v), want empty", list, err)
			}
		})
	}
}

type completenessStubDevices struct {
	recentStartStubDevices
	listed   bool
	complete bool
}

var _ fleetinventory.AtomicSessionStateSnapshotter = (*completenessStubDevices)(nil)

func (d *completenessStubDevices) AtomicSessionsSnapshotState(dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	if machine != "devbox" {
		return dst, false, false, false
	}
	return append(dst, d.sessions[machine]...), true, d.listed, d.complete
}

func TestPhysicalSessionUnlistedFailsClosedOnIncompleteSnapshot(t *testing.T) {
	devs := &completenessStubDevices{
		recentStartStubDevices: recentStartStubDevices{
			sessions: map[string][]proto.Session{"devbox": {{SessionID: "other-live", Agent: "claude"}}},
		},
		listed:   true,
		complete: false,
	}
	if PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned true for an incomplete live snapshot")
	}

	devs.complete = true
	if !PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned false when complete snapshot omitted session")
	}

	aliased := proto.Session{SessionID: "canon-worker", Agent: "claude"}
	aliased.SetAliases([]string{"active-worker"})
	devs.sessions["devbox"] = []proto.Session{aliased}
	if PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned true for an aliased session")
	}
}
