//go:build !node_shard || node_codex

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCodexGoalWakeCheckRefusesTerminalDialogsWithoutTyping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"permission", screenFixture(t, "codex-0.163.0-exec-approval-120.txt")},
		{"hooks review", codexHooksReviewScreen},
		{"folder trust", codexTrustDialogs(t)["0.167"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.172.0", "gpt-a", "medium")
			resetCodexPool(n)
			n.mu.Lock()
			n.panes.Bind(readonlyreport.NewPaneGrants(&n.reportGrants), cxPane, cxID)
			n.mu.Unlock()
			f.setScreen(cxPane, tc.screen)
			reply, err := n.codexPool.SyncGoal(context.Background(), assistantwire.GoalSyncParams{
				SessionID: wireids.SessionID(cxID), Waiting: false, Generation: "wake-dialog", WakeCheck: true,
			}, n, n.identityReader().Path)
			if err != nil || reply.Action != assistantwire.GoalSyncFailed || reply.Error == "" {
				t.Fatalf("dialog wake reply = %+v, err=%v", reply, err)
			}
			if typed := cxTyped(f); len(typed) != 0 {
				t.Fatalf("wake typed into dialog: %q", typed)
			}
		})
	}
}
