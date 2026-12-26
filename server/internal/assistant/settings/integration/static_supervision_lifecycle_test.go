package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// staticFleetDevices serves the test's machines and sessions from the local Devices layer, which is what the fleet
// inventory reads once fleetOn() is true.
type staticFleetDevices struct {
	platformtest.FakeDevices
	sessions map[string][]proto.Session
}

func (d *staticFleetDevices) Has(id string) bool { return id == "server" || id == "box" }

func (d *staticFleetDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Home: "/home/u/.persona"},
		{ID: "box", Name: "Box", Home: "/code"},
	}
}

func (d *staticFleetDevices) Summary(id string) (devices.Summary, bool) {
	for _, m := range d.List() {
		if m.ID == id {
			return m, true
		}
	}
	return devices.Summary{}, false
}

func (d *staticFleetDevices) Sessions(machine string) ([]proto.Session, bool) {
	// The manager decorates the returned sessions in place from concurrent snapshot and token-sync goroutines, so the
	// fake hands out a fresh slice and element copies, as the real inventory layer does.
	src := d.sessions[machine]
	out := make([]proto.Session, len(src))
	copy(out, src)
	return out, true
}

func (d *staticFleetDevices) Session(machine, sid string) (proto.Session, bool) {
	for _, c := range d.sessions[machine] {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}

func (d *staticFleetDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	var out []proto.Session
	for i := range d.sessions[machine] {
		c := d.sessions[machine][i]
		if keep(&c) {
			out = append(out, c)
		}
	}
	return out, true
}

// staticLifecycleSeq is the request op id sequence for one lifecycle test.
var staticLifecycleSeq atomic.Int64

// staticLifecycleService is a manager on the hub machine "server": the main conversation conv1 and the ordinary side
// conversation "side" are assistant sessions, and "box" runs the two coding agents the side supervises. The side is
// eligible through a conversation-only direction note, the same gate a real noted side uses (#41245).
func staticLifecycleService(t *testing.T) *assistant.Service {
	t.Helper()
	return staticLifecycleServiceWithStore(t, &platformtest.MemStore{})
}

// staticLifecycleServiceWithStore builds the same manager over a caller-supplied store (for example a store whose
// ledger reads fail, #41737).
func staticLifecycleServiceWithStore(t *testing.T, store assistant.Store) *assistant.Service {
	t.Helper()
	ctx := t.Context()
	must(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1"}))
	must(t, store.PutSetting(ctx, "assistant.supervision_roles", map[string]string{
		"6:serverconv1": "main",
		"6:serverside":  "side",
	}))
	must(t, store.PutSetting(ctx, "assistant.conversation_directions", map[string]any{
		"side": map[string]any{
			"by":                "user",
			"at":                time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
			"notes":             "Keep the acceptance criteria tight.",
			"conversation_only": true,
		},
	}))
	hub := newTrustSettingsTestHub(
		assistant.Device{ID: "server", Name: "Server", Home: "/home/u/.persona", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Box", Home: "/code", Online: true, Reachable: true},
	)
	assistantSession := func(id string) proto.Session {
		return proto.Session{SessionID: id, MachineID: "server", Assistant: true, Cwd: "/home/u/.persona/assistant",
			Status: proto.StatusIdle, UpdatedAt: time.Now()}
	}
	serverSessions := []proto.Session{assistantSession("conv1"), assistantSession("side")}
	boxSessions := []proto.Session{
		{SessionID: "sidew001", MachineID: "box", Cwd: "/code/sidew001", Agent: "claude", Launcher: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()},
		{SessionID: "sidew002", MachineID: "box", Cwd: "/code/sidew002", Agent: "claude", Launcher: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()},
	}
	hub.sessions["server"] = serverSessions
	hub.sessions["box"] = boxSessions
	devs := &staticFleetDevices{sessions: map[string][]proto.Session{
		"server": serverSessions,
		"box":    boxSessions,
	}}
	return assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
}

func staticLifecycleTools(t *testing.T, s *assistant.Service, catalogOnly bool) map[string]any {
	t.Helper()
	q := map[string]any{"session_id": "side", "assistant": true}
	if catalogOnly {
		q["catalog_only"] = true
	}
	raw, err := json.Marshal(q)
	must(t, err)
	out, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, raw)
	if err != nil || !handled {
		t.Fatalf("mcp.tools catalog=%v: handled=%v err=%v", catalogOnly, handled, err)
	}
	reply, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("mcp.tools reply %T", out)
	}
	return reply
}

func staticAdvertised(t *testing.T, s *assistant.Service) string {
	t.Helper()
	reply := staticLifecycleTools(t, s, false)
	tools, ok := reply["tools"].([]proto.Tool)
	if !ok {
		t.Fatalf("tools = %T", reply["tools"])
	}
	b, err := json.Marshal(tools)
	must(t, err)
	return string(b)
}

func staticDigest(t *testing.T, s *assistant.Service) string {
	t.Helper()
	reply := staticLifecycleTools(t, s, true)
	digest, _ := reply["catalog_digest"].(string)
	if digest == "" {
		t.Fatalf("catalog digest missing: %+v", reply)
	}
	return digest
}

func staticPolicy(t *testing.T, s *assistant.Service) (string, string) {
	t.Helper()
	resolved, err := s.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: "side", Params: map[string]any{},
	})
	if err != nil {
		t.Fatalf("SendParams: %v", err)
	}
	text, _ := resolved["supervision_instructions"].(string)
	role, _ := resolved["supervision_role"].(string)
	return text, role
}

