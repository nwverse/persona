package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"github.com/nwverse/persona/server/internal/wireids"
)

func answerDiscovery(hub *runtimeHub, answer func(assistantwire.MCPToolsQuery) (any, error, bool)) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	previous := hub.answer
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != assistantwire.NodeMCPTools {
			if previous != nil {
				return previous(method, raw)
			}
			return nil, nil, false
		}
		var q assistantwire.MCPToolsQuery
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err, true
		}
		return answer(q)
	}
}

func TestToolVisibilityRuntimeDiscoveryAndHooks(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	mode := atomic.Value{}
	mode.Store(assistantwire.ToolVisibilityOpen)
	var adapterRule atomic.Pointer[assistantwire.ToolVisibilityRule]
	var mu sync.Mutex
	var requests []assistantwire.MCPToolsQuery
	answerDiscovery(hub, func(p assistantwire.MCPToolsQuery) (any, error, bool) {
		mu.Lock()
		requests = append(requests, p)
		mu.Unlock()
		decision := assistantwire.ToolVisibilityDecision{Mode: mode.Load().(assistantwire.ToolVisibilityMode)}
		if decision.Mode == assistantwire.ToolVisibilityCheck {
			decision.Denylist = []string{"example_api"}
			if rule := adapterRule.Load(); rule != nil {
				decision.Allowlist, decision.Denylist = rule.Allowlist, rule.Denylist
			}
		}
		reply := assistantwire.MCPToolsReply{}
		if p.SessionID != "" || decision.Mode == assistantwire.ToolVisibilityFailClosed {
			reply.ToolVisibility = &decision
		}
		if !p.VisibilityOnly {
			reply.Tools = decision.Filter([]proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}}, compat.MCPToolIdentity)
		}
		return reply, nil, true
	})

	installVisibilityGate(t, n, "Run the example.", "echo ran \"$*\"\n")
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	list := func(session string) []proto.Tool {
		t.Helper()
		var result assistantwire.MCPToolsReply
		if err := host.peer.Call(ctx, assistantwire.NodeMCPTools, map[string]any{"assistant": true, "session_id": session}, &result); err != nil {
			t.Fatal(err)
		}
		if result.ToolVisibility != nil {
			t.Fatal("manager visibility metadata leaked to the runtime")
		}
		return result.Tools
	}
	call := func() proto.ToolResult {
		t.Helper()
		var result proto.ToolResult
		if err := host.peer.Call(ctx, "mcp.call", map[string]any{
			"name": compat.MCPToolNames([]string{"example_api"})[1], "args": map[string]any{"args": []string{"GET", "/me"}},
			"session_id": sid, "assistant": true,
		}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	requestSnapshot := func() []assistantwire.MCPToolsQuery {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
	if got := toolList(list("")); !strings.Contains(got, "example_api") {
		t.Fatalf("legacy session-less registration lost its local catalog: %q", got)
	}
	for range 2 {
		if result := call(); result.IsError || !strings.Contains(result.Content[0].Text, "ran GET /me") {
			t.Fatalf("default-open local gate call failed: %+v", result)
		}
	}
	initial := requestSnapshot()
	if len(initial) != 2 || initial[0].SessionID != "" || initial[0].VisibilityOnly ||
		initial[1].SessionID.String() != sid || !initial[1].VisibilityOnly {
		t.Fatalf("expected only the initial attributed local check: %+v", initial)
	}
	list(sid)
	if result := call(); result.IsError || len(requestSnapshot()) != 3 {
		t.Fatalf("an ordinary attributed discovery added a per-call RPC: %+v / %+v", result, requestSnapshot())
	}

	mode.Store(assistantwire.ToolVisibilityFailClosed)
	invalidateDiscovery(t, ctx, hub)
	if result := call(); !result.IsError || result.Content[0].Text != toolgate.Denied().Content[0].Text {
		t.Fatalf("a fail-closed decision admitted the gate: %+v", result)
	}
	mode.Store(assistantwire.ToolVisibilityOpen)
	if result := call(); result.IsError {
		t.Fatalf("the node did not recover its cached FailClosed decision: %+v", result)
	}
	mode.Store(assistantwire.ToolVisibilityCheck)
	invalidateDiscovery(t, ctx, hub)
	if got := toolList(list(sid)); strings.Contains(got, "example_api") {
		t.Fatalf("denied local gate advertised by runtime: %q", got)
	}
	if result := call(); !result.IsError {
		t.Fatalf("denied runtime gate ran: %+v", result)
	}
	input, _ := json.Marshal(map[string]string{"session_id": sid, "hook_event_name": "PreToolUse", "tool_name": compat.MCPToolNames([]string{"example_api"})[1]})
	out, err := n.hookRequest(ctx, sockRequest{Kind: "hook", Input: input}, nil, nil)
	raw, _ := json.Marshal(out)
	if err != nil || !strings.Contains(string(raw), `"permissionDecision":"deny"`) {
		t.Fatalf("the MCP hook allowed a denied alias: %s (%v)", raw, err)
	}
	for _, tc := range []struct {
		rule assistantwire.ToolVisibilityRule
		deny bool
	}{
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_plan"}}},
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_dispatch"}}, deny: true},
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_plan"}, Denylist: []string{"task_dispatch"}}, deny: true},
	} {
		adapterRule.Store(&tc.rule)
		input, _ := json.Marshal(map[string]string{"session_id": sid, "hook_event_name": "PreToolUse", "tool_name": "mcp__persona__task_dispatch"})
		out, err := n.hookRequest(ctx, sockRequest{Kind: "hook", Input: input}, nil, nil)
		raw, _ := json.Marshal(out)
		if err != nil || strings.Contains(string(raw), `"permissionDecision":"deny"`) != tc.deny {
			t.Fatalf("task_dispatch hook with %+v: %s (%v)", tc.rule, raw, err)
		}
	}
	for _, tc := range []struct {
		session, role, routine, want string
		known                        bool
	}{
		{session: sid, role: "routine", routine: "rt_node_attested", want: "rt_node_attested", known: true},
		{session: sid, role: "task_agent", routine: "rt_not_a_page_routine"},
		{session: "unknown"},
		{session: sid},
	} {
		st := recordtest.Of(n.state, tc.session)
		st.ModelSource = modelhttp.Source{Role: tc.role, Routine: tc.routine}
		recordtest.Put(n.state, tc.session, st)
		got := n.catalog().Normalize(assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(tc.session), ModelSourceKnown: true, ModelSourceRoutine: "rt_from_model_arguments"})
		if got.ModelSourceKnown != tc.known || got.ModelSourceRoutine != tc.want {
			t.Fatalf("node-owned attestation for %+v = %+v", tc, got)
		}
	}
}

func TestToolVisibilityUsesSessionProfileAttestation(t *testing.T) {
	n, _ := testNode(t)
	catalog := n.catalog()
	q := assistantwire.MCPToolsQuery{SessionID: "local", SessionProfile: assistantwire.SessionProfileRouter, RouterStartOpID: "claimed", RouterPreassignedSession: "claimed"}
	if got := catalog.Normalize(q); got.SessionProfile != "" || got.RouterStartOpID != "" || got.RouterPreassignedSession != "" {
		t.Fatalf("caller supplied a router identity: %+v", got)
	}
	recordtest.Put(n.state, "local", recordtest.Row{SessionProfile: string(assistantwire.SessionProfileRouter), StartOpID: "start", RouterPreassignedID: "assigned"})
	got := catalog.Normalize(assistantwire.MCPToolsQuery{SessionID: "local"})
	if got.SessionProfile != assistantwire.SessionProfileRouter || got.RouterStartOpID != "start" || got.RouterPreassignedSession != "assigned" {
		t.Fatalf("missing recorded router identity: %+v", got)
	}
}

// Conversations start and exit while tool queries look up which routine runs them.
func TestMCPQueryAttestationReadsTheProcessIndexLocked(t *testing.T) {
	n, _ := testNode(t)
	p := testProcAt(agentexec.ProcessStart{ID: "live"}, agentexec.ProcessRun{}, modelExecution{Execution: modelswitch.Execution{Source: modelhttp.Source{Role: "routine", Routine: "rt_live"}}})
	attested := func(id wireids.SessionID) string {
		return n.catalog().Normalize(assistantwire.MCPToolsQuery{SessionID: id}).ModelSourceRoutine
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 500 {
			n.mu.Lock()
			n.processes.Register("live", "proc-key", p)
			n.mu.Unlock()
			n.mu.Lock()
			n.processes.Forget("live", "proc-key", p)
			n.mu.Unlock()
		}
	})
	for range 500 {
		attested("live")
		attested("proc-key")
	}
	wg.Wait()
	n.processes.Register("live", "proc-key", p)
	if live, starting := attested("live"), attested("proc-key"); live != "rt_live" || starting != "rt_live" {
		t.Fatalf("attested %q by session and %q by provisional key, want rt_live", live, starting)
	}
}

