package cmdrules

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Only a verdict that asks for confirmation marks a card, whichever action its rule names.
func TestMarkCardFollowsTheVerdict(t *testing.T) {
	t.Parallel()

	rules := []proto.CommandGateRule{
		{Name: "deny-force", Prefix: []string{"git", "push", "--force"}, Action: proto.CommandGateActionDeny},
		{Name: "confirm-push", Prefix: []string{"git", "push"}, Action: proto.CommandGateActionConfirm},
		{Name: "deny-terraform", Executable: "terraform", Action: proto.CommandGateActionDeny},
		{Name: "allow-status", Prefix: []string{"git", "status"}, Action: proto.CommandGateActionAllow},
	}
	for _, tc := range []struct {
		command string
		action  proto.CommandGateAction
	}{
		{"git push origin main", proto.CommandGateActionConfirm},
		{`"$TOOL" apply`, proto.CommandGateActionConfirm}, // a deny rule that may match asks instead
		{"git push --force origin main", proto.CommandGateActionDeny},
		{"git status", proto.CommandGateActionAllow},
		{"ls -la", noVerdict},
	} {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			verdict, _ := Match(rules, NewRequest(tc.command, tc.command, "/workspace/repo", "/workspace", "/nonexistent-bin", proto.ModeBypass, true, nil))
			if verdict.Action() != tc.action {
				t.Fatalf("action = %q, want %q", verdict.Action(), tc.action)
			}
			card := verdict.MarkCard(proto.Interaction{ToolName: "Bash", AlwaysKeys: []string{"tool:Bash"}, FamilyKeys: []string{"lark-cli:base"}})
			marked := tc.action == proto.CommandGateActionConfirm
			if card.OperatorConfirm != marked || (card.Kind == proto.IxPermission) != marked || card.ToolName != "Bash" {
				t.Fatalf("marked = %v, want %v: %+v", card.OperatorConfirm, marked, card)
			}
			if keys := len(card.AlwaysKeys) + len(card.FamilyKeys); (keys == 0) != marked {
				t.Fatalf("%d grant keys left on the card, marked = %v", keys, marked)
			}
		})
	}
}