func staticCall(t *testing.T, s *assistant.Service, session, name string, args map[string]any, via assistantwire.MCPCallVia) proto.ToolResult {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	must(t, err)
	params := map[string]any{
		"assistant":  true,
		"session_id": session,
		"name":       name,
		"args":       json.RawMessage(rawArgs),
		"op_id":      fmt.Sprintf("life-%d", staticLifecycleSeq.Add(1)),
	}
	if via != "" {
		params["via"] = string(via)
	}
	raw, err := json.Marshal(params)
	must(t, err)
	out, handled, err := s.NodeRequest(context.Background(), "server", "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("mcp.call %s/%s via %q: handled=%v err=%v", session, name, via, handled, err)
	}
	res, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("mcp.call result %T", out)
	}
	return res
}

var staticTodoID = regexp.MustCompile(`todo_[0-9a-f]+`)

// staticSupervise adopts agent sid through the real agent_supervise tool as the given conversation. Main is the
// bootstrap supervisor; a noted side can only adopt an agent it already started or owns.
func staticSupervise(t *testing.T, s *assistant.Service, caller, sid, title, criterion string) string {
	t.Helper()
	res := staticCall(t, s, caller, "agent_supervise", map[string]any{
		"machine": "box", "session_id": sid, "title": title, "done_when": []string{criterion},
	}, "")
	if res.IsError {
		t.Fatalf("agent_supervise %s/%s: %s", caller, sid, staticResultText(res))
	}
	id := staticTodoID.FindString(staticResultText(res))
	if id == "" {
		t.Fatalf("agent_supervise %s returned no todo id: %s", sid, staticResultText(res))
	}
	return id
}

