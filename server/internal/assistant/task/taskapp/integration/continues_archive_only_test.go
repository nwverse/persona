package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// archiveChatID is a runtime chat (no terminal, advertises session.close) a to-do's Agent ran in on "box".
const archiveChatID = "chat-0f4e2c1a"

// archiveOnlyHub is a node whose runtime has let go of its chats: session.close and session.stop answer the node's
// authoritative not_found, and session.info answers no proof either way. nodeHides names chats the hub's list still
// shows (the archive rows it appends after the node's own) but the node itself no longer lists.
type archiveOnlyHub struct {
	*resumeFakeHub
	local     bool // the local fleet's node: its sessions.list is what it lists itself (the archive is the manager's)
	stopMu    sync.Mutex
	stops     []string
	nodeHides map[string]bool // guarded by mu
}

func (h *archiveOnlyHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	var in struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(p.Params, &in)
	switch p.Method {
	case "session.close", "session.stop":
		h.stopMu.Lock()
		h.stops = append(h.stops, p.Method+":"+in.SessionID)
		h.stopMu.Unlock()
		return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "no such session on this computer"}
	case "session.info":
		return nil, &rpc.Error{Code: "runtime_away", Message: "the runtime is not connected"}
	case devicewire.MethodSessionsExists:
		rows, _ := h.nodeRows(p.Device)
		exists := slices.ContainsFunc(rows, func(s proto.Session) bool { return proto.SessionNamesID(s, in.SessionID) })
		return json.Marshal(map[string]bool{"exists": exists})
	case assistantwire.DeviceSessionsList:
		if h.local {
			rows, _ := h.nodeRows(p.Device)
			return json.Marshal(map[string]any{"sessions": rows})
		}
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

// nodeRows are the rows the node itself lists on machine.
func (h *archiveOnlyHub) nodeRows(machine string) ([]proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rows, ok := h.sessions[machine]
	return slices.DeleteFunc(slices.Clone(rows), func(s proto.Session) bool { return h.nodeHides[s.SessionID] }), ok
}

func (h *archiveOnlyHub) stopCalls() []string {
	h.stopMu.Lock()
	defer h.stopMu.Unlock()
	return slices.Clone(h.stops)
}

// archiveOnlyDevices is the local fleet over archiveOnlyHub's node, whose current connection listed its sessions.
type archiveOnlyDevices struct {
	*devices.Devices
	hub *archiveOnlyHub
}

func (d *archiveOnlyDevices) Has(id string) bool         { return id == "server" || id == "box" }
func (d *archiveOnlyDevices) Canonical(id string) string { return id }
func (d *archiveOnlyDevices) List() []devices.Summary {
	return []devices.Summary{{ID: "server", Name: "Server", Online: true, Reachable: true}, {ID: "box", Name: "Box", Online: true, Reachable: true}}
}
func (d *archiveOnlyDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, d.Has(id)
}
func (d *archiveOnlyDevices) Sessions(id string) ([]proto.Session, bool) { return d.hub.nodeRows(id) }
func (d *archiveOnlyDevices) Session(id, sid string) (proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return sessionIn(rows, ok, sid)
}
func (d *archiveOnlyDevices) CurrentConnectionListed(id string) bool { return d.Has(id) }
func (d *archiveOnlyDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *archiveOnlyDevices) CallNode(ctx context.Context, device, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: device, Method: method, Params: params})
}

