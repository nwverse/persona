package devices

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRestartDeliveryEvidence(t *testing.T) {
	for data, retry := range map[string]bool{"": true, `{"delivered":"none"}`: true, `{"delivered":"yes"}`: false, `{"delivered":"unknown"}`: false, `{"queued":true}`: false} {
		err := &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(data)}
		if restartingError(err) != retry || heldMayHold(err) != retry {
			t.Errorf("restart %s: expected retry and hold = %v", data, retry)
		}
		if outcome, _ := heldOutcomeOf(err); !retry && outcome != heldUnclear {
			t.Errorf("restart %s lost its uncertain outcome", data)
		}
	}
}
