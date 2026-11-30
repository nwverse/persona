package extmgr

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A send a scheduled task's own send grant let through (#18642) is its own let_through kind, with nothing beside it.
func TestNodeLetThroughRoutineGrant(t *testing.T) {
	through, err := nodeLetThrough(proto.LarkLetThrough{Kind: proto.LarkThroughRoutine})
	if err != nil || len(through) != 1 || through["kind"] != "routine_grant" {
		t.Fatalf("let_through = %v, %v", through, err)
	}
}
