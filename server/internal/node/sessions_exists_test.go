//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionsExistsRegisteredWithoutRebuildingInventory(t *testing.T) {
	row := proto.Session{SessionID: "listed"}
	row.SetAliases([]string{"listed-alias"})
	n := &Node{}
	n.inventory.SetProbe([]proto.Session{row}, time.Now().Add(-sessionexec.SessionProbeInventoryMaxAge-time.Second))
	if _, err := n.handle(t.Context(), devicewire.MethodSessionsExists, json.RawMessage(`{"session_id":"listed-alias"}`)); err == nil {
		t.Fatal("stale sessions.exists incorrectly used an old alias as a public presence proof")
	}
	probe, _ := n.inventory.Probe()
	if !sessionexec.InventoryContains(probe, "listed-alias") {
		t.Fatal("stop-check evidence lost the stale positive alias")
	}
	if !slices.Contains((&Node{}).capabilities(), nodeproto.SessionExists) {
		t.Fatal("node does not announce session_exists_v1")
	}
}
func TestPartialInventoryInvalidatesPresenceUntilNextCompletePublish(t *testing.T) {
	n := &Node{}
	n.eng.botmux.Choose(false, false)
	id := devicewire.SessionsExistsParams{SessionID: "present"}
	rows := []proto.Session{{SessionID: "present", Status: proto.StatusWorking}}
	n.inventory.RememberProbe(rows, false, time.Now())
	n.publisher().Publish(nil, true)
	if _, err := n.publisher().Exists(t.Context(), id); err == nil {
		t.Fatal("a timed out scan refreshed the absence cache")
	}
	n.publisher().Publish(rows, false)
	if got, err := n.publisher().Exists(t.Context(), id); err != nil || !got.Exists {
		t.Fatalf("complete recovery not published: %+v %v", got, err)
	}
	n.outsideListGen.Add(1)
	n.publisher().PublishGen(nil, 0, true)
	if got, err := n.publisher().Exists(t.Context(), id); err != nil || !got.Exists {
		t.Fatal("a discarded generation replaced a newer result")
	}
}
