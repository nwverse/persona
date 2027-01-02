//go:build !persona_without_imessage && !persona_core_only

package node

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/rpc"
)

func init() { want = append(want, imessagewire.ID) }

func TestIMessageReaderAfterRollback(t *testing.T) {
	for _, features := range [][]string{nil, {moduleswitch.Marker, "module.imessage"}} {
		serve := imessageport.Serve(moduleswitch.FromFeatures(features, []string{imessagewire.ID}))
		if serve == nil {
			t.Fatalf("no reader with hub features %v", features)
		}
		// A duplicate key reaches the real decoder even on non-Macs, without reading a user's data.
		for _, method := range []string{"connector.list", "connector.chats", "connector.older", "connector.changes", "connector.search"} {
			out, err := serve(t.Context(), method, json.RawMessage(`{"id":"imessage","id":"other"}`))
			var failure *rpc.Error
			if out != nil || !errors.As(err, &failure) || failure.Message != "invalid parameters" {
				t.Fatalf("%s with features %v: %v, %v", method, features, out, err)
			}
		}
	}
}
