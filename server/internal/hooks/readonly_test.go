package hooks

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestReadonlyDecisionKeepsHookResponseAndReport(t *testing.T) {
	var turns Turns
	reports := make(chan json.RawMessage, 1)
	report := func(_ context.Context, _ string, raw json.RawMessage) { reports <- raw }
	in := hookwire.Input{SessionID: "abcdef12", AgentID: "child", ToolName: "Edit", HookEventName: "PreToolUse",
		ToolInput: hookwire.Payload(`{"file_path":"private-input"}`)}
	if _, blocked := turns.ReadonlyDecision(t.Context(), in, t.TempDir(), nil, report); !blocked {
		t.Fatal("Edit was allowed")
	}
	progress := in
	progress.HookEventName, progress.ToolName = "PostToolUse", "Read"
	turns.Record(nodeclient.Request{}, progress, time.Now())
	for i, use := range []hookwire.ToolUseID{"one", "two", "three", "four"} {
		in.ToolUseID = use
		reply, blocked := turns.ReadonlyDecision(t.Context(), in, t.TempDir(), nil, report)
		if !blocked || reply.Decision.Decision != "deny" {
			t.Fatalf("attempt %d did not return a permission denial", i+1)
		}
		wantStop := i == 3
		if gotStop := reply.Continue != nil && !*reply.Continue && reply.StopReason != ""; gotStop != wantStop {
			t.Fatalf("attempt %d: stop=%t, want %t", i+1, gotStop, wantStop)
		}
	}
	select {
	case raw := <-reports:
		var fields map[string]string
		if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 2 ||
			fields["readonly_tool"] != string(assistantwire.ReadonlyStopToolEdit) ||
			fields["readonly_reason"] != string(assistantwire.ReadonlyStopReasonWriteDenied) {
			t.Fatalf("unexpected stop report: %s (%v)", raw, err)
		}
	case <-time.After(time.Second):
		t.Fatal("stop did not report")
	}
}
