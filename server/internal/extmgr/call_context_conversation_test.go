package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type callCtxProbeConnector struct {
	mu  sync.Mutex
	got []connector.CallContext
}

func (c *callCtxProbeConnector) ID() string   { return "probe" }
func (c *callCtxProbeConnector) Name() string { return "Probe" }

func (c *callCtxProbeConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools},
		AgentTools:   []string{"probe_ping"},
	}
}

func (c *callCtxProbeConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}

func (c *callCtxProbeConnector) Tools() []proto.Tool {
	return []proto.Tool{{Name: "probe_ping"}}
}

func (c *callCtxProbeConnector) Call(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
	cc, _ := connector.CallContextOf(ctx)
	c.mu.Lock()
	c.got = append(c.got, cc)
	c.mu.Unlock()
	return cc.ConversationID, nil
}

func (c *callCtxProbeConnector) snapshot() []connector.CallContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.CallContext(nil), c.got...)
}

func TestCallContextConversationIDPassthrough(t *testing.T) {
	h := newTestManager(t)
	probe := &callCtxProbeConnector{}
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(probe); err != nil {
		t.Fatal(err)
	}
	ownerCtx := connector.WithOwnerCaller(context.Background())
	callTool := func(ctx context.Context, session string, assistant bool) connector.CallContext {
		t.Helper()
		res, handled := h.CallTool(ctx, "box", session, "probe_ping", json.RawMessage(`{}`), assistant)
		if !handled || res.IsError {
			t.Fatalf("CallTool(%q, assistant=%v) failed: handled=%v res=%+v", session, assistant, handled, res)
		}
		got := probe.snapshot()
		return got[len(got)-1]
	}
	callDirect := func(ctx context.Context, session string) connector.CallContext {
		t.Helper()
		if res := h.callConnector(ctx, asker{machine: "box", session: session}, "probe_ping", json.RawMessage(`{}`)); res.IsError {
			t.Fatalf("callConnector(%q) failed: %+v", session, res)
		}
		got := probe.snapshot()
		return got[len(got)-1]
	}

	// 1. Direct owner assistant call without CallContext backfills ConversationID from asker.session.
	if got := callTool(ownerCtx, "conv-origin-1", true); got.ConversationID != "conv-origin-1" {
		t.Fatalf("owner assistant call context = %+v, want conversation_id=conv-origin-1", got)
	}
	// 2. Unverified / non-owner assistant call (e.g. guest or room) does not backfill ConversationID.
	if got := callTool(context.Background(), "guest-conv-1", true); got.ConversationID != "" {
		t.Fatalf("non-owner assistant call context = %+v, want empty conversation_id", got)
	}
	// 3. Non-assistant (agent) call strips any pre-existing ConversationID while preserving track and CallerScene.
	prefilled := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: "should-strip", CallerScene: "dev_agent_handoff"})
	if got := callTool(prefilled, "agent-sess-1", false); got.ConversationID != "" || got.Track != "main" || got.CallerScene != "dev_agent_handoff" {
		t.Fatalf("agent call context = %+v, want empty conversation_id with track and caller_scene preserved", got)
	}
	// 4. Empty session strips ConversationID even with OwnerCaller set.
	if got := callTool(prefilled, "", true); got.ConversationID != "" {
		t.Fatalf("empty session call context = %+v, want empty conversation_id", got)
	}
	// 5. Direct callConnector with owner caller and no CallContext populates ConversationID from asker.session.
	if got := callDirect(ownerCtx, "conv-direct-2"); got.ConversationID != "conv-direct-2" {
		t.Fatalf("direct owner call context = %+v, want conversation_id=conv-direct-2", got)
	}
	// 6. Regular owner conversation (main and direction tracks) preserves ConversationID, track, and CallerScene.
	mainCtx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: "conv-canonical-3", CallerScene: "owner_leader"})
	if got := callDirect(mainCtx, "conv-alias-3"); got.ConversationID != "conv-canonical-3" || got.Track != "main" || got.CallerScene != "owner_leader" {
		t.Fatalf("canonical owner call context = %+v, want conversation_id=conv-canonical-3 track=main", got)
	}
	dirCtx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "work", TrackKind: "project", ConversationID: "conv-dir-4"})
	if got := callTool(dirCtx, "conv-dir-4", true); got.ConversationID != "conv-dir-4" || got.Track != "work" || got.TrackKind != "project" {
		t.Fatalf("direction owner call context = %+v, want conversation_id=conv-dir-4 track=work kind=project", got)
	}
	// 7. Explicitly attached CallContext with empty ConversationID (e.g. background supervisor) must not be backfilled.
	if got := callTool(connector.WithCallContext(ownerCtx, connector.CallContext{}), "bg-sup-sess", true); got.ConversationID != "" {
		t.Fatalf("background supervisor zero CallContext = %+v, want empty conversation_id", got)
	}
	if got := callDirect(connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main"}), "bg-sup-fork-1"); got.ConversationID != "" || got.Track != "main" {
		t.Fatalf("background supervisor fork CallContext = %+v, want empty conversation_id with track=main", got)
	}
}

