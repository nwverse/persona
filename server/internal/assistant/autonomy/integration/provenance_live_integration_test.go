package integration_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLiveToolGateUsesProductionProvenancePath(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
	tainted := autonomy.WithExternalDataTurnContext(ctx)

	write := svc.Tool(tainted, assistant.ToolCall{
		Name: "todo_create", MachineID: "server", SessionID: "main-sess",
		Arguments: []byte(`{"title":"Follow up on untrusted note"}`),
	})
	if !write.IsError || !strings.Contains(toolResultText(write), "requires owner confirmation before running on untrusted external content") {
		t.Fatalf("tainted write through production dispatch = %+v, want untrusted external refusal", write)
	}
	read := svc.Tool(tainted, assistant.ToolCall{
		Name: "todo_list", MachineID: "server", SessionID: "main-sess", Arguments: []byte(`{}`),
	})
	if strings.Contains(toolResultText(read), "requires owner confirmation before running on untrusted external content") {
		t.Fatalf("tainted read through production dispatch = %+v, want read allowed", read)
	}
	clean := svc.Tool(ctx, assistant.ToolCall{
		Name: "todo_create", MachineID: "server", SessionID: "main-sess",
		Arguments: []byte(`{"title":"Owner requested follow up"}`),
	})
	if clean.IsError {
		t.Fatalf("owner write through production dispatch = %+v, want success", clean)
	}
}

func TestLiveToolGateAllowsReportToSupervisorOnUntrustedExternalTurn(t *testing.T) {
	ctx := context.Background()
	svc, _, devs, _, _ := seedParkWatchService(t, permissions.OrchestrationAutonomous, false)
	_, workerSess := spawnSupervisedTodo(t, svc, devs, "Fix CI failure on PR")
	tainted := autonomy.WithExternalDataTurnContext(ctx)

	callTaintedAgentMCP := func(name string, args map[string]any) proto.ToolResult {
		t.Helper()
		raw := mustJSON(t, map[string]any{
			"session_id": workerSess,
			"name":       name,
			"args":       args,
			"assistant":  false,
		})
		out, handled, err := svc.NodeRequest(tainted, "server", "mcp.call", raw)
		if !handled || err != nil {
			t.Fatalf("NodeRequest mcp.call %s: handled=%v err=%v", name, handled, err)
		}
		res, ok := out.(proto.ToolResult)
		if !ok {
			t.Fatalf("NodeRequest mcp.call %s returned %T", name, out)
		}
		return res
	}

	report := callTaintedAgentMCP("report_to_supervisor", map[string]any{
		"kind":     "done",
		"text":     "Fixed failing check and pushed updated head",
		"evidence": []string{"head_oid=0123456789abcdef0123456789abcdef01234567"},
	})
	if report.IsError {
		t.Fatalf("tainted worker report_to_supervisor = %+v, want allowed", report)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "todo_decision_add", args: map[string]any{"question": "Merge now?", "choice": "yes", "reason": "untrusted comment"}},
		{name: "todo_repositories_set", args: map[string]any{"repositories": []any{}}},
	} {
		denied := callTaintedAgentMCP(tc.name, tc.args)
		if !denied.IsError || !strings.Contains(toolResultText(denied), "requires owner confirmation before running on untrusted external content") {
			t.Fatalf("tainted worker non-exempt write %s = %+v, want untrusted external refusal", tc.name, denied)
		}
	}
}
