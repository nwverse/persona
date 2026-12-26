package transcript

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexGoalTurnAttributionSurvivesCompletion(t *testing.T) {
	var m Meta
	ParseLine(1, []byte(`{"timestamp":"2026-12-09T01:33:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1","turn_attribution":{"turn_trigger":"goal"}}}`), &m)
	if !m.GoalTurn || !m.TurnOpen {
		t.Fatalf("goal start not recorded: goal=%v open=%v", m.GoalTurn, m.TurnOpen)
	}
	ParseLine(2, []byte(`{"timestamp":"2026-12-09T01:33:15Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"still waiting"}}`), &m)
	if !m.GoalTurn || !m.TurnClosed {
		t.Fatalf("goal completion lost attribution: goal=%v closed=%v", m.GoalTurn, m.TurnClosed)
	}
	ParseLine(3, []byte(`{"timestamp":"2026-12-09T01:34:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2","turn_attribution":{"turn_trigger":"user"}}}`), &m)
	if m.GoalTurn {
		t.Fatal("an ordinary user turn inherited the previous goal attribution")
	}
}

// Why an action was refused, said within the turn, is not what the turn is about, also when nobody wrote its input.
func TestCodexRefusalIsNoTurnsInput(t *testing.T) {
	refusal := strings.ReplaceAll(prompts.RenderRefusedByPersona("This Agent may only read."), "\n", `\n`) // in a JSON line
	got, meta := codexParseAll(t, []string{
		codexTestSession,
		codexTestEvent(`{"type":"task_started","turn_id":"t1","turn_attribution":{"turn_trigger":"goal"}}`),
		codexTestItem(codexCommandItem(t, "c1", "declined", "", 1, 1)),
		codexTestItem(codexTestUser("u1", refusal)),
		codexTestItem(codexTestUser("u2", "Go on without it.")),
		codexTestEvent(`{"type":"task_complete","turn_id":"t1","duration_ms":2500}`),
		codexTestEvent(`{"type":"task_started","turn_id":"t2"}`),
		codexTestItem(codexTestUser("u3", "And now?")),
		codexTestItem(codexTestUser("u4", refusal)),
		codexTestEvent(`{"type":"task_complete","turn_id":"t2","duration_ms":500}`),
	})
	queued := map[string]bool{}
	for _, it := range got {
		if it.Role == "user" && it.Kind == proto.KindText {
			queued[it.ID] = it.Queued
		}
	}
	if len(queued) != 4 || !queued["u1#0"] || queued["u2#0"] || queued["u3#0"] || !queued["u4#0"] {
		t.Fatalf("taken into a turn that runs: %v", queued)
	}
	if meta.FirstUser != "Go on without it." {
		t.Fatalf("the conversation is about %q", meta.FirstUser)
	}
}
