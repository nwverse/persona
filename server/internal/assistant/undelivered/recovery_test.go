package undelivered

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeRecoveryDrainsUnchangedIdleInOrder(t *testing.T) {
	c, h := newBook(t)
	var sends []string
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			sends = append(sends, params.(map[string]any)["client_msg_id"].(string))
		}
		return nil, nil
	})
	idle := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}}
	keep(t, c, "first", "First message")
	c.Seen(idle)
	keep(t, c, "second", "Second message")
	if err := c.ChangeKept("conv1", "first", func(k *KeptMessage) { k.NextAt = time.Now().Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	c.Seen(idle)
	c.WakeForMachine(t.Context(), "other")
	c.undeliveredPass(t.Context(), time.Now())
	if len(sends) != 0 {
		t.Fatal("unrelated reconnect or repeated list bypassed backoff")
	}
	c.WakeForMachine(t.Context(), "server")
	c.undeliveredPass(t.Context(), time.Now())
	if !slices.Equal(sends, []string{"first", "second"}) || c.KeptCountOf("conv1") != 0 {
		t.Fatalf("drain = %v, expected both messages in order", sends)
	}
}
