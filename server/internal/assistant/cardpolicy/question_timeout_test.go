package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGoesOnUnanswered(t *testing.T) {
	no := false
	question := func(change func(ix *proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, Agent: "codex", ToolName: "request_user_input", Questions: []proto.Question{{Question: "Which branch?"}}}
		change(&ix)
		return ix
	}
	for name, tc := range map[string]struct {
		change func(ix *proto.Interaction)
		want   bool
	}{
		"a Codex of its own":         {func(*proto.Interaction) {}, true},
		"Claude Code":                {func(ix *proto.Interaction) { ix.Agent, ix.ToolName = "claude", "AskUserQuestion" }, true},
		"a shared Codex":             {func(ix *proto.Interaction) { ix.ID = "codex-1" }, false},
		"another runtime's question": {func(ix *proto.Interaction) { ix.ToolName = "ask_user" }, false},
		"an approval":                {func(ix *proto.Interaction) { ix.Kind = proto.IxPermission }, false},
		"nothing asked":              {func(ix *proto.Interaction) { ix.Questions = nil }, false},
		"private":                    {func(ix *proto.Interaction) { ix.Private = true }, false},
		"cannot be undone":           {func(ix *proto.Interaction) { ix.Reversible = &no }, false},
	} {
		if got := GoesOnUnanswered(question(tc.change)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
