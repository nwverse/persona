package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodeModeWriteHookReturnsRegisteredApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  proto.ToolResult
		want string
	}{
		{"completed", proto.TextResult(`{"ok":true}`, false), `"pending":false`},
		{"approval", proto.ToolResult{PendingApproval: &proto.MCPApprovalReceipt{ApprovalID: "ix_1", OpID: "op_1"}}, `"approval_id":"ix_1"`},
		{"unknown", proto.TextResult("interrupted", true), `"code":"write_result_unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := codeModeWriteHook{call: func(_ context.Context, tool string, raw json.RawMessage) (proto.ToolResult, error) {
				if tool != "todo_update" || string(raw) != `{"id":"todo_1"}` {
					t.Fatalf("unexpected call %s %s", tool, raw)
				}
				return tc.res, nil
			}}
			catalog := []codemode.ToolSpec{codemode.NewToolSpec("todo_update", "write", "update a to-do")}
			exec := codemode.NewExecutor(nil, catalog, codemode.WithWriteHook(hook))
			out, err := exec.Execute(t.Context(), codemode.NewRequest(`return requestWrite("todo_update", {id:"todo_1"});`))
			if err != nil || !strings.Contains(string(out.JSON()), tc.want) {
				t.Fatalf("execute = %s, err=%v, want %s", out.JSON(), err, tc.want)
			}
		})
	}
}