// staticClose completes a todo through the owner HTTP route (the in-memory ledger keeps it without a database).
func staticClose(t *testing.T, s *assistant.Service, id string) {
	t.Helper()
	rec := assistantHTTPRequest(t, s, http.MethodPatch, "/api/v1/todos/"+id, "assistant", "full", `{"done":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("close %s: HTTP %d %s", id, rec.Code, rec.Body.String())
	}
}

func staticTransfer(t *testing.T, s *assistant.Service, caller, sid, supervisor string) {
	t.Helper()
	res := staticCall(t, s, caller, "agent_transfer", map[string]any{
		"machine": "box", "session_id": sid, "supervisor": supervisor,
	}, "")
	if res.IsError {
		t.Fatalf("agent_transfer %s/%s→%s: %s", caller, sid, supervisor, staticResultText(res))
	}
}

func staticResultText(res proto.ToolResult) string {
	b, _ := json.Marshal(res)
	return string(b)
}

// TestStaticToolsAndPolicyAcrossSupervisionLifecycle drives
// 无任务 → 首单 → 加单 → 关一单 → 移交剩余 → 再督办 → 全关 through the hub's mcp.tools, SendParams and mcp.call
// entry points. The advertised tools/list (names, schemas, loading marks and order), the catalog digest and the
// supervision fingerprint never move while tasks open, close or transfer; live authorization follows the ledger for
// both direct and folded calls. The protocol-level zero list_changed notification is asserted in internal/mcpserver
// (fold_test, compact_test); the hub catalog never depends on the task ledger (#41245).
func TestStaticToolsAndPolicyAcrossSupervisionLifecycle(t *testing.T) {
	s := staticLifecycleService(t)

	// Warm the discovery caches once before the baseline.
	_ = staticAdvertised(t, s)
	_ = staticDigest(t, s)
	surface0 := staticAdvertised(t, s)
	digest0 := staticDigest(t, s)
	if digest0 == "" {
		t.Fatal("folded catalog digest missing")
	}
	policy0, role0 := staticPolicy(t, s)
	if role0 != string(assistantwire.SupervisionRoleSide) ||
		!strings.Contains(policy0, prompts.RenderSupervisionSafety()) {
		t.Fatalf("baseline role %q and policy %d bytes do not carry the fixed side safety instruction", role0, len(policy0))
	}

	assertStable := func(stage string) {
		t.Helper()
		if got := staticAdvertised(t, s); got != surface0 {
			t.Fatalf("%s changed the advertised tools/list", stage)
		}
		if got := staticDigest(t, s); got != digest0 {
			t.Fatalf("%s changed the catalog digest", stage)
		}
		policy, role := staticPolicy(t, s)
		if policy != policy0 || role != role0 {
			t.Fatalf("%s changed the policy fingerprint: role %q→%q, bytes %d→%d", stage, role0, role, len(policy0), len(policy))
		}
	}

	assertDenied := func(stage, session, sid, name string) {
		t.Helper()
		args := map[string]any{"machine": "box", "session_id": sid}
		if name == "agent_send" {
			args["text"] = "continue"
		}
		for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold} {
			res := staticCall(t, s, session, name, args, via)
			if !res.IsError {
				t.Fatalf("%s: %s via %q was allowed after revocation: %s", stage, name, via, staticResultText(res))
			}
		}
	}
	assertAllowed := func(stage, session, sid string) {
		t.Helper()
		for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold} {
			res := staticCall(t, s, session, "agent_read",
				map[string]any{"machine": "box", "session_id": sid}, via)
			text := staticResultText(res)
			if res.IsError && (strings.Contains(text, "another conversation now supervises") || strings.Contains(text, "task this agent ran for has ended")) {
				t.Fatalf("%s: %s via %q was refused despite authority: %s", stage, session, via, text)
			}
		}
	}
	// assertDeniedVariants proves the gate normalizes every target spelling the execution tools accept: the
	// deprecated agent_read id alias and case-insensitive machine/session_id keys must not bypass revocation (#41737).
	assertDeniedVariants := func(stage, session, sid string) {
		t.Helper()
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"agent_read", map[string]any{"machine": "box", "id": sid}},
			{"agent_read", map[string]any{"MACHINE": "box", "Session_ID": sid}},
			{"agent_send", map[string]any{"Machine": "box", "SESSION_ID": sid, "text": "continue"}},
		} {
			for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold} {
				res := staticCall(t, s, session, tc.name, tc.args, via)
				text := staticResultText(res)
				if !res.IsError ||
					(!strings.Contains(text, "another conversation now supervises") && !strings.Contains(text, "task this agent ran for has ended")) {
					t.Fatalf("%s: %s target variant %v via %q was not revoked-denied: %s", stage, tc.name, tc.args, via, text)
				}
			}
		}
	}

	// 1. The first task: main adopts the agent (the bootstrap path), then hands it to the noted side.
	task1 := staticSupervise(t, s, "conv1", "sidew001", "criteria one", "criteria one")
	assertStable("first adoption")
	staticTransfer(t, s, "conv1", "sidew001", "side")
	assertStable("first task")
	assertAllowed("first task", "side", "sidew001")

	// 2. Second task, adopted and handed over the same way.
	task2 := staticSupervise(t, s, "conv1", "sidew002", "criteria two", "criteria two")
	assertStable("second adoption")
	staticTransfer(t, s, "conv1", "sidew002", "side")
	assertStable("second task")
	assertAllowed("second task", "side", "sidew002")

	// 3. Close one: the remaining task keeps the side eligible; the closed agent is revoked immediately.
	staticClose(t, s, task1)
	assertStable("close one task")
	assertDenied("closed task1", "side", "sidew001", "agent_read")
	assertDenied("closed task1", "side", "sidew001", "agent_send")
	assertDeniedVariants("closed task1", "side", "sidew001")
	assertAllowed("remaining task", "side", "sidew002")

	// 4. Transfer the remaining task to main: the former supervisor loses live authority at once.
	staticTransfer(t, s, "side", "sidew002", "conv1")
	assertStable("transfer")
	assertDenied("transferred task", "side", "sidew002", "agent_read")
	assertDenied("transferred task", "side", "sidew002", "agent_send")
	assertDeniedVariants("transferred task", "side", "sidew002")
	assertAllowed("new supervisor", "conv1", "sidew002")

	// 5. Re-supervise: main moves it back to the side; it is authorized again.
	staticTransfer(t, s, "conv1", "sidew002", "side")
	assertStable("re-supervise")
	assertAllowed("re-supervised", "side", "sidew002")

	// 6. Close the last task: direct and folded calls from the former supervisor fail closed; main retains access.
	staticClose(t, s, task2)
	assertStable("close all tasks")
	assertDenied("all closed", "side", "sidew002", "agent_read")
	assertDenied("all closed", "side", "sidew002", "agent_send")
	assertAllowed("main after close", "conv1", "sidew002")

	// The six supervision tools remain in the static catalog as deferred fold-callable tools, never promoted.
	reply := staticLifecycleTools(t, s, false)
	if reply["folding"] != true {
		t.Fatalf("expected a folded catalog, got folding=%v", reply["folding"])
	}
	tools, ok := reply["tools"].([]proto.Tool)
	if !ok {
		t.Fatalf("tools = %T", reply["tools"])
	}
	byName := map[string]proto.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{"agent_read", "agent_send", "agents_list", "ask_escalate", "interaction_answer", "supervision_finish"} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("supervision tool %s disappeared from the static catalog", name)
		}
		if !tool.DeferLoading {
			t.Fatalf("%s was promoted into the fixed core; supervision tools stay fold-callable (#41245)", name)
		}
	}
}