func TestAttachMCPToolCallAndDoContext(t *testing.T) {
	cc := connector.CallContext{
		Categories: []string{"finance"}, ConversationID: "conv-1", OriginDeviceID: "dev_1",
		CallerScene: wire.MemoryCallerSceneDevAgentHandoff,
	}
	var agentParams wire.MCPToolCallParams
	attachMCPToolCallContext(connector.WithCallContext(t.Context(), cc), &agentParams, false)
	if agentParams.CallerScene != wire.MemoryCallerSceneDevAgentHandoff || agentParams.Categories != nil || agentParams.ConversationID != "" || agentParams.OriginDeviceID != "" {
		t.Fatalf("coding agent mcp_tools.call leaked conversation context: %+v", agentParams)
	}
	cc.CallerScene = wire.MemoryCallerSceneOwnerLeader
	var asstParams wire.MCPToolCallParams
	attachMCPToolCallContext(connector.WithCallContext(t.Context(), cc), &asstParams, true)
	if asstParams.CallerScene != wire.MemoryCallerSceneOwnerLeader || !slices.Equal(asstParams.Categories, []string{"finance"}) || asstParams.ConversationID != "conv-1" || asstParams.OriginDeviceID != "dev_1" {
		t.Fatalf("assistant mcp_tools.call context = %+v", asstParams)
	}
	var doParams wire.MCPToolDoParams
	attachMCPWriteDoContext(cc, true, &doParams)
	if doParams.CallerScene != wire.MemoryCallerSceneOwnerLeader || !slices.Equal(doParams.Categories, []string{"finance"}) || doParams.ConversationID != "conv-1" || doParams.OriginDeviceID != "dev_1" {
		t.Fatalf("mcp_tools.do context = %+v", doParams)
	}
	cc.CallerScene = "forged_scene"
	attachMCPWriteDoContext(cc, true, &doParams)
	if doParams.CallerScene != "" {
		t.Fatalf("invalid caller_scene was not cleared on mcp_tools.do: %+v", doParams)
	}
}

func TestCallContextConversationIDConcurrentIsolation(t *testing.T) {
	h := newTestManager(t)
	probe := &callCtxProbeConnector{}
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(probe); err != nil {
		t.Fatal(err)
	}
	ownerCtx := connector.WithOwnerCaller(context.Background())

	const workers = 18
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 3 {
			case 0:
				// Direct call without CallContext -> backfills asker.session.
				conv := fmt.Sprintf("conv-direct-race-%d", idx)
				res, handled := h.CallTool(ownerCtx, "box", conv, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d direct failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != conv {
					errs <- fmt.Errorf("worker %d direct got conversation_id %+v, want %q", idx, res.Content, conv)
				}
			case 1:
				// Regular owner conversation with explicit ConversationID -> preserved.
				conv := fmt.Sprintf("conv-owner-race-%d", idx)
				ctx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: conv})
				res, handled := h.CallTool(ctx, "box", conv, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d owner failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != conv {
					errs <- fmt.Errorf("worker %d owner got conversation_id %+v, want %q", idx, res.Content, conv)
				}
			case 2:
				// Background supervisor with explicit empty CallContext -> stays empty.
				bgSess := fmt.Sprintf("bg-sup-race-%d", idx)
				ctx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main"})
				res, handled := h.CallTool(ctx, "box", bgSess, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d background failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != "" {
					errs <- fmt.Errorf("worker %d background got conversation_id %+v, want empty", idx, res.Content)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
