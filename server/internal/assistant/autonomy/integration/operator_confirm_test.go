package integration_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

// nodeAnswer is what the manager returned for one interaction.create.
type nodeAnswer struct {
	out     any
	handled bool
	err     error
}

// nodeCardOutcome sends card as the node's interaction.create and returns the owner's card, or the answer given
// without one. An answer has to be a handled resolution without an error.
func nodeCardOutcome(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, card map[string]any) (*proto.Interaction, proto.Resolution) {
	t.Helper()
	params, err := json.Marshal(map[string]any{"interaction": card})
	if err != nil {
		t.Fatal(err)
	}
	answered := make(chan nodeAnswer, 1)
	go func() {
		out, handled, err := svc.NodeRequest(t.Context(), "server", "interaction.create", params)
		answered <- nodeAnswer{out, handled, err}
	}()
	select {
	case shown := <-hub.cards:
		return &shown, proto.Resolution{}
	case a := <-answered:
		r, ok := a.out.(proto.Resolution)
		if !a.handled || a.err != nil || !ok {
			t.Fatalf("handled=%v err=%v out=%#v, want a handled resolution", a.handled, a.err, a.out)
		}
		return nil, r
	case <-time.After(5 * time.Second):
		t.Fatal("neither a card nor an answer")
		return nil, proto.Resolution{}
	}
}

// commandCard is the card the node's command gate raises for a Bash command of the main conversation.
func commandCard(id string, more map[string]any) map[string]any {
	card := map[string]any{
		"id": id, "machine_id": "server", "session_id": "main-sess", "cwd": "/home/dev/.persona/assistant",
		"execution_cwd": "/home/dev/.persona/assistant", "kind": "permission", "tool_name": "Bash", "detachable": true,
		"summary": "[confirm-push] Pushes need a person.\ngit push origin main", "tool_input": map[string]any{"command": "git push origin main"},
		"expires_at": time.Now().Add(time.Minute),
	}
	for k, v := range more {
		card[k] = v
	}
	return card
}

func TestOperatorConfirmRuleKeepsTheOwnersCardUnderAutonomous(t *testing.T) {
	marked := map[string]any{"operator_confirm": true}

	t.Run("autonomous asks the owner for a confirm rule", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		card, answer := nodeCardOutcome(t, svc, hub, commandCard("ix_operator_confirm", marked))
		if card == nil {
			t.Fatalf("answered without the owner: %+v", answer)
		}
		if card.ID != "ix_operator_confirm" || card.Delegating {
			t.Fatalf("the card is a reviewer's, not the owner's: %+v", *card)
		}
	})
	t.Run("autonomous still allows a card no rule asked for", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		card, answer := nodeCardOutcome(t, svc, hub, commandCard("ix_plain", nil))
		if card != nil || answer.Allow == nil || !*answer.Allow || answer.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("card=%v answer=%+v, want an automatic allow", card, answer)
		}
	})
	t.Run("autonomous ignores the mark on another kind of card", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		plan := commandCard("ix_plan", marked)
		plan["kind"], plan["tool_name"], plan["plan"] = "plan", "ExitPlanMode", "Run the unit tests."
		card, answer := nodeCardOutcome(t, svc, hub, plan)
		if card != nil || answer.Approve == nil || !*answer.Approve {
			t.Fatalf("card=%v answer=%+v, want an automatic approval", card, answer)
		}
	})
	t.Run("an extension cannot set the mark", func(t *testing.T) {
		svc, _, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		got := svc.OwnCard(t.Context(), proto.Interaction{ID: "ix_ext", Kind: proto.IxPermission, ToolName: "sample_write", OperatorConfirm: true})
		if got.OperatorConfirm {
			t.Fatal("an extension's card kept the command gate's mark")
		}
	})
	t.Run("a remembered family grant never answers a confirm rule", func(t *testing.T) {
		families := []string{"lark-cli:base"}
		for _, tc := range []struct {
			name, tier string
			more       map[string]any
			remembered bool
		}{
			{"the grant answers a plain card", permissions.OrchestrationGuided, map[string]any{"family_keys": families}, true},
			{"the owner answers a marked card", permissions.OrchestrationAutonomous, map[string]any{"family_keys": families, "operator_confirm": true}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, hub, st := seedTrustedService(t, tc.tier)
				st.familiesAllowed.Store(true)
				card, answer := nodeCardOutcome(t, svc, hub, commandCard("ix_family", tc.more))
				if tc.remembered {
					if card != nil || !answer.Remembered || answer.Allow == nil || !*answer.Allow {
						t.Fatalf("card=%v answer=%+v, want the remembered allow", card, answer)
					}
					return
				}
				if card == nil {
					t.Fatalf("answered without the owner: %+v", answer)
				}
				if card.Delegating || len(card.FamilyKeys) != 0 || len(card.AlwaysKeys) != 0 {
					t.Fatalf("the owner's card still offers a grant, or is a reviewer's: %+v", *card)
				}
			})
		}
	})
	t.Run("guided routes the card as before", func(t *testing.T) {
		for id, more := range map[string]map[string]any{"ix_guided_plain": nil, "ix_guided_marked": marked} {
			svc, hub, _ := seedTrustedService(t, permissions.OrchestrationGuided)
			card, answer := nodeCardOutcome(t, svc, hub, commandCard(id, more))
			if card != nil {
				t.Fatalf("%s: went to the owner, not the reviewer route: %+v", id, *card)
			}
			// No reviewer runs in this fixture, so its route hands the command back undecided.
			if !answer.Dismiss || answer.Reason != "internal_reviewer_unavailable" || answer.Allow != nil {
				t.Fatalf("%s: answer=%+v, want the reviewer route's dismissal", id, answer)
			}
		}
	})
}
