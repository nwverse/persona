package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/rpc"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCodexGoalErrorCodeClassifiesTerminalFailures(t *testing.T) {
	terminalRefusal := &rpc.Error{Code: "not_delivered", Message: "terminal finished", Data: json.RawMessage(`{"reason":"terminal_finished","delivered":"none"}`)}
	for _, tc := range []struct {
		name string
		err  error
		want assistantwire.GoalSyncErrorCode
	}{
		{"sentinel", termherdr.ErrTerminalFinished, assistantwire.GoalSyncErrorTerminalFinished},
		{"rpc refusal data", terminalRefusal, assistantwire.GoalSyncErrorTerminalFinished},
		{"codex thread missing", &testRPCError{Code: -32600, Message: "thread 01a24183 not found"}, assistantwire.GoalSyncErrorThreadMissing},
		{"codex no goal", &testRPCError{Code: -32600, Message: "cannot update goal: no goal exists"}, assistantwire.GoalSyncErrorNoGoal},
		{"busy writer stays transient", errors.New("another message is being typed"), ""},
		{"deadline stays transient", context.DeadlineExceeded, ""},
		{"nil", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (&Registry{wireFactory: testFactory{}}).codexGoalErrorCode(tc.err); got != tc.want {
				t.Fatalf("codexGoalErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}
