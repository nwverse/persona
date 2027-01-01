package codexdaemon

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"slices"
	"testing"
)

func TestStartParamsAndWriteAccess(t *testing.T) {
	roArgv := append([]string{"codex"}, codex.SpecFor(codex.CapabilityReadOnly).CLIReadOnlyArgs()...)
	params, _ := StartParams(roArgv, "/workspace", modelswitch.Execution{})
	if params == nil || !codexStartHasReadOnlyNetworkConfig(params) || params["sandbox"] != nil || params["approvalPolicy"] != "never" {
		t.Fatalf("codexStartParams(roArgv) = %v", params)
	}
	if !ShouldPrepareThread(roArgv, "/workspace", modelswitch.Execution{}, false) {
		t.Fatal("shouldPrepareCodexThread returned false for readonly network args")
	}
	if !codexStartPreservesWriteAccess(params, json.RawMessage(`{"type":"readOnly","networkAccess":true}`)) {
		t.Fatal("readOnly+networkAccess=true was rejected")
	}
	if !codexStartPreservesWriteAccess(params, json.RawMessage(`{"type":"readOnly","networkAccess":false}`)) {
		t.Fatal("older app-server readOnly reply was rejected (turn/start still enforces networkAccess=true)")
	}
	for _, bad := range []string{`{"type":"workspaceWrite"}`, `{"type":"dangerFullAccess"}`} {
		if codexStartPreservesWriteAccess(params, json.RawMessage(bad)) {
			t.Fatalf("writable reply %s passed readonly verification", bad)
		}
	}
	for _, badArgv := range [][]string{
		{"codex", "-c", codex.ReadOnlySandboxConfig},
		{"codex", "-c", `sandbox_mode="danger-full-access"`},
		append(slices.Clone(roArgv), "--sandbox", "read-only"),
	} {
		if got, _ := StartParams(badArgv, "/workspace", modelswitch.Execution{}); got != nil {
			t.Fatalf("codexStartParams unexpectedly accepted %q: %v", badArgv, got)
		}
	}
}
