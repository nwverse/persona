// Mounted by go test -overlay inside the real projection package. Do not
// reproduce classification, ordering or direction selection in this adapter.
package projection

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeCardActions(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PERSONA_CARD_REQUESTS"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []struct {
		Shape            string            `json:"shape"`
		Facts            Facts             `json:"facts"`
		Expired          bool              `json:"expired"`
		DirectionLeaders []string          `json:"direction_leaders"`
		Interaction      proto.Interaction `json:"interaction"`
	}
	if err := json.Unmarshal(data, &inputs); err != nil {
		t.Fatal(err)
	}
	cards := make([]proto.PendingCard, len(inputs)) // nil is {} in the shared fixtures
	for i, input := range inputs {
		var card *proto.PendingCard
		switch input.Shape {
		case "decision":
			if input.DirectionLeaders == nil {
				card = DecisionCard(input.Facts, input.Expired)
			} else {
				card = DecisionCardWithDirection(input.Facts, input.Expired, func(id string) bool {
					return slices.Contains(input.DirectionLeaders, id)
				})
			}
		case "interaction":
			data, err := json.Marshal(input.Interaction)
			if err != nil {
				t.Fatal(err)
			}
			var written struct {
				Card *proto.PendingCard `json:"card"`
			}
			if err := json.Unmarshal(data, &written); err != nil {
				t.Fatal(err)
			}
			card = written.Card
		case "reply_draft":
			card = proto.ReplyDraftCard()
		case "write_back":
			card = proto.WriteBackCard()
		default:
			t.Fatalf("unexpected shape at %d", i)
		}
		if card != nil {
			cards[i] = *card
		}
	}
	out, err := json.Marshal(cards)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PERSONA_CARD_RESULTS"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
