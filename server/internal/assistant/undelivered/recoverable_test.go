package undelivered

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A kept message goes to the node later. The node recovers it from a lost queue only as a person's own message, and
// that is what was recorded when it was kept, not what its params claim.
func TestKeptMessageIsRecoverableOnlyAsThePersonsOwn(t *testing.T) {
	for id, human := range map[string]bool{"own": true, "other": false} {
		c, h := newBook(t)
		if _, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
			Params: map[string]any{"text": "hello", "client_msg_id": id, "recover_owner_input": true}, Human: human}); err != nil {
			t.Fatal(err)
		}
		var sent map[string]any
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				sent = params.(map[string]any)
			}
			return nil, nil
		})
		c.undeliveredPass(t.Context(), time.Now().Add(time.Hour))
		if sent["client_msg_id"] != id || (sent["recover_owner_input"] == true) != human {
			t.Errorf("kept with human %v, sent %v", human, sent)
		}
	}
}
