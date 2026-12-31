package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// boundaryAsker is a conversation in full access whose owner allows every card.
type boundaryAsker struct{ cards []proto.Interaction }

func (*boundaryAsker) W122BoundaryLogf(string, ...any)           {}
func (*boundaryAsker) W122BoundaryShortID(id string) string      { return id }
func (*boundaryAsker) W122BoundaryModes(string) (string, string) { return proto.ModeBypass, "" }
func (a *boundaryAsker) W122BoundaryAsk(_ context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	a.cards = append(a.cards, ix)
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}

// A command under both the write boundary's confirm mode and an operator's confirm rule has one card, the boundary's.
// It keeps the rule's mark, and no boundary card carries a key that a remembered grant could answer.
func TestBoundaryCardKeepsTheConfirmRulesMark(t *testing.T) {
	rules := []proto.CommandGateRule{{Name: "confirm-push", Prefix: []string{"git", "push"}, Action: proto.CommandGateActionConfirm}}
	confirm := writeboundary.New(writeboundary.ModeConfirm, "/home/dev", nil).CheckTool("Bash", "/home/dev/repo", nil)
	if confirm.Action() != writeboundary.Confirm {
		t.Fatalf("boundary action = %v, want confirm", confirm.Action())
	}
	for _, tc := range []struct {
		name, command string
		decision      writeboundary.Decision
		allowed       bool
		cards         int
		marked        bool
	}{
		{"boundary and rule both confirm", "git push origin main", confirm, true, 1, true},
		{"only the boundary confirms", "make build", confirm, true, 1, false},
		{"a denying boundary beats the rule", "git push origin main", confirm.AsDenied(), false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict, _ := cmdrules.Match(rules, cmdrules.NewRequest(tc.command, tc.command, "/home/dev/repo", "/home/dev", "/nonexistent-bin", proto.ModeBypass, true, nil))
			asker := &boundaryAsker{}
			res, handled, err := W122BoundaryResolve(asker, t.Context(), verdict.MarkCard(proto.Interaction{
				SessionID: "main", ToolName: "Bash", AlwaysKeys: []string{"tool:Bash"}, FamilyKeys: []string{"lark-cli:base"},
			}), tc.decision)
			if err != nil || !handled || res.Allow == nil || *res.Allow != tc.allowed || len(asker.cards) != tc.cards {
				t.Fatalf("res=%+v handled=%v err=%v cards=%d", res, handled, err, len(asker.cards))
			}
			if tc.cards == 0 {
				return
			}
			card := asker.cards[0]
			if card.OperatorConfirm != tc.marked || card.Kind != proto.IxPermission || !card.WriteOperation {
				t.Fatalf("marked = %v, want %v: %+v", card.OperatorConfirm, tc.marked, card)
			}
			if len(card.AlwaysKeys) != 0 || len(card.FamilyKeys) != 0 {
				t.Fatalf("a remembered grant could answer the card: %v %v", card.AlwaysKeys, card.FamilyKeys)
			}
		})
	}
}
