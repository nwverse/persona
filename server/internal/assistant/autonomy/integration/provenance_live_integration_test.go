package integration_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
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
