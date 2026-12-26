package cardpolicy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuietPlanIsOnlyASharedCodexPlan(t *testing.T) {
	plan := proto.Interaction{ID: "ix_0a1b2c3d4e5f6071", Agent: "codex", Kind: proto.IxPlan, ToolName: "ExitPlanMode",
		SessionTitle: "Worker", TaskTitle: "Clean up the notes", Plan: "1. Read secret-note.md", ToolInput: json.RawMessage(`{"plan":"1. Read secret-note.md"}`)}
	got, ok := QuietPlan(plan)
	if raw, _ := json.Marshal(got); !ok || !got.TerminalOnly || got.SessionTitle != plan.TaskTitle || strings.Contains(string(raw), "secret-note") {
		t.Fatalf("pushed %v: %s", ok, raw)
	}
	plan.TaskTitle = ""
	if got, _ = QuietPlan(plan); got.SessionTitle != "Worker" {
		t.Fatalf("a plan without a task is named %q", got.SessionTitle)
	}
	question, claudes, hook, command := plan, plan, plan, plan
	question.ID, question.Kind = "codex-1", proto.IxQuestion
	command.ID, command.Kind = "codex-1", proto.IxPermission
	claudes.Agent, hook.ID = "claude", "hook-1"
	for name, ix := range map[string]proto.Interaction{"a question": question, "a command": command, "another Agent's plan": claudes, "a Codex of its own": hook} {
		if _, ok := QuietPlan(ix); ok {
			t.Errorf("%s breaks the quiet of its task", name)
		}
	}
}
