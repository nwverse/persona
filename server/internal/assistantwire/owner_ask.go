package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// PendingOwnerAsk is one thing a to-do waits for its owner to settle, as its ledger stores it. Card and Round are what
// identify it: the ask_user card it went out on and the instant its round was asked. An ask with neither is a judge's
// wait or one an earlier version stored. Class is empty when the ask did not say what it is about.
type PendingOwnerAsk struct {
	Class     proto.DecisionClass `json:"decision_class,omitempty"`
	At        time.Time           `json:"at"`
	Round     time.Time           `json:"round,omitzero"`
	Card      string              `json:"interaction_id,omitempty"`
	Questions []string            `json:"questions,omitempty"`
}
