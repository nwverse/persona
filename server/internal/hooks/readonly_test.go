package hooks

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/hooks/readonlyguard"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

func TestReadonlyFailedToolBreaksRefusalRun(t *testing.T) {
	var turns Turns
	const session = "abcdef12"
	now := time.Now()
	key := readonlyguard.RefusalKey("Edit", readonlycmd.Verdict{Code: "write_denied"}, nil)
	var messages readonlyguard.ToolMessages
	for _, agent := range []string{"child", "sibling"} {
		for _, use := range []string{"one", "two", "three"} {
			if stop, _ := turns.readonlyDenied(session, agent, use, messages, key, now); stop {
				t.Fatalf("%s stopped before the retry limit", agent)
			}
		}
	}

	turns.Record(nodeclient.Request{}, hookwire.Input{
		SessionID: session, AgentID: "child", ToolName: "Read",
		HookEventName: "PostToolUseFailure", ToolUseID: "failed-read",
	}, now)
	if stop, alert := turns.readonlyDenied(session, "child", "four", messages, key, now); stop || alert {
		t.Fatal("a failed read must break the child's refusal run")
	}
	if stop, alert := turns.readonlyDenied(session, "sibling", "four", messages, key, now); !stop || !alert {
		t.Fatal("the sibling's consecutive refusals must still stop and alert")
	}
	for _, use := range []string{"five", "six"} {
		if stop, _ := turns.readonlyDenied(session, "child", use, messages, key, now); stop {
			t.Fatal("the child stopped before reaching a new run of four refusals")
		}
	}
	if stop, alert := turns.readonlyDenied(session, "child", "seven", messages, key, now); !stop || alert {
		t.Fatal("a new run must stop and deduplicate the alert")
	}
}

func TestReadonlyDecisionKeepsHookResponseAndReport(t *testing.T) {
	var turns Turns
	reports := make(chan json.RawMessage, 1)
	report := func(_ context.Context, _ string, raw json.RawMessage) { reports <- raw }
	in := hookwire.Input{SessionID: "abcdef12", AgentID: "child", ToolName: "Edit", HookEventName: "PreToolUse",
		ToolInput: hookwire.Payload(`{"file_path":"private-input"}`)}
	verdict := readonlyguard.Evaluate(in.ToolName, json.RawMessage(in.ToolInput), t.TempDir(), nil)
	if _, blocked := turns.ReadonlyDecision(t.Context(), in, verdict, report); !blocked {
		t.Fatal("Edit was allowed")
	}
	progress := in
	progress.HookEventName, progress.ToolName = "PostToolUse", "Read"
	turns.Record(nodeclient.Request{}, progress, time.Now())
	for i, use := range []hookwire.ToolUseID{"one", "two", "three", "four"} {
		in.ToolUseID = use
		reply, blocked := turns.ReadonlyDecision(t.Context(), in, verdict, report)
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
