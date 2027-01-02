package sessionops_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantExecutionUsesOwningRuntimeOnly(t *testing.T) {
	t.Setenv("PERSONA_EXECUTION_CONTAINER", "node-container")
	for name, want := range map[string]string{"legacy": proto.ExecutionOffline, "reported": proto.ExecutionRunning} {
		t.Run(name, func(t *testing.T) {
			capable := name == "reported"
			n, rp := assistantRuntime(t, "dsh", "dsh", map[string]bool{"execution": capable}, nil)
			cwd := runtimeHomeDir()
			const id = "session-execution"
			b2StartRuntimeAssistant(t, n, rp, id, cwd)
			rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
				{"session_id": id, "cwd": cwd, "status": proto.StatusOffline},
			}})
			n.untilRow("offline runtime row", id, func(s proto.Session) bool {
				return s.SessionID == id && s.Status == proto.StatusOffline
			})
			rp.setAnswer(func(method string, params json.RawMessage) (any, error) {
				var p map[string]string
				_ = json.Unmarshal(params, &p)
				if method != "session.execution" || p["session_id"] != id {
					t.Errorf("wrong runtime lookup: %s %s", method, params)
				}
				return proto.AssistantExecution{
					State:    proto.ExecutionRunning,
					Location: &proto.ExecutionLocation{Container: "runtime-container"},
				}, nil
			})
			rep := n.call("assistant.execution", map[string]string{"session_id": id})
			var got proto.AssistantExecution
			if rep.result == "" || json.Unmarshal([]byte(rep.result), &got) != nil {
				t.Fatalf("node reply: %+v", rep)
			}
			if got.State != want || !got.RuntimeConnected || got.Source != "runtime" || got.Harness != "dsh" {
				t.Fatalf("connected runtime execution: %+v", got)
			}
			if (got.Location != nil) != capable || (capable && *got.Location != (proto.ExecutionLocation{Container: "runtime-container"})) {
				t.Fatalf("runtime location: %+v", got)
			}
			if (len(rp.conn.asked("session.execution")) != 0) != capable {
				t.Fatal("unexpected session.execution probe")
			}
			_ = rp.conn.conn.Close()
			n.until("disconnected runtime", func() bool {
				rep := n.call("assistant.execution", map[string]string{"session_id": id})
				if rep.result == "" {
					return false
				}
				var execution proto.AssistantExecution
				if json.Unmarshal([]byte(rep.result), &execution) != nil {
					return false
				}
				return execution.State == proto.ExecutionOffline && !execution.RuntimeConnected && execution.Source == "runtime"
			})
		})
	}
}