// #12475 follow-up: a continuation stops its runtime predecessor only on its runtime's word, so a runtime row's cached
// offline or archived status is no stop. A row only the hub's archive keeps, which the node itself no longer lists, is
// not the node's row at all: the node's authoritative not_found then lets the stale link go and the replacement starts
// on the same to-do. A row the node itself still lists, offline or archived, stays fail-closed against that answer.
// Both the local fleet (the archive applied in this manager) and the hub's list (archive rows appended) are covered.
func TestContinuationReleasesAnArchiveOnlyRuntimePredecessor(t *testing.T) {
	for _, path := range []string{"local_fleet", "hub_list"} {
		for _, nodeLists := range []bool{false, true} {
			name := path + "/archive_only"
			if nodeLists {
				name = path + "/node_still_lists_it"
			}
			t.Run(name, func(t *testing.T) {
				svc, hub, todoID := archiveOnlyContinuation(t, path == "local_fleet", nodeLists)
				res, err := runToolJSON(t, svc, "lead0001", "task_plan", map[string]any{"tasks": []map[string]any{{
					"title": "Continue the chat's work", "prompt": "Carry on where the chat stopped.", "machine": "box",
					"cwd": "/code/app", "workspace": "none", "readonly": true, "permission": "bypassPermissions",
					"why": "The repository is on box", "continues": todoID, "continues_why": "Replace the stopped chat",
				}}})
				if len(hub.stopCalls()) == 0 && !nodeLists {
					t.Fatalf("no stop reached the node: %v %s", err, res)
				}
				if nodeLists {
					if !strings.Contains(fmt.Sprint(err)+res, "cannot stop agent") || hub.startCount() != 0 {
						t.Fatalf("a row the node still lists was let go: starts=%d %v %s", hub.startCount(), err, res)
					}
					return
				}
				if err != nil || strings.Contains(res, "cannot stop agent") {
					t.Fatalf("an archive-only predecessor blocked the continuation: %v %s", err, res)
				}
				waitUntil(t, "the replacement start", func() bool { return hub.startCount() > 0 })
				if hub.startCount() != 1 {
					t.Fatalf("replacement starts = %d, want 1 on the same to-do", hub.startCount())
				}
			})
		}
	}
}

// archiveOnlyContinuation links archiveChatID on box to a to-do while the node lists it working, then leaves it as the
// test asks: still listed by the node but offline (nodeLists), or gone from the node and kept only as the hub archive's
// row (on the local fleet: an archive record the manager applies; on the hub's list: a row the node does not list).
func archiveOnlyContinuation(t *testing.T, fleet, nodeLists bool) (*assistant.Service, *archiveOnlyHub, string) {
	t.Helper()
	hub := &archiveOnlyHub{resumeFakeHub: newResumeFakeHub(), local: fleet}
	st := newWaitUntilIntegrationStore()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "leaders": []string{"lead0001"}, "orchestration_policy": "autonomous",
	}); err != nil {
		t.Fatal(err)
	}
	closeable := true
	chat := proto.Session{SessionID: archiveChatID, MachineID: "box", Agent: "claude", SourceKind: proto.SourceRuntime,
		SourceInstanceID: proto.EngineOrca, Status: proto.StatusWorking, Cwd: "/code/app", StartedByPersona: true,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Close: &closeable}}
	stale := chat
	stale.Status = proto.StatusOffline
	if fleet && !nodeLists {
		// The record the manager keeps of the chat: restored, so the whole list shows the archive's row once the node stops.
		rec := archiveread.Record{Session: archiveread.KeepSession(archiveread.Snapshot(stale)), ChangedAt: time.Now().Add(-time.Hour).UTC()}
		if err := st.PutSetting(t.Context(), "sessions.archived", map[string]archiveread.Record{archiveread.RuntimeListID("box", archiveChatID): rec}); err != nil {
			t.Fatal(err)
		}
	}
	hub.setSessions("server", proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", chat)
	opts := assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}}
	if fleet {
		opts.Devices = &archiveOnlyDevices{Devices: devices.New(devices.Options{}), hub: hub}
	}
	svc := newService(opts)
	if res, err := runToolJSON(t, svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": archiveChatID, "text": "Fix the login handler",
		"task": map[string]any{"title": "Fix login", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("adopt task: %v (%s)", err, res)
	}
	list := request[struct {
		Todos []todoAPIView `json:"todos"`
	}](t, svc, "GET", "/api/v1/todos", "full", nil, 200)
	if len(list.Todos) != 1 {
		t.Fatalf("want 1 todo, got %d", len(list.Todos))
	}
	switch {
	case nodeLists:
		hub.setSessions("box", stale) // the runtime is away: the node still lists its chat, offline
	case fleet:
		hub.setSessions("box") // the node lists it no more; the manager's archive record keeps its row
	default:
		hub.mu.Lock()
		hub.nodeHides = map[string]bool{archiveChatID: true} // the hub's list keeps the archive's row; the node lists it no more
		hub.mu.Unlock()
		hub.setSessions("box", stale)
	}
	return svc, hub, list.Todos[0].ID
}
