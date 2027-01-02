//go:build !node_shard || node_codex

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexSpeedChangesPublish(t *testing.T) {
	before := listKey([]proto.Session{{SessionID: "example", ServiceTier: "default"}})
	after := listKey([]proto.Session{{SessionID: "example", ServiceTier: "priority"}})
	if before == after {
		t.Fatal("speed changes do not publish")
	}
}
