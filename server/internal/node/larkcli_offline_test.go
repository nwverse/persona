package node

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A managed lark-cli command that needs a card runs only after the manager answers it. While the manager is away
// (its connection already ended, or it ends while the card is open) the node's approval service refuses, so the
// shim runs nothing; a read that needs no card still runs. Without a node at all the shim cannot reach the service
// and runs nothing either (TestLarkCLIUnavailableApproval, TestLarkCLIRuntimeLeaseRevocation).
func TestLarkCLIRuntimeManagerAway(t *testing.T) {
	away := errors.New("the manager connection ended")
	for _, tc := range []struct {
		name, mode string
		args       []string
		duringCard bool // the connection ends while the card is open, and an allow arrives after it
		run        bool
	}{
		{name: "write", mode: proto.ModeDefault, args: []string{"docs", "+update"}},
		{name: "user send", mode: proto.ModeDefault, args: []string{"im", "+messages-send", "--as", "user"}},
		// Full access lets ordinary writes through without a card (#25228), but an owner send keeps its card.
		{name: "full access user send", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "user"}},
		{name: "write, ends during the card", mode: proto.ModeDefault, args: []string{"docs", "+update"}, duringCard: true},
		{name: "user send, ends during the card", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "user"}, duringCard: true},
		{name: "read", mode: proto.ModeDefault, args: []string{"docs", "get"}, run: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, tc.mode, false, false)
			peer := n.peer
			if tc.duringCard {
				hub.mu.Lock()
				hub.answer = func(proto.Interaction) proto.Resolution {
					peer.Close(away)
					yes := true
					return proto.Resolution{Allow: &yes}
				}
				hub.mu.Unlock()
			} else {
				peer.Close(away)
			}
			argv, _ := json.Marshal(append([]string{"lark-cli"}, tc.args...))
			err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run("+string(argv)+",check=True)\n")
			if (err == nil) != tc.run {
				t.Fatalf("script succeeded=%v, want %v", err == nil, tc.run)
			}
			if _, stat := os.Stat(calls); (stat == nil) != tc.run {
				t.Fatalf("the CLI ran=%v, want %v", stat == nil, tc.run)
			}
			want := 0
			if tc.duringCard {
				want = 1
			}
			if cards := len(hub.interactions()); cards != want {
				t.Fatalf("cards=%d, want %d", cards, want)
			}
		})
	}
}
