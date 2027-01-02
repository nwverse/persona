package assistant

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantExecutionReportsRegisteredNativeProcess(t *testing.T) {
	t.Setenv("PERSONA_EXECUTION_CONTAINER", "")
	var owner Owner
	p := newProcess(agentexec.ProcessStart{ID: "main", Agent: "claude"})
	p.WatchedOn(nil, nil, false)
	owner.Register("main", "", p)
	if got, _ := owner.NativeExecution("main"); got.State != proto.ExecutionStarting {
		t.Fatalf("native process not ready: %+v", got)
	}
	owner.Session("main").Started()
	host, err := os.Hostname()
	if got, _ := owner.NativeExecution("main"); err != nil || host == "" || got.State != proto.ExecutionRunning || got.Source != "native" ||
		got.Harness != "claude" || got.Location == nil || got.Location.Host != host || got.Location.Container != "" {
		t.Fatalf("native execution: %+v", got)
	}
	t.Setenv("PERSONA_EXECUTION_CONTAINER", "example-container")
	if got, _ := owner.NativeExecution("main"); got.Location == nil || got.Location.Container != "example-container" {
		t.Fatalf("explicit container: %+v", got)
	}
}
