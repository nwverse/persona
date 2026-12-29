package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ChosenEngine is an owner's answer that may name the engine to go on with. The task's Agent has stopped.
type ChosenEngine struct {
	Runtime       string
	Old           func(*proto.Session) // what the old Agent's row says otherwise
	Resume, Start error                // what its computer answers to a wake of the old Agent, and to a new one's start
}

// ChosenEngineEnd is what came of that answer, a further sweep included.
type ChosenEngineEnd struct {
	Wakes   int              // of the old Agent, by key: a node answers a key it has seen with what it said before
	Starts  []map[string]any // of new Agents
	Receipt *agentdelivery.DecisionAnswerReceipt
}

// CheckChosenEngine checks that the chosen engine starts when it is known that the old Agent did not come up again, and
// only then: nobody starts a second one beside it. The refusals are as a node writes them: each one says that nothing
// was delivered, also one that leaves a tab where the Agent may come up.
func CheckChosenEngine(t *testing.T, answer func(*testing.T, ChosenEngine) ChosenEngineEnd) {
	refused := func(code, more string) error {
		return &rpc.Error{Code: code, Message: code + " there", Data: json.RawMessage(`{"delivered":"none"` + more + `}`)}
	}
	no, missing := refused("resume_not_allowed", ""), refused(proto.CodeLauncherMissing, "")
	dialog := refused(proto.CodeAgentStartStalled, `,"pane":"w1:p9","kept_until":"2026-12-25T10:00:00Z"`)
	for name, tc := range map[string]struct {
		ChosenEngine
		wakes, starts int
		delivery      string // what the answer's receipt ends with
		reason        string // what it says of why
	}{
		"refused before anything ran": {ChosenEngine{"claude", nil, no, nil}, 1, 1, "sent", ""},
		"the user had stopped it": {ChosenEngine{"claude", func(c *proto.Session) {
			c.Capabilities.StopCause = proto.StopUser
		}, nil, nil}, 0, 1, "sent", ""},
		"it runs where no message reaches it": {ChosenEngine{"claude", func(c *proto.Session) {
			c.Status, c.Capabilities.StopCause = proto.StatusWorking, ""
		}, no, nil}, 1, 0, "none", ""},
		"no word on whether it came up":           {ChosenEngine{"claude", nil, errors.New("launcher is unavailable"), nil}, 1, 0, "pending", ""},
		"it waits at a dialog in its tab":         {ChosenEngine{"claude", nil, dialog, nil}, 1, 0, "none", ""},
		"no engine was chosen":                    {ChosenEngine{"", nil, no, nil}, 1, 0, "none", ""},
		"the new one is refused as well":          {ChosenEngine{"claude", nil, no, missing}, 1, 1, "none", "launcher_missing there"},
		"no word on whether the new one came up":  {ChosenEngine{"claude", nil, no, context.DeadlineExceeded}, 1, 1, "pending", "context deadline exceeded"},
		"the new one waits at a dialog":           {ChosenEngine{"claude", nil, no, dialog}, 1, 1, "pending", "agent_start_stalled there"},
		"the new one cannot be started from here": {ChosenEngine{"agy", nil, no, nil}, 1, 0, "none", ""},
	} {
		t.Run(name, func(t *testing.T) {
			end := answer(t, tc.ChosenEngine)
			if r := end.Receipt; end.Wakes != tc.wakes || len(end.Starts) != tc.starts || r == nil || r.Delivery != tc.delivery ||
				!strings.Contains(r.LastError, tc.reason) || r.WithSuccessor != (tc.starts > 0 && tc.delivery != "none") {
				t.Fatalf("%d wakes, want %d; %d new Agents, want %d; receipt %+v; starts %v", end.Wakes, tc.wakes, len(end.Starts), tc.starts, r, end.Starts)
			}
			if tc.starts > 0 && (end.Starts[0]["launcher"] != "claude" || end.Starts[0]["model"] != "current") {
				t.Fatalf("started another engine than the chosen one: %v", end.Starts)
			}
		})
	}
}
