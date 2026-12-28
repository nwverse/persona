package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestTurnEntityQueryStripsBotAndSupervisionHeaders(t *testing.T) {
	bot := prompts.RenderBotMessage(prompts.BotMessage{
		Persona:  true,
		Topic:    true,
		Language: "English",
		Text:     "Please inspect alpha-gateway deployment status",
		Todo:     &prompts.BotTodo{ID: "todo_demo", Title: "Check notify_user and ask_user alerts"},
	})
	if !strings.Contains(bot, "notify_user") {
		t.Fatal("test fixture should put supervision tool names in the bot header")
	}
	if got := TurnEntityQuery(bot); got != "Please inspect alpha-gateway deployment status" {
		t.Fatalf("TurnEntityQuery(bot) = %q", got)
	}

	supervision := []string{
		prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, Leader: true}),
		prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, Autonomous: true}),
		"<!-- persona-supervision-policy: test -->\nCall supervision_finish and avoid notify_user.",
		"This is Persona's progress run, not the owner's message. Use ask_user only when blocked.",
		"<persona-supervision state=\"review\">notify_user</persona-supervision>",
	}
	for _, query := range supervision {
		if got := TurnEntityQuery(query); got != "" {
			t.Fatalf("supervision header survived: %q", got)
		}
	}

	wrapped := "<persona-context kind=\"context\" title=\"Task supervision\">Use supervision_finish and avoid notify_user or ask_user.</persona-context>\nInspect alpha-gateway logs"
	if got := TurnEntityQuery(wrapped); got != "Inspect alpha-gateway logs" {
		t.Fatalf("TurnEntityQuery(wrapped owner question) = %q", got)
	}
	unclosed := "<persona-context kind=\"context\" title=\"Lark bot\">\nDo not call notify_user. " + strings.Repeat("x", 128)
	if got := TurnEntityQuery(unclosed); got != "" {
		t.Fatalf("unclosed leading context must not reach entity matching, got %q", got)
	}
	if got := TurnEntityQuery("Inspect alpha-gateway logs"); got != "Inspect alpha-gateway logs" {
		t.Fatalf("ordinary owner query changed: %q", got)
	}
}
