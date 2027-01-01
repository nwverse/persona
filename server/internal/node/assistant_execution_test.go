//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantExecutionUsesOwningRuntimeOnly(t *testing.T) {
	t.Setenv("PERSONA_EXECUTION_CONTAINER", "node-container")
	for name, want := range map[string]string{"legacy": proto.ExecutionOffline, "reported": proto.ExecutionRunning} {
		t.Run(name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)
			hello := assistantRuntimeHello()
			capable := name == "reported"
			hello["caps"].(map[string]any)["execution"] = capable
			host := dialRuntime(t, n, hello)
			id := startedAssistant(t, n, host)
			row, conn, _ := n.runtimes.RowOf(id)
			row.Status = proto.StatusOffline
			n.runtimes.SetSessions(conn, []proto.Session{row})
			host.answer = func(method string, params json.RawMessage) (any, error) {
				var p map[string]string
				_ = json.Unmarshal(params, &p)
				if method != "session.execution" || p["session_id"] != id {
					t.Errorf("wrong runtime lookup: %s %s", method, params)
				}
				return proto.AssistantExecution{State: proto.ExecutionRunning, Location: &proto.ExecutionLocation{Container: "runtime-container"}}, nil
			}
			raw, err := nodeCall(t, n, "assistant.execution", map[string]string{"session_id": id})
			var got proto.AssistantExecution
			if err != nil || json.Unmarshal(raw, &got) != nil {
				t.Fatalf("node reply: %s %v", raw, err)
			}
			if got.State != want || !got.RuntimeConnected || got.Source != "runtime" || got.Harness != "dsh" {
				t.Fatalf("connected runtime execution: %+v", got)
			}
			if (got.Location != nil) != capable || (capable && *got.Location != (proto.ExecutionLocation{Container: "runtime-container"})) {
				t.Fatalf("runtime location: %+v", got)
			}
			if (len(host.got("session.execution")) != 0) != capable {
				t.Fatal("unexpected session.execution probe")
			}
			_ = host.conn.Close()
			waitFor(t, "disconnected runtime", func() bool {
				execution := n.assistantExecution(t.Context(), id)
				return execution.State == proto.ExecutionOffline && !execution.RuntimeConnected && execution.Source == "runtime"
			})
		})
	}
}