func TestToolVisibilityResumeDiscardsOpenDecisions(t *testing.T) {
	var requests atomic.Int32
	var restrict atomic.Bool
	r := startResidentAttachWithRequests(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPTools {
			return struct{}{}, nil
		}
		requests.Add(1)
		mode := assistantwire.ToolVisibilityOpen
		if restrict.Load() {
			mode = assistantwire.ToolVisibilityFailClosed
		}
		return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: mode}}, nil
	})
	defer r.end()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	n := r.node.Load()
	for range 2 {
		if !n.catalog().Visible(ctx, "session", "example_api") {
			t.Fatal("initial local tool was blocked")
		}
	}
	if count := requests.Load(); count != 1 {
		t.Fatalf("initial local calls sent %d visibility requests", count)
	}
	resumeVisibilityTransport(t, ctx, r, func() { restrict.Store(true) })
	if n.catalog().Visible(ctx, "session", "example_api") || requests.Load() != 2 || r.made.Load() != 1 {
		t.Fatalf("resume reused old authorization, requests=%d nodes=%d", requests.Load(), r.made.Load())
	}
}

// The runtime appends its local tools to a cloned catalog on every call.
func TestRuntimeToolCatalogGateClone(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	var calls atomic.Int32
	answerDiscovery(hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		toolName := fmt.Sprintf("tool_%s_%t_%s_%s", q.SessionID, q.Assistant, q.ToolSet, q.CallerCwd)
		return assistantwire.MCPToolsReply{
			Revision: "rev-1",
			Tools: []proto.Tool{{
				Name:        toolName,
				Description: "base",
				InputSchema: json.RawMessage(`{"type":"object"}`),
				Shell:       []string{"cmd"},
			}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{
				Mode:     assistantwire.ToolVisibilityCheck,
				Denylist: []string{"blocked_tool"},
			},
		}, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Repeated runtime mcp.tools calls appending gateTools must never accumulate duplicate gate tools.
	installVisibilityGate(t, n, "Run example.", "echo ok\n")
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)

	beforeRuntime := calls.Load()
	for round := range 3 {
		var result struct{ Tools []proto.Tool }
		if err := host.peer.Call(ctx, assistantwire.NodeMCPTools, map[string]any{"assistant": true, "session_id": sid}, &result); err != nil {
			t.Fatalf("runtime mcp.tools round %d: %v", round, err)
		}
		gateCount := 0
		for _, tool := range result.Tools {
			if tool.Name == "example_api" {
				gateCount++
			}
		}
		if gateCount != 1 {
			t.Fatalf("round %d: expected 1 gate tool, got %d (%+v)", round, gateCount, result.Tools)
		}
	}
	if got := calls.Load() - beforeRuntime; got != 1 {
		t.Fatalf("3 runtime mcp.tools calls triggered %d hub RPCs, want 1", got)
	}
}

func TestDiscoverMCPSnapshotClearedOnTransportResume(t *testing.T) {
	var requests atomic.Int32
	var rev atomic.Value
	rev.Store("before-resume")
	r := startResidentAttachWithRequests(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPTools {
			return struct{}{}, nil
		}
		requests.Add(1)
		cur := rev.Load().(string)
		return assistantwire.MCPToolsReply{
			Revision:       cur,
			Tools:          []proto.Tool{{Name: "tool_" + cur}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil
	})
	defer r.end()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	n := r.node.Load()
	q := assistantwire.MCPToolsQuery{SessionID: "resume-sess", Assistant: true, WithVisibility: true}

	for range 2 {
		got, err := n.catalog().Discover(ctx, q)
		if err != nil || got.Revision != "before-resume" {
			t.Fatalf("pre-resume discoverMCP = (%+v, %v)", got, err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("pre-resume requests = %d, want 1", requests.Load())
	}

	resumeVisibilityTransport(t, ctx, r, func() { rev.Store("after-resume") })
	got, err := n.catalog().Discover(ctx, q)
	if err != nil || got.Revision != "after-resume" || requests.Load() != 2 {
		t.Fatalf("post-resume discoverMCP reused stale snapshot: (%+v, %v, requests=%d)", got, err, requests.Load())
	}
}

func TestAgyAssistantDispatchPrewarmsMCPDiscovery(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	var mcpCalls atomic.Int32
	prewarmDone := make(chan struct{}, 1)
	answerDiscovery(hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		mcpCalls.Add(1)
		select {
		case prewarmDone <- struct{}{}:
		default:
		}
		return assistantwire.MCPToolsReply{
			Revision:       "prewarm-rev",
			Tools:          []proto.Tool{{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil, true
	})

	hello := assistantRuntimeHello()
	hello["runtime"], hello["launcher"], hello["agent"] = agyAgent, agyAgent, agyAgent
	host := dialRuntime(t, n, hello)
	const sid = "agy-11111111-2222-3333-4444-555555555555"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}

	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": agyAgent, "cwd": cwd, "text": "hello"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-prewarmDone:
	case <-time.After(5 * time.Second):
		t.Fatal("antigravity assistant dispatch did not trigger MCP prewarm")
	}
	waitFor(t, "prewarmed snapshot cached", func() bool {
		return n.toolGate.SnapshotCount() > 0
	})
	got, err := n.catalog().Discover(t.Context(), assistantwire.MCPToolsQuery{
		SessionID: sid, Assistant: true, CallerCwd: cwd, WithVisibility: true, WithSOTASurface: true, WithSOTASurfaceScene: true,
		SOTAClient: &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000},
	})
	if err != nil || got.Revision != "prewarm-rev" || mcpCalls.Load() != 1 {
		t.Fatalf("discoverMCP after prewarm = (%+v, %v, calls=%d), want cached prewarm-rev with 1 hub RPC", got, err, mcpCalls.Load())
	}
}

func installVisibilityGate(t *testing.T, n *Node, description, scriptBody string) {
	t.Helper()
	skills := filepath.Join(n.home, ".persona", "skills")
	t.Setenv("PERSONA_SKILLS_DIR", skills)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n.dir = filepath.Join(n.home, ".persona")
	script := filepath.Join(skills, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skills, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeexe.Write(t, script, "#!/bin/bash\n"+scriptBody)
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	gate := exampleGate("")
	gate.Tool = &proto.GateTool{Name: "example_api", Description: description}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now().Add(time.Hour))
}

func resumeVisibilityTransport(t *testing.T, ctx context.Context, r *residentAttach, change func()) {
	t.Helper()
	r.first.Close()
	select {
	case <-r.lost:
	case <-ctx.Done():
		t.Fatal("transport loss not observed")
	}
	change()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	r.extra <- b
	if err := r.hub.Resume(ctx, a, a); err != nil {
		t.Fatal(err)
	}
	if err := r.hub.Call(ctx, "ping", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMCPOutdatedEvictsSession(t *testing.T) {
	n, hub := runtimeNode(t)
	ask, cached := mcpRelayChecked(t, n, hub)
	hub.mu.Lock()
	relay := hub.answer
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		result, err, ok := relay(method, raw)
		switch method {
		case "mcp.tools":
			result = assistantwire.MCPToolsReply{Revision: "r1", Tools: []proto.Tool{{Name: "kb_search"}}}
		case "mcp.call":
			result = proto.ErrorResult("schema_outdated", "refresh", 0)
		}
		return result, err, ok
	}
	hub.mu.Unlock()
	ask(mcpTools(false, "chat"))
	ask(mcpTools(false, "other"))
	cached(mcpTools(false, "chat"))
	ask(mcpCall(false, "chat"))
	cached(mcpTools(false, "other"))
	ask(mcpTools(false, "chat"))
}

func invalidateDiscovery(t *testing.T, ctx context.Context, hub *runtimeHub) {
	t.Helper()
	if err := hub.nodePeer.Call(ctx, assistantwire.NodeMCPVisibilityInvalidate, struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}

// TestOpeningToolsOfferedAgainstOldRevision covers the first tool-list offer of a frozen opening and the revision
// fence: the real offer writes, and an offer sampled before a compaction refresh cannot replace the new record's list,
// while the same list offered against the current revision writes.
func TestOpeningToolsOfferedAgainstOldRevision(t *testing.T) {
	n, _ := testNode(t)
	fresh := func() *record.OpeningRecord {
		_, opening := record.CaptureOpening(false, record.OpeningInputs{})
		return opening
	}
	// Replace the row directly: state.put merges an existing opening (keeping a captured list), not the frozen
	// "still lacks tools" fixture this test needs.
	setOpening := func(id string, opening *record.OpeningRecord) {
		recordtest.Set(n.state, id, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), Opening: opening})
	}
	register := func(id string) {
		n.processes.Register(id, "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"}))
	}

	const firstID = "opening-first"
	setOpening(firstID, fresh())
	register(firstID)
	list, pinned := n.openingTools(firstID, nil, "tools-v1")
	if !pinned || list != "tools-v1" {
		t.Fatalf("openingTools = %q, pinned=%v, want tools-v1 pinned", list, pinned)
	}
	if st, _ := recordtest.Get(n.state, firstID); st.Opening.ToolList() != "tools-v1" || st.Opening.Revision() != 1 {
		t.Fatalf("opening record not recorded: %+v", st.Opening)
	}

	const staleID = "opening-stale"
	refreshed := record.MarkOpeningCompacted(fresh(), false)
	_, current, _ := record.ResolveOpening(refreshed, false, record.OpeningInputs{})
	if current.Revision() != 2 || current.ToolList() != "" {
		t.Fatalf("setup revision=%d list=%q", current.Revision(), current.ToolList())
	}
	setOpening(staleID, current)
	n.state.SaveOpeningTools(staleID, 1, "stale-list", "stale-digest")
	if st, _ := recordtest.Get(n.state, staleID); st.Opening.Revision() != 2 || st.Opening.ToolList() != "" {
		t.Fatalf("stale offer changed refreshed record: rev=%d list=%q", st.Opening.Revision(), st.Opening.ToolList())
	}
	n.state.SaveOpeningTools(staleID, 2, "current-list", "current-digest")
	if st, _ := recordtest.Get(n.state, staleID); st.Opening.ToolList() != "current-list" || st.Opening.ListDigest("") != "current-digest" {
		t.Fatalf("current revision not recorded: %+v", st.Opening)
	}
}
